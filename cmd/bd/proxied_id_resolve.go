package main

import (
	"context"
	"errors"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/uow"
	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/internal/utils"
	"github.com/steveyegge/beads/internal/workapi"
)

// resolveProxiedArgID applies the direct route's id-argument rule
// (utils.ResolvePartialID) inside a proxied unit of work, so a full id and its
// unambiguous prefixless form name the same issue or wisp in both modes
// (GH#8692). It returns the canonical id when the input resolves, and the
// input unchanged when nothing matches, leaving the miss to the caller's own
// lookup and its not-found message. Any other outcome, an ambiguous id or a
// search that failed, is returned as the error.
func resolveProxiedArgID(ctx context.Context, uw uow.UnitOfWork, id string) (string, error) {
	resolved, err := utils.ResolvePartialID(ctx, uowMolReader{uw: uw}, id)
	if err == nil {
		return resolved, nil
	}
	if isNotFoundErr(err) {
		return id, nil
	}
	return "", err
}

// resolveProxiedArgIDExact is resolveProxiedArgID under the direct route's
// exact rule (utils.ResolvePartialIDExact), for the writes that refuse an
// abbreviation there: a prefixless full id still resolves, while an input that
// only abbreviates an id returns the resolver's ErrAbbreviatedIDNotAllowed.
func resolveProxiedArgIDExact(ctx context.Context, uw uow.UnitOfWork, id string) (string, error) {
	resolved, err := utils.ResolvePartialIDExact(ctx, uowMolReader{uw: uw}, id)
	if err == nil {
		return resolved, nil
	}
	if errors.Is(err, utils.ErrAmbiguousID) || errors.Is(err, utils.ErrAbbreviatedIDNotAllowed) || !isNotFoundErr(err) {
		return "", err
	}
	return id, nil
}

// proxiedGetIssueOrWisp is workapi.GetIssueOrWisp for an id argument: an exact
// miss is retried once under resolveProxiedArgID, so an exact id never reaches
// the partial-id search. A miss under both keeps storage.ErrNotFound; any
// other resolver outcome is returned as its error.
func proxiedGetIssueOrWisp(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string) (*types.Issue, bool, error) {
	return proxiedGetIssueOrWispWith(ctx, uw, src, id, resolveProxiedArgID)
}

// proxiedGetIssueOrWispExact is proxiedGetIssueOrWisp under
// resolveProxiedArgIDExact.
func proxiedGetIssueOrWispExact(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string) (*types.Issue, bool, error) {
	return proxiedGetIssueOrWispWith(ctx, uw, src, id, resolveProxiedArgIDExact)
}

func proxiedGetIssueOrWispWith(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string,
	resolve proxiedArgResolver) (*types.Issue, bool, error) {
	issue, isWisp, err := workapi.GetIssueOrWisp(ctx, src, id)
	if !errors.Is(err, storage.ErrNotFound) {
		return issue, isWisp, err
	}
	resolved, rerr := resolve(ctx, uw, id)
	if rerr != nil {
		return nil, false, rerr
	}
	if resolved == id {
		return nil, false, err
	}
	return workapi.GetIssueOrWisp(ctx, src, resolved)
}

// proxiedLookupArg is proxiedGetIssueOrWisp in a read unit of work of its own,
// for a front door whose write takes the id as typed: it hands that write the
// canonical id. It prints nothing, so a caller can treat it as advisory.
func proxiedLookupArg(ctx context.Context, id string) (*types.Issue, error) {
	if uowProvider == nil {
		return nil, errors.New("proxied-server UOW provider not initialized")
	}
	uw, err := uowProvider.NewUOW(ctx)
	if err != nil {
		return nil, err
	}
	defer uw.Close(ctx)
	issue, _, err := proxiedGetIssueOrWisp(ctx, uw, workapi.NewUOWDetailSource(uw), id)
	return issue, err
}

// proxiedArgResolver is resolveProxiedArgID or resolveProxiedArgIDExact: the
// direct route's id-argument rule for one command.
type proxiedArgResolver func(context.Context, uow.UnitOfWork, string) (string, error)

// proxiedRead runs read in a read unit of work of its own.
func proxiedRead[T any](ctx context.Context, read func(context.Context, uow.UnitOfWork) (T, error)) (T, error) {
	if uowProvider == nil {
		var zero T
		return zero, errors.New("proxied-server UOW provider not initialized")
	}
	return uow.RunTxRead(ctx, uowProvider, read)
}

// proxiedResolveMissedArg applies resolve to an id whose exact lookup the
// caller has already missed, in a read unit of work of its own. It returns the
// canonical id, the input unchanged when nothing matches, or the resolver's
// error (a refusal or a failed search). A unit of work that cannot open
// returns the input unchanged, so the caller's not-found stands; this is why
// it differs from the molecule commands' proxiedResolvePartialID. Under the
// abbreviating rule an abbreviation prints the resolver's partial-id notice.
func proxiedResolveMissedArg(ctx context.Context, id string, resolve proxiedArgResolver) (string, error) {
	var resolveErr error
	resolved, err := proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) (string, error) {
		r, rerr := resolve(ctx, uw, id)
		resolveErr = rerr
		return r, nil
	})
	if resolveErr != nil {
		return "", resolveErr
	}
	if err != nil {
		return id, nil
	}
	return resolved, nil
}

// proxiedResolveArgIDs canonicalizes several id arguments in one read unit of
// work. The ids an exact lookup finds are settled in one batched read per
// plane and kept as typed; every other id goes through resolve, which returns
// it unchanged on a miss, so the caller's own lookup still reports not-found.
// The first resolver error (ambiguous, an abbreviation under the exact rule,
// or a failed search) is returned and nothing is resolved.
func proxiedResolveArgIDs(ctx context.Context, ids []string, resolve proxiedArgResolver) ([]string, error) {
	return proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) ([]string, error) {
		exact := proxiedExactIDs(ctx, uw, ids)
		src := workapi.NewUOWDetailSource(uw)
		out := make([]string, 0, len(ids))
		for _, id := range ids {
			if exact[id] {
				out = append(out, id)
				continue
			}
			resolved, err := proxiedCanonicalArg(ctx, uw, src, id, resolve)
			if err != nil {
				return nil, err
			}
			out = append(out, resolved)
		}
		return out, nil
	})
}

// proxiedExactIDsChunk bounds one batched read, like GetMany's cap.
const proxiedExactIDsChunk = 500

// proxiedExactIDs reports which ids name an issue or a wisp exactly, in one
// read per plane per chunk. A chunk whose read fails settles nothing, and its
// ids take proxiedCanonicalArg's lookup one at a time.
func proxiedExactIDs(ctx context.Context, uw uow.UnitOfWork, ids []string) map[string]bool {
	found := make(map[string]bool, len(ids))
	issues := uw.IssueUseCase()
	for start := 0; start < len(ids); start += proxiedExactIDsChunk {
		chunk := ids[start:min(start+proxiedExactIDsChunk, len(ids))]
		for _, load := range []func(context.Context, []string) ([]*types.Issue, error){issues.GetIssuesByIDs, issues.GetWispsByIDs} {
			rows, err := load(ctx, chunk)
			if err != nil {
				continue
			}
			for _, row := range rows {
				if row != nil {
					found[row.ID] = true
				}
			}
		}
	}
	return found
}

// proxiedCanonicalArg canonicalizes one id argument inside the caller's unit of
// work: the exact lookup first, then resolve on a miss. A miss, or a lookup
// that failed, returns the id as typed, for the caller's own lookup to report;
// err is resolve's error (a refusal or a failed search).
func proxiedCanonicalArg(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string, resolve proxiedArgResolver) (string, error) {
	if _, _, err := workapi.GetIssueOrWisp(ctx, src, id); !errors.Is(err, storage.ErrNotFound) {
		return id, nil
	}
	return resolve(ctx, uw, id)
}

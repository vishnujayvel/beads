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
// (GH#8692). It returns the canonical id when the input resolves, an error when
// the input is ambiguous, and the input unchanged otherwise, leaving a miss to
// the caller's own lookup and its not-found message. A search failure counts
// as a miss and is left to the caller's own lookup, which reports a backend
// error itself.
func resolveProxiedArgID(ctx context.Context, uw uow.UnitOfWork, id string) (string, error) {
	resolved, err := utils.ResolvePartialID(ctx, uowMolReader{uw: uw}, id)
	if err == nil {
		return resolved, nil
	}
	if errors.Is(err, utils.ErrAmbiguousID) {
		return "", err
	}
	return id, nil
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
	if errors.Is(err, utils.ErrAmbiguousID) || errors.Is(err, utils.ErrAbbreviatedIDNotAllowed) {
		return "", err
	}
	return id, nil
}

// proxiedGetIssueOrWisp is workapi.GetIssueOrWisp for an id argument: an exact
// miss is retried once under resolveProxiedArgID, so an exact id never reaches
// the partial-id search. A miss under both keeps storage.ErrNotFound; an
// ambiguous id returns the resolver's error.
func proxiedGetIssueOrWisp(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string) (*types.Issue, bool, error) {
	return proxiedGetIssueOrWispWith(ctx, uw, src, id, resolveProxiedArgID)
}

// proxiedGetIssueOrWispExact is proxiedGetIssueOrWisp under
// resolveProxiedArgIDExact.
func proxiedGetIssueOrWispExact(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string) (*types.Issue, bool, error) {
	return proxiedGetIssueOrWispWith(ctx, uw, src, id, resolveProxiedArgIDExact)
}

func proxiedGetIssueOrWispWith(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string,
	resolve func(context.Context, uow.UnitOfWork, string) (string, error)) (*types.Issue, bool, error) {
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

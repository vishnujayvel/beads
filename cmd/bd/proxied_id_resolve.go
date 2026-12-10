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

// proxiedGetIssueOrWisp is workapi.GetIssueOrWisp for an id argument: an exact
// miss is retried once under resolveProxiedArgID, so an exact id never reaches
// the partial-id search. A miss under both keeps storage.ErrNotFound; an
// ambiguous id returns the resolver's error.
func proxiedGetIssueOrWisp(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string) (*types.Issue, bool, error) {
	issue, isWisp, err := workapi.GetIssueOrWisp(ctx, src, id)
	if !errors.Is(err, storage.ErrNotFound) {
		return issue, isWisp, err
	}
	resolved, rerr := resolveProxiedArgID(ctx, uw, id)
	if rerr != nil {
		return nil, false, rerr
	}
	if resolved == id {
		return nil, false, err
	}
	return workapi.GetIssueOrWisp(ctx, src, resolved)
}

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

// proxiedGetIssueOrWisp is workapi.GetIssueOrWisp for an id argument: an exact
// miss is retried once under resolveProxiedArgID, so an exact id never reaches
// the partial-id search. A miss under both keeps storage.ErrNotFound; any
// other resolver outcome is returned as its error.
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

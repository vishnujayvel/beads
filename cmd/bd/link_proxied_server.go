package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/domain"
	"github.com/steveyegge/beads/internal/storage/uow"
	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/internal/ui"
	"github.com/steveyegge/beads/internal/workapi"
	"github.com/steveyegge/beads/issueops"
)

func runLinkProxiedServer(cmd *cobra.Command, ctx context.Context, args []string) error {
	id1 := args[0]
	id2 := args[1]
	depType, _ := cmd.Flags().GetString("type")

	dt := types.DependencyType(depType)
	if err := issueops.CheckDottedChildDependency(id1, id2, dt); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	if !dt.IsValid() {
		return HandleErrorRespectJSON("invalid dependency type %q: must be non-empty and at most %d characters", depType, types.MaxDependencyTypeLen)
	}

	if uowProvider == nil {
		return HandleErrorRespectJSON("proxied-server UOW provider not initialized")
	}

	ends, err := proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) ([2]string, error) {
		src := workapi.NewUOWDetailSource(uw)
		out := [2]string{id1, id2}
		for i, id := range out {
			resolved, rerr := proxiedLinkEnd(ctx, uw, src, id)
			if rerr != nil {
				return out, rerr
			}
			out[i] = resolved
		}
		return out, nil
	})
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	if ends != [2]string{id1, id2} {
		id1, id2 = ends[0], ends[1]
		if err := issueops.CheckDottedChildDependency(id1, id2, dt); err != nil {
			return HandleErrorRespectJSON("%v", err)
		}
	}

	if err := uow.RunTx(ctx, uowProvider, func(ctx context.Context, uw uow.UnitOfWork) (string, error) {
		dep := &types.Dependency{IssueID: id1, DependsOnID: id2, Type: dt}
		// Source-routed, like the direct twin's store.AddDependencyWithOptions:
		// `bd link` takes whatever id the caller names, and a wisp source has no
		// row in the issues plane for the edge to hang off.
		if _, err := uw.DependencyUseCase().AddDependencies(ctx, []*types.Dependency{dep}, currentActor(), domain.BulkAddDepsOpts{}); err != nil {
			return "", err
		}
		return fmt.Sprintf("bd: link %s %s", id1, id2), nil
	}); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	// The sweep and the titles come AFTER the write commits, for the reason
	// depEdgeFeedback gives: a cycle warning computed inside a transaction that
	// has not committed describes a graph nobody else can see. This route used
	// to run both inside the write.
	res := depEdgeFeedback(ctx, id1, id2, true)

	printCycleDetectionError(res.cycleErr)
	printCycleWarnings(res.cycles)

	if jsonOutput {
		return outputJSON(map[string]interface{}{
			"status":        "added",
			"issue_id":      id1,
			"depends_on_id": id2,
			"type":          depType,
		})
	}
	fmt.Printf("%s Linked: %s depends on %s (%s)\n",
		ui.RenderPass("✓"),
		formatFeedbackIDParen(id1, res.fromTitle),
		formatFeedbackIDParen(id2, res.toTitle),
		depType)
	return nil
}

// proxiedLinkEnd resolves one bd link argument as the direct route does
// (GH#8692): a prefixless id or a unique abbreviation names its issue, an
// ambiguous id or a failed search is refused, and so is a prefixless id that
// names nothing. An "external:" ref is never looked up, and a prefixed id that
// names nothing stays as typed, as before, since it may be another store's
// issue.
func proxiedLinkEnd(ctx context.Context, uw uow.UnitOfWork, src workapi.DetailSource, id string) (string, error) {
	if IsExternalRef(id) {
		return id, nil
	}
	prefixless := types.ExtractPrefix(id) == ""
	_, _, err := workapi.GetIssueOrWisp(ctx, src, id)
	switch {
	case err == nil:
		return id, nil
	case !errors.Is(err, storage.ErrNotFound) && prefixless:
		return "", fmt.Errorf("resolving %s: %w", id, err)
	case !errors.Is(err, storage.ErrNotFound):
		return id, nil
	}
	resolved, err := resolveProxiedArgID(ctx, uw, id)
	switch {
	case err != nil:
		return "", fmt.Errorf("resolving %s: %w", id, err)
	case resolved == id && prefixless:
		return "", fmt.Errorf("resolving %s: no issue found matching %q", id, id)
	}
	return resolved, nil
}

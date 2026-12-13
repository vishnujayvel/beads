package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/steveyegge/beads/internal/remedy"
	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/uow"
	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/internal/ui"
	"github.com/steveyegge/beads/internal/utils"
	"github.com/steveyegge/beads/internal/workapi"
	"github.com/steveyegge/beads/issueops"
)

type depAddResult struct {
	fromTitle string
	toTitle   string
	cycles    []issueops.Cycle
	cycleErr  error
}

// proxiedDependencyEditor hands back the guarded dependency-edge surface for
// the proxied-server provider, through the provider's OWN capability accessor
// — the same two-step proxiedIssueReader and proxiedBatchCloser perform, and
// for the same reason: the accessor is where each layer is added, so a command
// that reached for the constructor would get an unlayered editor.
func proxiedDependencyEditor() (issueops.DependencyEditor, error) {
	if uowProvider == nil {
		return nil, errors.New("proxied-server UOW provider not initialized")
	}
	src, ok := uowProvider.(uow.DependencyEditorSource)
	if !ok {
		return nil, fmt.Errorf("proxied-server provider %T does not offer the dependency-edge surface", uowProvider)
	}
	return src.DependencyEditor()
}

// proxiedIssueRelations hands back the guarded neighbor-query surface for the
// proxied-server provider, through the provider's own capability accessor.
func proxiedIssueRelations() (issueops.Relations, error) {
	if uowProvider == nil {
		return nil, errors.New("proxied-server UOW provider not initialized")
	}
	src, ok := uowProvider.(uow.RelationsSource)
	if !ok {
		return nil, fmt.Errorf("proxied-server provider %T does not offer the neighbor-query surface", uowProvider)
	}
	return src.IssueRelations()
}

// proxiedEdgeReader hands back the guarded stored-edge surface for the
// proxied-server provider, through the provider's own capability accessor.
func proxiedEdgeReader() (issueops.EdgeReader, error) {
	if uowProvider == nil {
		return nil, errors.New("proxied-server UOW provider not initialized")
	}
	src, ok := uowProvider.(uow.EdgeReaderSource)
	if !ok {
		return nil, fmt.Errorf("proxied-server provider %T does not offer the stored-edge surface", uowProvider)
	}
	return src.EdgeReader()
}

// addDependencyEdgesProxied asserts edges through the DependencyEditor role.
//
// skipPerEdgeCycleCheck is a separate argument from the --no-cycle-check flag
// on purpose. That flag has never turned the per-edge probe off for a single
// edge on either route — it turns off the whole-graph sweep this command
// prints warnings from. Only the bulk path trades the per-edge probe away, and
// only because it always has.
func addDependencyEdgesProxied(ctx context.Context, edges []issueops.DependencyEdge, skipPerEdgeCycleCheck bool) error {
	editor, err := proxiedDependencyEditor()
	if err != nil {
		return err
	}
	_, err = editor.AddDependencies(ctx, issueops.AddDependenciesRequest{
		Actor:                 currentActor(),
		Edges:                 edges,
		SkipPerEdgeCycleCheck: skipPerEdgeCycleCheck,
	})
	return err
}

// depEdgeFeedback gathers the cycle sweep and the titles the confirmation line
// wants, once the edges have landed.
//
// Neither belongs in the write. The role's request IS the transaction, and a
// cycle warning computed inside a transaction that has not committed describes
// a graph nobody else can see; a title is presentation. Failing here cannot
// fail the command either — the edges are already durable.
//
// THE SWEEP IS RESOLVED FIRST AND ASKED FOR SECOND, and only when checkCycles
// is set: a provider that does not offer the cycle accessor must fail on the
// sweep it was asked for, not on the two lookups beside it.
func depEdgeFeedback(ctx context.Context, fromID, toID string, checkCycles bool) depAddResult {
	var res depAddResult
	if fromID == "" && toID == "" && !checkCycles {
		return res
	}
	if checkCycles {
		res.cycles, res.cycleErr = proxiedCycleReport(ctx)
	}
	if fromID == "" && toID == "" {
		return res
	}

	if uowProvider == nil {
		if res.cycleErr == nil {
			res.cycleErr = errors.New("proxied-server UOW provider not initialized")
		}
		return res
	}
	uw, err := uowProvider.NewUOW(ctx)
	if err != nil {
		if res.cycleErr == nil {
			res.cycleErr = fmt.Errorf("open unit of work: %w", err)
		}
		return res
	}
	defer uw.Close(ctx)

	if fromID != "" {
		res.fromTitle = proxiedLookupTitle(ctx, uw, fromID)
	}
	if toID != "" {
		res.toTitle = proxiedLookupTitle(ctx, uw, toID)
	}
	return res
}

// proxiedCycleReport runs the post-write sweep on the proxied route through the
// cycle role, which opens its own read-only unit of work.
func proxiedCycleReport(ctx context.Context) ([]issueops.Cycle, error) {
	detector, err := proxiedCycleDetector()
	if err != nil {
		return nil, err
	}
	report, err := detector.DetectCycles(ctx, issueops.DetectCyclesRequest{})
	if err != nil {
		return nil, err
	}
	return report.Cycles, nil
}

func proxiedLookupTitle(ctx context.Context, uw uow.UnitOfWork, id string) string {
	if IsExternalRef(id) {
		return ""
	}
	issue, err := uw.IssueUseCase().GetIssue(ctx, id)
	if err == nil && issue != nil {
		return issue.Title
	}
	wisp, err := uw.IssueUseCase().GetWisp(ctx, id)
	if err == nil && wisp != nil {
		return wisp.Title
	}
	return ""
}

// proxiedDepTargetMiss asks, once a proxied write has stored an edge, the
// question the direct route asks before its write: does the target exist? The
// proxied writers keep a cross-prefix target that does not resolve as typed
// (proxiedDepTarget), and the server files a target whose prefix differs from
// its source's under depends_on_external without looking it up
// (IsExternalDepTarget in internal/storage/issueops, the rule the domain
// repository classifies by), so a typo is stored there with a success line
// (GH#6556).
//
// It returns the lookup error that left the target unverified, the miss
// warnUnresolvedDepTarget reads, and nil when the target was found or was not
// stored unchecked: an "external:" ref belongs to the external-deps resolver,
// and a same-prefix target is held by the store's foreign key, so the write
// itself found it. The lookups are the ones proxied mode has, in
// proxiedFreshReadGetter's order: the server's database, as an issue or a
// wisp, then a prefix route; proxied mode has no contributor auto-routing.
// No route for the target leaves the server's not-found as the answer; a
// route that fails is returned as itself, so the warning names it rather
// than calling the target missing. A route into a rig in proxied-server mode
// leaves no miss (depTargetLookupMiss): that is not a failed lookup but none
// at all, because bd will not open such a rig as a direct store (#5861). The
// refusal says nothing about the target, and in an all-proxied town it would
// call every valid cross-rig edge a typo.
//
// Both lookups are exact because the stored row holds the target as typed.
// The route's default resolver would count a unique leading prefix of a rig
// ID, or a hash the rig holds under another prefix, as found, and print its
// "resolved to" note, while the stored row names no issue. Resolved exactly,
// an abbreviation comes back as the rig's refusal (utils.AbbreviatedIDError,
// which names the IDs it abbreviates), and a hit on another ID is named as
// that ID; neither counts as found.
func proxiedDepTargetMiss(ctx context.Context, sourceID, targetID string) error {
	if IsExternalRef(targetID) || types.ExtractPrefix(sourceID) == types.ExtractPrefix(targetID) {
		return nil
	}
	if uowProvider == nil {
		return errors.New("proxied-server UOW provider not initialized")
	}
	uw, err := uowProvider.NewUOW(ctx)
	if err != nil {
		return fmt.Errorf("open unit of work: %w", err)
	}
	_, _, localErr := workapi.GetIssueOrWisp(ctx, workapi.NewUOWDetailSource(uw), targetID)
	uw.Close(ctx)
	if localErr == nil || !isNotFoundErr(localErr) {
		return localErr
	}
	routed, routeErr := resolveViaPrefixRoutingWithAccess(ctx, targetID, false, true)
	if routeErr == nil {
		resolvedID := routed.ResolvedID
		routed.Close()
		if resolvedID != targetID {
			return fmt.Errorf("the routed rig resolves it to %s, an ID the edge does not store", resolvedID)
		}
		return nil
	}
	if errors.Is(routeErr, errRoutingUnavailable) {
		return localErr
	}
	return depTargetLookupMiss(routeErr)
}

// warnProxiedUnresolvedDepTarget is the single-edge proxied writers' notice
// for a target proxiedDepTargetMiss did not find, printed once the edge is
// stored. Under --quiet it asks nothing: the notice is all the lookup is for.
func warnProxiedUnresolvedDepTarget(ctx context.Context, sourceID, targetID string) {
	if quietFlag {
		return
	}
	if miss := proxiedDepTargetMiss(ctx, sourceID, targetID); miss != nil {
		warnUnresolvedDepTarget("", sourceID, targetID, miss)
	}
}

// warnProxiedUnresolvedBulkDepTargets is runDepAddBulkProxied's notice: it
// looks each stored edge's target up and warns per line, as the direct --file
// route does from the misses it recorded before its write.
func warnProxiedUnresolvedBulkDepTargets(ctx context.Context, edges []bulkDepEdge) {
	if quietFlag {
		return
	}
	for i := range edges {
		edges[i].TargetMiss = proxiedDepTargetMiss(ctx, edges[i].IssueID, edges[i].DependsOnID)
	}
	warnUnverifiedBulkDepEdges(edges)
}

// The proxied dep writers resolve their endpoints under the exact rule
// (utils.ResolvePartialIDExact, GH#8692): a full id or its prefixless form
// names its issue, while an abbreviation or an id two issues share is refused
// before anything is written. The direct route also accepts a unique
// abbreviation there, and so follows a stale id to whichever live id it begins;
// an edge write here never acts on such a guess.

// proxiedDepSource canonicalizes a dep write's source id. A miss stays as
// typed, for the write's own refusal.
func proxiedDepSource(ctx context.Context, uw uow.UnitOfWork, id string) (string, error) {
	resolved, err := proxiedCanonicalArg(ctx, uw, workapi.NewUOWDetailSource(uw), id, resolveProxiedArgIDExact)
	if err != nil {
		return "", fmt.Errorf("resolving issue ID %s: %w", id, err)
	}
	return resolved, nil
}

// proxiedDepTarget canonicalizes a dep write's target id. An "external:" ref
// is never looked up. A miss is decided as the direct route decides it
// (resolveUnresolvedDepTarget): a prefixless target is refused, and a prefixed
// one is kept as typed, for the write to refuse (same prefix) or to store and
// warn about (another prefix, proxiedDepTargetMiss). A lookup that fails
// (the exact read, or the partial-id search) refuses a prefixless target,
// never reading the failure as a miss; a prefixed one is kept as typed, and
// the post-write lookup names the failure.
func proxiedDepTarget(ctx context.Context, uw uow.UnitOfWork, id string) (string, error) {
	if IsExternalRef(id) {
		return id, nil
	}
	prefixless := types.ExtractPrefix(id) == ""
	_, _, err := workapi.GetIssueOrWisp(ctx, workapi.NewUOWDetailSource(uw), id)
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, storage.ErrNotFound):
	case prefixless:
		return "", fmt.Errorf("resolving dependency ID %s: %w", id, err)
	default:
		return id, nil
	}
	resolved, err := resolveProxiedArgIDExact(ctx, uw, id)
	refused := errors.Is(err, utils.ErrAmbiguousID) || errors.Is(err, utils.ErrAbbreviatedIDNotAllowed)
	switch {
	case err != nil && (prefixless || refused):
		return "", fmt.Errorf("resolving dependency ID %s: %w", id, err)
	case err != nil:
		return id, nil
	case resolved != id:
		return resolved, nil
	case prefixless:
		return "", fmt.Errorf("resolving dependency ID %s: no issue found matching %q", id, id)
	}
	return id, nil
}

// proxiedResolveDepEdge canonicalizes one dep add edge inside the caller's unit
// of work. The caller has already run the colon-shape refusal, which needs no
// store.
func proxiedResolveDepEdge(ctx context.Context, uw uow.UnitOfWork, fromID, toID string) (string, string, error) {
	from, err := proxiedDepSource(ctx, uw, fromID)
	if err != nil {
		return "", "", err
	}
	to, err := proxiedDepTarget(ctx, uw, toID)
	if err != nil {
		return "", "", err
	}
	return from, to, nil
}

// proxiedResolveDepEdgeTx is proxiedResolveDepEdge for the single-edge writers.
func proxiedResolveDepEdgeTx(ctx context.Context, fromID, toID string) (string, string, error) {
	edge, err := proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) ([2]string, error) {
		from, to, err := proxiedResolveDepEdge(ctx, uw, fromID, toID)
		return [2]string{from, to}, err
	})
	return edge[0], edge[1], err
}

func runDepBlocksProxiedServer(cmd *cobra.Command, ctx context.Context, blockerID, blockedID string) error {
	// `bd dep <blocker> --blocks <blocked>` is the fifth dep add surface: this
	// command's own help calls it "equivalent to: bd dep add <blocked-id>
	// <blocker-id>", and it lands here before any of the dep add helpers run.
	// The target endpoint is the blocker (it becomes DependsOnID below), and
	// the source is the blocked issue — the operands are inverted relative to
	// dep add, so the suggested command comes out in the order the help
	// documents. Without this the alias stays mode-dependently correct: the
	// direct twin hard-errors on resolveIDWithRouting, while this path builds
	// the edge from raw args and stores the be-gmdx5 external ref.
	if strings.HasPrefix(blockerID, "external:") {
		if err := validateExternalRef(blockerID); err != nil {
			return HandleErrorRespectJSON("%v", err)
		}
	} else if err := refuseMalformedDepTarget(blockedID, blockerID); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	blockedID, blockerID, err := proxiedResolveDepEdgeTx(ctx, blockedID, blockerID)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	noCycleCheck, _ := cmd.Flags().GetBool("no-cycle-check")

	edge := issueops.DependencyEdge{IssueID: blockedID, DependsOnID: blockerID, Type: types.DepBlocks}
	if err := addDependencyEdgesProxied(ctx, []issueops.DependencyEdge{edge}, false); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	res := depEdgeFeedback(ctx, blockedID, blockerID, !noCycleCheck)

	printCycleDetectionError(res.cycleErr)
	printCycleWarnings(res.cycles)
	warnProxiedUnresolvedDepTarget(ctx, blockedID, blockerID)

	if jsonOutput {
		_ = outputJSON(map[string]interface{}{
			"status":     "added",
			"blocker_id": blockerID,
			"blocked_id": blockedID,
			"type":       string(types.DepBlocks),
		})
		return nil
	}

	fmt.Printf("%s Added dependency: %s blocks %s\n",
		ui.RenderPass("✓"),
		formatFeedbackIDParen(blockerID, res.toTitle),
		formatFeedbackIDParen(blockedID, res.fromTitle))
	return nil
}

func runDepAddProxiedServer(cmd *cobra.Command, ctx context.Context, args []string) error {
	depType, _ := cmd.Flags().GetString("type")
	file, _ := cmd.Flags().GetString("file")

	if file != "" {
		return runDepAddBulkProxied(cmd, ctx, file, depType)
	}

	blockedBy, _ := cmd.Flags().GetString("blocked-by")
	dependsOn, _ := cmd.Flags().GetString("depends-on")

	var dependsOnArg string
	switch {
	case blockedBy != "":
		dependsOnArg = blockedBy
	case dependsOn != "":
		dependsOnArg = dependsOn
	default:
		dependsOnArg = args[1]
	}

	fromID := args[0]
	if strings.HasPrefix(dependsOnArg, "external:") {
		if err := validateExternalRef(dependsOnArg); err != nil {
			return HandleErrorRespectJSON("%v", err)
		}
	} else if err := refuseMalformedDepTarget(fromID, dependsOnArg); err != nil {
		// The colon-shape refusal needs no store, so it runs before the ids are
		// resolved: without it the same `bd dep add` invocation is refused in
		// direct mode and silently stores the be-gmdx5 bogus external ref here
		// (nothing in ExecuteAddDependencies validates target shape).
		return HandleErrorRespectJSON("%v", err)
	}
	dt := canonicalDependencyType(types.DependencyType(depType))

	if err := validateDependencyType(dt); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	fromID, toID, err := proxiedResolveDepEdgeTx(ctx, fromID, dependsOnArg)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	noCycleCheck, _ := cmd.Flags().GetBool("no-cycle-check")

	edge := issueops.DependencyEdge{IssueID: fromID, DependsOnID: toID, Type: dt}
	if err := addDependencyEdgesProxied(ctx, []issueops.DependencyEdge{edge}, false); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	res := depEdgeFeedback(ctx, fromID, toID, !noCycleCheck)

	printCycleDetectionError(res.cycleErr)
	printCycleWarnings(res.cycles)

	explicit := cmd.Flags().Changed("type") || cmd.Flags().Changed("blocked-by") || cmd.Flags().Changed("depends-on")
	warnImplicitBlocksDefault(dt, explicit)
	warnProxiedUnresolvedDepTarget(ctx, fromID, toID)

	if jsonOutput {
		_ = outputJSON(map[string]interface{}{
			"status":        "added",
			"issue_id":      fromID,
			"depends_on_id": toID,
			"type":          string(dt),
		})
		return nil
	}

	fmt.Printf("%s Added dependency: %s %s %s (%s)\n",
		ui.RenderPass("✓"),
		formatFeedbackIDParen(fromID, res.fromTitle),
		depRelationFor(dt).phrase,
		formatFeedbackIDParen(toID, res.toTitle),
		dt)
	return nil
}

// proxiedBulkDepShapeRefusals is the store-free half of validateBulkDepEdges:
// each line's external-ref or colon-shape refusal, on the ids as typed.
func proxiedBulkDepShapeRefusals(edges []bulkDepEdge) []string {
	var errs []string
	for _, edge := range edges {
		var err error
		if strings.HasPrefix(edge.DependsOnID, "external:") {
			err = validateExternalRef(edge.DependsOnID)
		} else {
			err = refuseMalformedDepTarget(edge.IssueID, edge.DependsOnID)
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("line %d: %v", edge.Line, err))
		}
	}
	return errs
}

// proxiedResolveBulkDepEdges canonicalizes every --file edge in place, in one
// read unit of work, under proxiedResolveDepEdge's rule, then applies the
// dotted-child refusal to the resolved ids. It returns every refused line, as
// validateBulkDepEdges collects them.
func proxiedResolveBulkDepEdges(ctx context.Context, edges []bulkDepEdge) ([]string, error) {
	return proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) ([]string, error) {
		var errs []string
		for i := range edges {
			from, to, err := proxiedResolveDepEdge(ctx, uw, edges[i].IssueID, edges[i].DependsOnID)
			if err != nil {
				errs = append(errs, fmt.Sprintf("line %d: %v", edges[i].Line, err))
				continue
			}
			edges[i].IssueID, edges[i].DependsOnID = from, to
			if issueops.IsDottedChildDependency(from, to, edges[i].Type) {
				errs = append(errs, fmt.Sprintf("line %d: cannot add dependency: %s is already a child of %s", edges[i].Line, from, to))
			}
		}
		return errs, nil
	})
}

func runDepAddBulkProxied(cmd *cobra.Command, ctx context.Context, file, defaultType string) error {
	edges, err := readBulkDepEdges(file, defaultType)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	if len(edges) == 0 {
		return HandleErrorRespectJSON("no dependency edges found")
	}

	// A file with a malformed line is refused on its shape refusals alone:
	// they need no store, so they are reported before any id is resolved.
	if errs := proxiedBulkDepShapeRefusals(edges); len(errs) > 0 {
		return HandleErrorRespectJSON("%v", bulkDepValidationError(errs))
	}
	errs, err := proxiedResolveBulkDepEdges(ctx, edges)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	if len(errs) > 0 {
		return HandleErrorRespectJSON("%v", bulkDepValidationError(errs))
	}

	depEdges := make([]issueops.DependencyEdge, 0, len(edges))
	for _, edge := range edges {
		depEdges = append(depEdges, issueops.DependencyEdge{
			IssueID:     edge.IssueID,
			DependsOnID: edge.DependsOnID,
			Type:        edge.Type,
		})
	}

	noCycleCheck, _ := cmd.Flags().GetBool("no-cycle-check")

	if err := addDependencyEdgesProxied(ctx, depEdges, noCycleCheck); err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	res := depEdgeFeedback(ctx, "", "", !noCycleCheck)

	printCycleDetectionError(res.cycleErr)
	printCycleWarnings(res.cycles)

	if !cmd.Flags().Changed("type") {
		for _, edge := range edges {
			if edge.Defaulted && edge.Type == types.DepBlocks {
				warnImplicitBlocksDefault(edge.Type, false)
				break
			}
		}
	}
	warnProxiedUnresolvedBulkDepTargets(ctx, edges)

	if jsonOutput {
		out := make([]map[string]interface{}, 0, len(depEdges))
		for _, edge := range depEdges {
			out = append(out, map[string]interface{}{
				"issue_id":      edge.IssueID,
				"depends_on_id": edge.DependsOnID,
				"type":          string(edge.Type),
			})
		}
		_ = outputJSON(map[string]interface{}{
			"status":       "added",
			"count":        len(depEdges),
			"dependencies": out,
		})
		return nil
	}

	fmt.Printf("%s Added %d dependencies\n", ui.RenderPass("✓"), len(depEdges))
	return nil
}

// proxiedResolveDepRemoval resolves bd dep remove's endpoints under the dep
// writers' rule, with the direct route's GH#5005 rule ahead of the target: a
// target the source's stored edges name exactly is removed as typed and never
// resolved, so a bare-id row left by an old bug is not mistaken for the
// qualified edge beside it. If the stored edges cannot be read, the removal is
// refused rather than resolved.
func proxiedResolveDepRemoval(ctx context.Context, fromID, toID string) (string, string, error) {
	from, err := proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) (string, error) {
		return proxiedDepSource(ctx, uw, fromID)
	})
	if err != nil {
		return "", "", err
	}
	stored, err := proxiedStoredDepTarget(ctx, from, toID)
	if err != nil {
		return "", "", fmt.Errorf("cannot verify the stored edges of %s: %w", from, err)
	}
	if stored {
		return from, toID, nil
	}
	to, err := proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) (string, error) {
		return proxiedDepTarget(ctx, uw, toID)
	})
	return from, to, err
}

// proxiedStoredDepTarget reports whether issueID has an outgoing edge whose
// stored target is exactly rawTarget: exactDependencyTarget on the EdgeReader
// role.
func proxiedStoredDepTarget(ctx context.Context, issueID, rawTarget string) (bool, error) {
	reader, err := proxiedEdgeReader()
	if err != nil {
		return false, err
	}
	result, err := reader.ReadEdges(ctx, issueops.EdgeReadRequest{IDs: []string{issueID}})
	if err != nil {
		return false, err
	}
	for _, anchor := range result.Anchors {
		for _, dep := range anchor.Edges {
			if dep != nil && dep.DependsOnID == rawTarget {
				return true, nil
			}
		}
	}
	return false, nil
}

func runDepRemoveProxiedServer(_ *cobra.Command, ctx context.Context, args []string) error {
	fromID := args[0]
	toID := args[1]
	if strings.HasPrefix(toID, "external:") {
		if err := validateExternalRef(toID); err != nil {
			return HandleErrorRespectJSON("%v", err)
		}
	}

	fromID, toID, err := proxiedResolveDepRemoval(ctx, fromID, toID)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}

	editor, err := proxiedDependencyEditor()
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	result, err := editor.RemoveDependency(ctx, issueops.RemoveDependencyRequest{
		Actor:       currentActor(),
		IssueID:     fromID,
		DependsOnID: toID,
	})
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	res := depEdgeFeedback(ctx, fromID, toID, false)

	if jsonOutput {
		status := "removed"
		if !result.Removed {
			status = "not_found"
		}
		_ = outputJSON(map[string]interface{}{
			"status":        status,
			"removed":       result.Removed,
			"issue_id":      fromID,
			"depends_on_id": toID,
		})
		return nil
	}
	if !result.Removed {
		fmt.Printf("No dependency found: %s → %s\n",
			formatFeedbackIDParen(fromID, res.fromTitle),
			formatFeedbackIDParen(toID, res.toTitle))
		return nil
	}

	fmt.Printf("%s Removed dependency: %s → %s\n",
		ui.RenderPass("✓"),
		formatFeedbackIDParen(fromID, res.fromTitle),
		formatFeedbackIDParen(toID, res.toTitle))
	return nil
}

// proxiedResolveDepListArgs canonicalizes bd dep list's anchors under the
// direct route's rule (resolveDepListAnchors, GH#8692), in argument order. The
// ids present exactly are settled in one batched read per plane, so a large
// batch of full ids costs no per-id lookup. A miss stays as typed, for the
// role's ghost-anchor warning. A refused (ambiguous) anchor is the command's
// error for a single id; in batch mode it is warned about on stderr and
// skipped, as on the direct route.
func proxiedResolveDepListArgs(ctx context.Context, args []string) ([]string, error) {
	batchMode := len(args) > 1
	out, err := proxiedRead(ctx, func(ctx context.Context, uw uow.UnitOfWork) ([]string, error) {
		exact := proxiedExactIDs(ctx, uw, args)
		src := workapi.NewUOWDetailSource(uw)
		out := make([]string, 0, len(args))
		for _, arg := range args {
			if exact[arg] {
				out = append(out, arg)
				continue
			}
			resolved, err := proxiedCanonicalArg(ctx, uw, src, arg, resolveProxiedArgID)
			if err == nil {
				out = append(out, resolved)
				continue
			}
			if !batchMode {
				return nil, fmt.Errorf("resolving %s: %w", arg, err)
			}
			fmt.Fprintf(os.Stderr, "warning: resolving %s: %s (skipped)\n", arg, remedy.PrintedMessage(err))
		}
		return out, nil
	})
	if err != nil {
		return nil, HandleErrorRespectJSON("%v", err)
	}
	return out, nil
}

func runDepListProxiedServer(cmd *cobra.Command, ctx context.Context, args []string) error {
	direction, _ := cmd.Flags().GetString("direction")
	typeFilter, _ := cmd.Flags().GetString("type")
	if direction == "" {
		direction = "down"
	}

	// The output shape follows the count the caller typed, as on the direct
	// route, not the count that resolved.
	batchMode := len(args) > 1
	args, err := proxiedResolveDepListArgs(ctx, args)
	if err != nil {
		return err
	}
	if batchMode && len(args) == 0 {
		if jsonOutput {
			return outputJSON([]*types.Dependency{})
		}
		fmt.Fprintln(os.Stderr, "no resolvable issues in batch")
		return nil
	}

	// The multi-id edge listing is a different question with a different
	// answer shape — raw edge records keyed by source — and it is on the
	// EdgeReader role.
	if batchMode && direction == "down" {
		return runDepListRecordsProxiedServer(ctx, args, typeFilter)
	}

	// Everything else is the neighbor query, and it is on the Relations role:
	// one call per anchor, each with an explicit direction, because the role
	// refuses to guess one.
	rel, err := proxiedIssueRelations()
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	request := issueops.RelatedRequest{Direction: issueops.RelationOut}
	if direction == "up" {
		request.Direction = issueops.RelationIn
	}
	if typeFilter != "" {
		request.Types = []types.DependencyType{types.DependencyType(typeFilter)}
	}

	var allIssues []*issueops.RelatedIssue
	for _, id := range args {
		request.ID = id
		issues, err := rel.Related(ctx, request)
		if err != nil {
			return HandleErrorRespectJSON("%v", err)
		}
		allIssues = append(allIssues, issues...)
	}

	// Same gap as the embedded RunE for this command (cmd/bd/dep.go): Relations
	// drops "down" edges whose target has no row in this database, and the
	// `len(args) > 1 && direction == "down"` branch above already uses the
	// (non-dropping) EdgeReader role for batch mode — so this loop only runs
	// for "down" with exactly one arg. Warn on stderr so a cross-database
	// `bd link` isn't indistinguishable from no link at all (bd-mtla); never
	// touches stdout/--json.
	if direction == "down" && !batchMode {
		if reader, err := proxiedEdgeReader(); err == nil {
			warnDroppedDepEdges(ctx, reader, args[0], typeFilter, allIssues)
		}
	}

	if jsonOutput {
		if allIssues == nil {
			allIssues = []*issueops.RelatedIssue{}
		}
		_ = outputJSON(allIssues)
		return nil
	}

	if len(allIssues) == 0 {
		if !batchMode {
			if direction == "up" {
				fmt.Printf("\nNo issues depend on %s\n", args[0])
			} else {
				fmt.Printf("\n%s has no dependencies\n", args[0])
			}
		} else {
			fmt.Println("\nNo dependencies found")
		}
		return nil
	}

	for _, iss := range allIssues {
		var idStr string
		switch iss.Status {
		case types.StatusOpen:
			idStr = ui.StatusOpenStyle.Render(iss.ID)
		case types.StatusInProgress:
			idStr = ui.StatusInProgressStyle.Render(iss.ID)
		case types.StatusBlocked:
			idStr = ui.StatusBlockedStyle.Render(iss.ID)
		case types.StatusClosed:
			idStr = ui.StatusClosedStyle.Render(iss.ID)
		default:
			idStr = iss.ID
		}
		fmt.Printf("  %s: %s [P%d] (%s) via %s\n",
			idStr, iss.Title, iss.Priority, iss.Status, iss.DependencyType)
	}
	fmt.Println()
	return nil
}

// runDepListRecordsProxiedServer answers `bd dep list a b c` with raw edge
// records grouped by source, on the EdgeReader role.
//
// THIS ROUTE NOW REPORTS GHOST ANCHORS. It used to have no entry for an id
// that names nothing, so a typo printed "<id> has no dependencies" and a script
// read a clean graph. The role probes each anchor, so the same typo now prints
// the warning the direct route has always printed.
//
// Its ids arrive already resolved by proxiedResolveDepListArgs.
func runDepListRecordsProxiedServer(ctx context.Context, args []string, typeFilter string) error {
	reader, err := proxiedEdgeReader()
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	request := issueops.EdgeReadRequest{IDs: args}
	if typeFilter != "" {
		request.Types = []types.DependencyType{types.DependencyType(typeFilter)}
	}
	result, err := reader.ReadEdges(ctx, request)
	if err != nil {
		return HandleErrorRespectJSON("%v", err)
	}
	return printDepListEdges(result.Anchors)
}

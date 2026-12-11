package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/steveyegge/beads/internal/formula"
	"github.com/steveyegge/beads/internal/metrics"
	"github.com/steveyegge/beads/internal/remedy"
	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/internal/ui"
	"github.com/steveyegge/beads/internal/utils"
)

// pourCmd is a top-level command for instantiating protos as persistent mols.
//
// In the molecular chemistry metaphor:
//   - Proto (solid) -> pour -> Mol (liquid)
//   - Pour creates persistent, auditable work in .beads/
var pourCmd = &cobra.Command{
	Use:   "pour <proto-id>",
	Short: "Instantiate a proto as a persistent mol (solid -> liquid)",
	Long: `Pour a proto into a persistent mol - like pouring molten metal into a mold.

This is the chemistry-inspired command for creating PERSISTENT work from templates.
The resulting mol is stored as persistent beads in the issue database and
syncs like any other bead (bd dolt push / pull).

Phase transition: Proto (solid) -> pour -> Mol (liquid)

WHEN TO USE POUR vs WISP:
  pour (liquid): Persistent work that needs audit trail
    - Feature implementations spanning multiple sessions
    - Work you may need to reference later
    - Anything worth preserving in git history

  wisp (vapor): Ephemeral work that auto-cleans up
    - Release workflows (one-time execution)
    - Operational loops and recurring cycles
    - Health checks and diagnostics
    - Any operational workflow without audit value

TIP: Formulas can specify phase:"vapor" to recommend wisp usage.
     If you pour a vapor-phase formula, you'll get a warning.

ROOT TITLE AND DESCRIPTION:
  When pouring a formula, the root's title is the formula's root_title, which
  may use {{vars}} (root_title = "{{feature}} (speckit)"). Without one, a
  declared var named "title" is the root's title, else the formula name.
  The description works the same way: root_description, else a var named
  "desc", else the formula description.

PARENT:
  --parent <id> makes the new root a child of <id>. The parent must exist
  (full id), must not be a wisp and must not be part of a proto; otherwise
  nothing is created.

Examples:
  bd mol pour mol-feature --var name=auth    # Persistent feature work
  bd mol pour mol-review --var pr=123        # Persistent code review
  bd mol pour mol-fix --parent bd-a3f8e9     # File the run under an existing bug`,
	Args:          cobra.ExactArgs(1),
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE:          runPour,
}

type pourInput struct {
	protoArg   string
	dryRun     bool
	varFlags   []string
	assignee   string
	attachArgs []string
	attachType string
	parentArg  string
}

func gatherPourInput(cmd *cobra.Command, args []string) pourInput {
	in := pourInput{protoArg: args[0]}
	in.dryRun, _ = cmd.Flags().GetBool("dry-run")
	in.varFlags, _ = cmd.Flags().GetStringArray("var")
	in.assignee, _ = cmd.Flags().GetString("assignee")
	in.attachArgs, _ = cmd.Flags().GetStringSlice("attach")
	in.attachType, _ = cmd.Flags().GetString("attach-type")
	in.parentArg, _ = cmd.Flags().GetString("parent")
	return in
}

func parseVarFlags(varFlags []string) (map[string]string, error) {
	vars := make(map[string]string)
	for _, v := range varFlags {
		parts := strings.SplitN(v, "=", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid variable format '%s', expected 'key=value'", v)
		}
		vars[parts[0]] = parts[1]
	}
	return vars, nil
}

func runPour(cmd *cobra.Command, args []string) error {
	CheckReadonly("pour")

	evt := metrics.NewCommandEvent("pour")
	defer func() {
		if c := metrics.Global(); c != nil {
			c.CloseEventAndAdd(evt)
		}
	}()

	in := gatherPourInput(cmd, args)

	if usesProxiedServer() {
		return runPourProxiedServer(rootCtx, in)
	}

	ctx := rootCtx

	if store == nil {
		return HandleError("no database connection")
	}

	vars, err := parseVarFlags(in.varFlags)
	if err != nil {
		return HandleError("%v", err)
	}

	var subgraph *TemplateSubgraph
	var protoID string

	sg, err := resolveAndCookFormulaWithVars(in.protoArg, nil, vars)
	if err == nil {
		subgraph = sg
		protoID = sg.Root.ID

		if sg.Phase == "vapor" {
			warnPourVaporFormula(in.protoArg, in.varFlags)
		}
	} else if errors.Is(err, formula.ErrVarValidation) || errors.Is(err, formula.ErrValidation) {
		// in.protoArg IS a formula; either the formula itself does not
		// validate, or the --var values it was given fail enum/pattern/
		// required-empty constraints. Report that directly
		// instead of falling through to the proto-ID lookup below, which
		// would otherwise mask this as "not found as formula or proto ID".
		return HandleError("%v", err)
	}

	if subgraph == nil {
		resolvedID, err := utils.ResolvePartialID(ctx, store, in.protoArg)
		if err != nil {
			return HandleError("%s not found as formula or proto ID", in.protoArg)
		}
		protoID = resolvedID

		protoIssue, err := store.GetIssue(ctx, protoID)
		if err != nil {
			return HandleError("loading proto %s: %v", protoID, err)
		}
		if !isProto(protoIssue) {
			return HandleError("%s is not a proto (missing '%s' label)", protoID, MoleculeLabel)
		}

		subgraph, err = loadTemplateSubgraph(ctx, store, protoID)
		if err != nil {
			return HandleError("loading proto: %v", err)
		}
	}

	type attachmentInfo struct {
		id       string
		issue    *types.Issue
		subgraph *TemplateSubgraph
	}
	var attachments []attachmentInfo
	for _, attachArg := range in.attachArgs {
		attachID, err := utils.ResolvePartialID(ctx, store, attachArg)
		if err != nil {
			return HandleError("resolving attachment ID %s: %v", attachArg, err)
		}
		attachIssue, err := store.GetIssue(ctx, attachID)
		if err != nil {
			return HandleError("loading attachment %s: %v", attachID, err)
		}
		if !isProto(attachIssue) {
			return HandleError("%s is not a proto (missing '%s' label)", attachID, MoleculeLabel)
		}
		attachSubgraph, err := loadTemplateSubgraph(ctx, store, attachID)
		if err != nil {
			return HandleError("loading attachment subgraph %s: %v", attachID, err)
		}
		attachments = append(attachments, attachmentInfo{attachID, attachIssue, attachSubgraph})
	}

	parentID, err := resolvePourParent(ctx, store, in.parentArg)
	if err != nil {
		return HandleError("%v", err)
	}

	vars = applyVariableDefaults(vars, subgraph)

	var attachSubgraphs []*TemplateSubgraph
	for _, a := range attachments {
		attachSubgraphs = append(attachSubgraphs, a.subgraph)
	}
	if err := checkPourVars(subgraph, attachSubgraphs, vars); err != nil {
		return handleVarErrorWithHint(err, missingVarHint(subgraph, attachSubgraphs, vars))
	}

	if in.dryRun {
		var previews []pourAttachPreview
		for _, a := range attachments {
			previews = append(previews, pourAttachPreview{title: a.issue.Title, steps: len(a.subgraph.Issues)})
		}
		renderPourDryRun(protoID, subgraph, vars, in.assignee, parentID, in.attachType, previews)
		return nil
	}

	result, err := spawnMoleculeWithOptions(ctx, store, subgraph, pourCloneOptions(vars, in.assignee, parentID))
	if err != nil {
		return HandleError("pouring proto: %v", err)
	}

	totalAttached := 0
	if len(attachments) > 0 {
		spawnedMol, err := store.GetIssue(ctx, result.NewEpicID)
		if err != nil {
			return HandleError("loading spawned mol: %v", err)
		}

		for _, attach := range attachments {
			bondResult, err := bondProtoMol(ctx, store, attach.issue, spawnedMol, in.attachType, vars, "", currentActor(), false, true)
			if err != nil {
				return HandleError("attaching %s: %v", attach.id, err)
			}
			totalAttached += bondResult.Spawned
		}
	}

	return renderPourResult(result, parentID, totalAttached, len(attachments))
}

// resolvePourParent resolves --parent exactly, as a write path should, and
// returns "" when the flag is unset. It refuses a wisp, whose burn would leave
// the persistent run pointing at a deleted parent, and anything inside a proto:
// loadTemplateSubgraph walks a proto's whole subtree, so a run filed under any
// member would be poured again with the proto.
func resolvePourParent(ctx context.Context, r molReader, parentArg string) (string, error) {
	if parentArg == "" {
		return "", nil
	}
	parentID, err := utils.ResolvePartialIDExact(ctx, r, parentArg)
	if err != nil {
		return "", fmt.Errorf("resolving parent %s: %w", parentArg, err)
	}
	parent, err := r.GetIssue(ctx, parentID)
	if err != nil {
		return "", fmt.Errorf("loading parent %s: %w", parentID, err)
	}
	if parent == nil {
		return "", fmt.Errorf("parent %s not found", parentID)
	}
	if parent.Ephemeral {
		return "", fmt.Errorf("parent %s is a wisp; a persistent run cannot be filed under an ephemeral issue (use bd mol wisp for an ephemeral run)", parentID)
	}
	protoID, err := enclosingProto(ctx, r, parent)
	if err != nil {
		return "", err
	}
	if protoID != "" {
		return "", fmt.Errorf("parent %s is part of proto %s; file the run under the issue the proto is for", parentID, protoID)
	}
	return parentID, nil
}

// enclosingProto returns the id of the first proto issue found at or above
// issue, or "" when there is none. It walks up the links loadDescendants walks
// down: parent-child edges, and the dotted-id parent of an issue that has no
// parent-child edge (GH#2476).
func enclosingProto(ctx context.Context, r molReader, issue *types.Issue) (string, error) {
	visited := map[string]bool{}
	queue := []*types.Issue{issue}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur.ID] {
			continue
		}
		visited[cur.ID] = true
		if cur.IsTemplate || isProto(cur) {
			return cur.ID, nil
		}
		parents, err := parentsOf(ctx, r, cur.ID)
		if err != nil {
			return "", err
		}
		queue = append(queue, parents...)
	}
	return "", nil
}

func parentsOf(ctx context.Context, r molReader, id string) ([]*types.Issue, error) {
	deps, err := r.GetDependencyRecords(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading parents of %s: %w", id, err)
	}
	var ids []string
	for _, d := range deps {
		if d.Type == types.DepParentChild {
			ids = append(ids, d.DependsOnID)
		}
	}
	if len(ids) == 0 {
		if _, dotted, depth := types.ParseHierarchicalID(id); depth > 0 {
			ids = append(ids, dotted)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	parents, err := r.GetIssuesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("loading parents of %s: %w", id, err)
	}
	return parents, nil
}

// pourCloneOptions builds the clone options both pour routes share; a parent
// edge is added by cloneSubgraphInto inside the pour's transaction.
func pourCloneOptions(vars map[string]string, assignee, parentID string) CloneOptions {
	opts := CloneOptions{
		Vars:     vars,
		Assignee: assignee,
		Actor:    currentActor(),
		Prefix:   types.IDPrefixMol,
	}
	if parentID != "" {
		opts.AttachToID = parentID
		opts.AttachDepType = types.DepParentChild
	}
	return opts
}

func warnPourVaporFormula(protoArg string, varFlags []string) {
	fmt.Fprintf(os.Stderr, "%s Formula %q recommends vapor phase (ephemeral)\n", ui.RenderWarn("⚠"), protoArg)
	// The formula and its variables are what the user passed: each goes into
	// the command as one shell word, or a placeholder named after it.
	proto, notes := remedy.CommandArg(runtime.GOOS, protoArg, "<formula>")
	fmt.Fprintf(os.Stderr, "  Consider using: bd mol wisp %s", proto)
	for i, v := range varFlags {
		arg, note := remedy.CommandArg(runtime.GOOS, v, fmt.Sprintf("<var%d>", i+1))
		fmt.Fprintf(os.Stderr, " --var %s", arg)
		notes += note
	}
	fmt.Fprintf(os.Stderr, "%s\n", notes)
	fmt.Fprintf(os.Stderr, "  Pour creates persistent issues that sync like any other bead.\n")
	fmt.Fprintf(os.Stderr, "  Wisp creates ephemeral issues that auto-cleanup.\n\n")
}

func requiredVarsAcross(subgraph *TemplateSubgraph, attachSubgraphs []*TemplateSubgraph) []string {
	requiredVars := extractRequiredVariables(subgraph)
	for _, attachSubgraph := range attachSubgraphs {
		for _, v := range extractRequiredVariables(attachSubgraph) {
			found := false
			for _, rv := range requiredVars {
				if rv == v {
					found = true
					break
				}
			}
			if !found {
				requiredVars = append(requiredVars, v)
			}
		}
	}
	return requiredVars
}

func checkPourVars(subgraph *TemplateSubgraph, attachSubgraphs []*TemplateSubgraph, vars map[string]string) error {
	var missingVars []string
	for _, v := range requiredVarsAcross(subgraph, attachSubgraphs) {
		if _, ok := vars[v]; !ok {
			missingVars = append(missingVars, v)
		}
	}
	if len(missingVars) > 0 {
		return fmt.Errorf("missing required variables: %s", strings.Join(missingVars, ", "))
	}
	return checkUnknownVars(subgraph, attachSubgraphs, vars)
}

// checkUnknownVars rejects --var names the protos being poured cannot consume.
// A name is accepted if any proto declares it in [vars], references it as a
// {{handlebar}} in a field the pour substitutes (including the assignee,
// labels, a gate's AwaitID and metadata values), references it from a step
// condition, or - in a standalone expansion formula - uses it as a {name}
// placeholder in the template; so documentation handlebars and vars belonging
// to an --attach proto still pass. What is left over cannot affect the pour, and silently dropping it
// turns a typo in an optional var into a conditional step that quietly never
// appears.
//
// The check applies only when the known set is complete - see knownVarsAcross.
// Where it is not, no name is refused at all: a wrong refusal breaks a pour that
// works, which is worse than the silent drop this replaces.
func checkUnknownVars(subgraph *TemplateSubgraph, attachSubgraphs []*TemplateSubgraph, vars map[string]string) error {
	known, complete := knownVarsAcross(subgraph, attachSubgraphs)
	if !complete {
		return nil
	}

	var unknown []string
	for name := range vars {
		if !known[name] {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)

	knownNames := make([]string, 0, len(known))
	for name := range known {
		knownNames = append(knownNames, name)
	}
	sort.Strings(knownNames)

	if len(knownNames) == 0 {
		return fmt.Errorf("unknown variables: %s (this proto takes no variables)", strings.Join(unknown, ", "))
	}
	return fmt.Errorf("unknown variables: %s (available: %s)", strings.Join(unknown, ", "), strings.Join(knownNames, ", "))
}

// knownVarsAcross returns the variable names the protos being poured can
// consume, and whether that set is COMPLETE.
//
// It is incomplete as soon as one participating proto was loaded from the
// database instead of cooked from a formula. Persistence keeps the issues but
// not the formula, so VarDefs is gone and all that survives is the handlebars
// visible in issue text: a variable the formula declared in [vars] but never
// wrote into a substituted field is then indistinguishable from a typo, and
// refusing it would reject a --var the pour does consume. That covers every
// `bd cook --persist` proto and every --attach proto, which is always DB-loaded.
func knownVarsAcross(subgraph *TemplateSubgraph, attachSubgraphs []*TemplateSubgraph) (map[string]bool, bool) {
	known := make(map[string]bool)
	complete := true
	add := func(sg *TemplateSubgraph) {
		if sg == nil {
			return
		}
		if !sg.DeclaredVarsKnown {
			complete = false
		}
		for name := range sg.VarDefs {
			known[name] = true
		}
		// Every field the clone substitutes, not just the prose: the
		// assignee, labels, a gate's await_id and every metadata value carry
		// handlebars that the pour fills in, so names appearing only there
		// are consumable too.
		for _, name := range extractConsumableVariables(sg) {
			known[name] = true
		}
		// Names the formula referenced that were consumed or erased before the
		// cook - a step condition, the text of a step the condition filter
		// dropped, or a standalone expansion template's {name} placeholder. All
		// are consumable: a condition decides which steps get poured at all,
		// dropped text must not stop being valid just because another var
		// switched its step off, and a placeholder was substituted while the
		// steps were being built.
		for _, name := range sg.FormulaVarRefs {
			known[name] = true
		}
	}

	add(subgraph)
	for _, attachSubgraph := range attachSubgraphs {
		add(attachSubgraph)
	}
	return known, complete
}

// handleVarErrorWithHint reports a --var error, attaching the "Provide them
// with" hint only when there is a name to put in it. An unknown-var error has no
// missing name to suggest, and an unguarded hint renders as the nonsense
// `--var =<value>`.
//
// Shared by every route that reports one of these errors (bd mol pour, bd mol
// wisp, and the proxied wisp server) so the guard cannot be dropped at one site
// while the others keep it.
func handleVarErrorWithHint(err error, hint string) error {
	if hint != "" {
		return HandleErrorWithHint(err.Error(), fmt.Sprintf("Provide them with: --var %s=<value>", hint))
	}
	return HandleError("%v", err)
}

func missingVarHint(subgraph *TemplateSubgraph, attachSubgraphs []*TemplateSubgraph, vars map[string]string) string {
	for _, v := range requiredVarsAcross(subgraph, attachSubgraphs) {
		if _, ok := vars[v]; !ok {
			return v
		}
	}
	return ""
}

type pourAttachPreview struct {
	title string
	steps int
}

func renderPourDryRun(protoID string, subgraph *TemplateSubgraph, vars map[string]string, assignee, parentID, attachType string, attachments []pourAttachPreview) {
	fmt.Printf("\nDry run: would pour %d issues from proto %s\n\n", len(subgraph.Issues), protoID)
	fmt.Printf("Storage: permanent (.beads/)\n")
	if parentID != "" {
		fmt.Printf("Parent: %s\n", parentID)
	}
	fmt.Printf("\n")
	for _, issue := range subgraph.Issues {
		newTitle := substituteVariables(issue.Title, vars)
		suffix := ""
		if issue.ID == subgraph.Root.ID && assignee != "" {
			suffix = fmt.Sprintf(" (assignee: %s)", assignee)
		}
		fmt.Printf("  - %s (from %s)%s\n", newTitle, issue.ID, suffix)
	}
	if len(attachments) > 0 {
		fmt.Printf("\nAttachments (%s bonding):\n", attachType)
		for _, attach := range attachments {
			fmt.Printf("  + %s (%d issues)\n", attach.title, attach.steps)
		}
	}
}

func renderPourResult(result *InstantiateResult, parentID string, totalAttached, attachCount int) error {
	if jsonOutput {
		type pourResult struct {
			*InstantiateResult
			Parent   string `json:"parent,omitempty"`
			Attached int    `json:"attached"`
			Phase    string `json:"phase"`
		}
		return outputJSON(pourResult{result, parentID, totalAttached, "liquid"})
	}

	fmt.Printf("%s Poured mol: created %d issues\n", ui.RenderPass("✓"), result.Created)
	fmt.Printf("  Root issue: %s\n", result.NewEpicID)
	if parentID != "" {
		fmt.Printf("  Parent: %s\n", parentID)
	}
	fmt.Printf("  Phase: liquid (persistent in the issue database)\n")
	if totalAttached > 0 {
		fmt.Printf("  Attached: %d issues from %d protos\n", totalAttached, attachCount)
	}
	return nil
}

func init() {
	// Pour command flags
	pourCmd.Flags().StringArray("var", []string{}, "Variable substitution (key=value); a name the proto cannot consume is an error")
	pourCmd.Flags().Bool("dry-run", false, "Preview what would be created")
	pourCmd.Flags().String("assignee", "", "Assign the root issue to this agent/user")
	pourCmd.Flags().StringSlice("attach", []string{}, "Proto to attach after spawning (repeatable)")
	pourCmd.Flags().String("attach-type", types.BondTypeSequential, "Bond type for attachments: sequential, parallel, or conditional")
	pourCmd.Flags().String("parent", "", "Existing issue to file the new root under (parent-child)")

	molCmd.AddCommand(pourCmd)
}

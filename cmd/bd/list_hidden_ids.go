package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/steveyegge/beads/internal/debug"
	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/internal/ui"
	"github.com/steveyegge/beads/internal/utils"
	"github.com/steveyegge/beads/issueops"
)

// listIDsHiddenByDefaultStatus returns the issues --id names that the page
// left out only because of the default status and pinned exclusions, so a
// closed id no longer lists exactly like an unknown one (GH#7286). The probe
// is the request with only AllFlag, IDFilter, Limit, SkipCounts and
// IncludeComments changed, so every other filter still applies. A failed
// probe is logged and answers nil.
func listIDsHiddenByDefaultStatus(ctx context.Context, rd issueops.Reader, req issueops.ListRequest, page issueops.IssuePage) []*issueops.IssueWithCounts {
	if !listDefaultStatusExclusionApplies(req) || page.HasMore {
		return nil
	}
	shown := make(map[string]bool, len(page.Items))
	for _, row := range page.Items {
		if row != nil && row.Issue != nil {
			shown[row.ID] = true
		}
	}
	var missing []string
	for _, id := range utils.NormalizeLabels(strings.Split(req.IDFilter, ",")) {
		if !shown[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	probe := req
	probe.AllFlag = true
	probe.IDFilter = strings.Join(missing, ",")
	unlimited := 0
	probe.Limit = &unlimited
	probe.SkipCounts = true
	probe.IncludeComments = false
	probed, err := rd.List(ctx, probe)
	if err != nil {
		debug.Logf("list: probing --id rows hidden by the default status filter: %v\n", err)
		return nil
	}
	var hidden []*issueops.IssueWithCounts
	for _, row := range probed.Items {
		if row != nil && row.Issue != nil && !shown[row.ID] {
			hidden = append(hidden, row)
		}
	}
	return hidden
}

// listDefaultStatusExclusionApplies mirrors the arm of workapi.BuildListFilter
// that adds the default exclusions, and also refuses the requests whose page
// is not the whole answer for the named ids.
func listDefaultStatusExclusionApplies(req issueops.ListRequest) bool {
	switch {
	case req.IDFilter == "", req.Status != "", req.AllFlag, req.ReadyFlag, req.PinnedFlag:
		return false
	case req.Offset > 0, req.AfterID != "", req.AfterCreatedAt != nil, req.AfterPriority != nil:
		return false
	}
	return true
}

// listHiddenIDsHintText names each hidden issue with its status.
func listHiddenIDsHintText(hidden []*issueops.IssueWithCounts) string {
	parts := make([]string, len(hidden))
	for i, row := range hidden {
		state := string(row.Status)
		if row.Pinned && row.Status != types.StatusPinned {
			state += ", pinned"
		}
		parts[i] = fmt.Sprintf("%s (%s)", row.ID, state)
	}
	if len(hidden) == 1 {
		return fmt.Sprintf("%s matches --id but is hidden by the default status and pinned filters. Use --all to include it.", parts[0])
	}
	return fmt.Sprintf("%d issues match --id but are hidden by the default status and pinned filters: %s. Use --all to include them.",
		len(hidden), strings.Join(parts, ", "))
}

// printListHiddenIDsHint writes the hint to stderr, so --json stdout keeps its
// shape. Unlike the truncation hint it also prints when stderr is not a
// terminal, plain and on one line there: scripts reading --json are the
// callers who cannot otherwise tell a closed id from a missing one.
func printListHiddenIDsHint(hidden []*issueops.IssueWithCounts) {
	if len(hidden) == 0 || isQuiet() {
		return
	}
	text := listHiddenIDsHintText(hidden)
	if !ui.IsStderrTerminal() {
		fmt.Fprintln(os.Stderr, text)
		return
	}
	fmt.Fprint(os.Stderr, composeTruncationHint(ui.RenderWarn, text))
}

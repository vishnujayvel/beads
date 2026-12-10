package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/steveyegge/beads/internal/metrics"
	"github.com/steveyegge/beads/internal/remedy"
	"github.com/steveyegge/beads/internal/ui"
	"github.com/steveyegge/beads/issueops"
)

var heartbeatCmd = &cobra.Command{
	Use:     "heartbeat <id> [<id>...]",
	Aliases: []string{"hb"},
	GroupID: "issues",
	Short:   "Refresh the lease on issues you hold in_progress",
	Long: `Refresh the lease on one or more issues you currently hold in_progress.

A claim carries a lease that expires after a TTL. A worker keeps its claim alive
by heartbeating faster than the TTL; once it stops (because it died), the lease
goes stale and 'bd reclaim' reverts the issue to ready so another worker can pick
it up. Heartbeat pushes lease_expires_at forward and stamps heartbeat_at = now.

Only the current owner may heartbeat. If the lease has already been reclaimed or
the issue closed, heartbeat fails so the worker learns to stop.

Leases live in an ephemeral, node-local table: a heartbeat that refreshes your
lease writes no Dolt commit and no history, so any cadence comfortably below
the TTL is fine. Only a re-arm (the first heartbeat of a claim that has no
lease, such as one set by a plain update) is recorded as a change to the issue
and committed, once. Leases are only enforceable on the node that granted them;
cross-machine claim visibility rides the issue's status and assignee, which do
commit.

A heartbeat sets the expiry to now plus the lease length it is given: --ttl, or
the default without it. The length is per call, so a worker that claimed with
--ttl 2h passes --ttl 2h on every heartbeat; a heartbeat without it cuts the
lease back to the default.

With several IDs, each lease is refreshed on its own, in the order given: a
failure on one ID does not stop the others. Exit status is 0 only when every
lease was refreshed. With --json, one ID prints the single result object
{"id","status":"heartbeat","owner"}; several IDs print an array with one entry
per ID in the order given, {"id","status":"heartbeat","owner"} for a refreshed
lease and {"id","status":"error","error"} for a failure (wrapped in "data"
when BD_JSON_ENVELOPE=1). Failures are also printed to stderr.

Examples:
  bd heartbeat bd-123
  bd hb bd-123
  bd heartbeat bd-123 bd-456 bd-789
  bd heartbeat --ttl 2h bd-123`,
	Args:          cobra.MinimumNArgs(1),
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		CheckReadonly("heartbeat")

		evt := metrics.NewCommandEvent("heartbeat")
		defer func() {
			if c := metrics.Global(); c != nil {
				c.CloseEventAndAdd(evt)
			}
		}()

		// --ttl rides the context into the lease code on every route that runs
		// it in this process; the remote bd serve route refuses it below.
		leaseTTL, err := leaseTTLFromFlags(cmd, "", false)
		if err != nil {
			return err
		}
		ctx := withLeaseTTL(rootCtx, leaseTTL)

		if len(args) == 1 {
			id, title, err := heartbeatOne(ctx, leaseTTL, args[0])
			if err != nil {
				return HandleErrorRespectJSON("%s", err.Error())
			}
			SetLastTouchedID(id)
			return renderHeartbeatSuccess(id, title)
		}
		return runHeartbeatBatch(ctx, leaseTTL, args)
	},
}

// heartbeatStatusOK is the status a refreshed lease reports under --json.
const heartbeatStatusOK = "heartbeat"

// heartbeatOne refreshes the lease on one requested ID and returns its
// canonical ID and title. On failure the returned ID is the canonical one
// when resolution got that far, otherwise the ID as requested.
//
// One role on every route: the store's own Heartbeater accessor on the direct
// routes — dolt, embedded dolt and a registered HTTP backend, where it dials
// issues.heartbeat and an older server is refused before the dial naming the
// token — and the proxied-server provider's on the proxied one. On every leg a
// refresh writes ONLY the lease row (no revision remint, no history, no Dolt
// commit); a re-arm is recorded as a mutation and committed once.
func heartbeatOne(ctx context.Context, leaseTTL time.Duration, id string) (string, string, error) {
	if usesProxiedServer() {
		return heartbeatOneProxied(ctx, id)
	}

	result, err := resolveAndGetIssueForMutation(ctx, store, id)
	if err != nil {
		if result != nil {
			result.Close()
		}
		return id, "", fmt.Errorf("resolving %s: %v", id, err)
	}
	if result == nil || result.Issue == nil {
		if result != nil {
			result.Close()
		}
		return id, "", fmt.Errorf("issue %s not found", id)
	}
	defer result.Close()

	resolved := result.ResolvedID
	issueStore := result.Store
	if err := leaseTTLRemoteRefusal(issueStore, leaseTTL, "heartbeat"); err != nil {
		return resolved, "", fmt.Errorf("heartbeat %s: %v", resolved, err)
	}
	heartbeater, err := issueStore.Heartbeater()
	if err != nil {
		return resolved, "", fmt.Errorf("heartbeat %s: %v", resolved, err)
	}
	if _, err := heartbeater.Heartbeat(ctx, issueops.HeartbeatRequest{
		Actor:   currentActor(),
		IssueID: resolved,
	}); err != nil {
		return resolved, "", fmt.Errorf("heartbeat %s: %v", resolved, err)
	}

	if err := commitPendingIfEmbedded(ctx, issueStore, currentActor(), doltAutoCommitParams{
		Command:  "heartbeat",
		IssueIDs: []string{resolved},
	}); err != nil {
		return resolved, "", fmt.Errorf("failed to commit: %v", err)
	}
	return resolved, result.Issue.Title, nil
}

// heartbeatBatchEntry is one element of the --json array a multi-ID
// heartbeat prints. A refreshed lease carries owner; a failure carries error.
type heartbeatBatchEntry struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Owner  string `json:"owner,omitempty"`
	Error  string `json:"error,omitempty"`
}

// runHeartbeatBatch refreshes each requested lease independently, in order,
// and exits nonzero when any of them failed.
func runHeartbeatBatch(ctx context.Context, leaseTTL time.Duration, ids []string) error {
	entries := make([]heartbeatBatchEntry, 0, len(ids))
	failed := false
	firstRefreshed := ""
	for _, requested := range ids {
		id, title, err := heartbeatOne(ctx, leaseTTL, requested)
		if err != nil {
			failed = true
			entries = append(entries, heartbeatBatchEntry{ID: id, Status: "error", Error: err.Error()})
			fmt.Fprintf(os.Stderr, "Error: %s\n", remedy.PrintedText(err.Error()))
			continue
		}
		if firstRefreshed == "" {
			firstRefreshed = id
		}
		entries = append(entries, heartbeatBatchEntry{ID: id, Status: heartbeatStatusOK, Owner: currentActor()})
		if !jsonOutput {
			printHeartbeatLine(id, title)
		}
	}
	if firstRefreshed != "" {
		SetLastTouchedID(firstRefreshed)
	}
	if jsonOutput {
		if err := outputJSON(entries); err != nil {
			return HandleError("%v", err)
		}
	}
	if failed {
		return SilentExit()
	}
	return nil
}

// renderHeartbeatSuccess prints the single-ID success shape every storage
// route shares, so the --json contract workers parse
// ({"id","status":"heartbeat","owner"}) cannot drift between modes.
func renderHeartbeatSuccess(id, title string) error {
	if jsonOutput {
		return outputJSON(map[string]string{
			"id":     id,
			"status": heartbeatStatusOK,
			"owner":  currentActor(),
		})
	}
	printHeartbeatLine(id, title)
	return nil
}

// printHeartbeatLine is the text line for one refreshed lease, single-ID or
// batch.
func printHeartbeatLine(id, title string) {
	fmt.Printf("%s Heartbeat %s (lease refreshed)\n", ui.RenderPass("✓"), formatFeedbackID(id, title))
}

func init() {
	heartbeatCmd.ValidArgsFunction = issueIDCompletion
	addLeaseTTLFlag(heartbeatCmd, heartbeatLeaseTTLUsage)
	rootCmd.AddCommand(heartbeatCmd)
}

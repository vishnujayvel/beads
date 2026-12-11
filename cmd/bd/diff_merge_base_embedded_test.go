//go:build cgo

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
)

// mergeBaseDiffIDs maps each entry's IssueID to its DiffType.
func mergeBaseDiffIDs(entries []map[string]interface{}) map[string]string {
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		id, _ := e["IssueID"].(string)
		dt, _ := e["DiffType"].(string)
		out[id] = dt
	}
	return out
}

// commitOnSideBranch checks out the side branch on one pinned connection, runs
// stmts, and commits them there.
func commitOnSideBranch(t *testing.T, beadsDir, database string, stmts ...string) {
	t.Helper()
	db, cleanup, err := embeddeddolt.OpenSQL(t.Context(), filepath.Join(beadsDir, "embeddeddolt"), database, "main")
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	defer cleanup()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatalf("pin connection: %v", err)
	}
	defer conn.Close()
	all := append([]string{"CALL DOLT_CHECKOUT('side')"}, stmts...)
	all = append(all, "CALL DOLT_COMMIT('-Am', 'side edits')")
	for _, q := range all {
		if _, err := conn.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// TestEmbeddedDiffMergeBase covers bd diff --merge-base (#8684): with two
// diverged branches, each direction lists only the changes made on the
// <to-ref> side since the merge base, so an issue edited on both sides shows
// as modified in both.
func TestEmbeddedDiffMergeBase(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt integration tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)
	dir, beadsDir, _ := bdInit(t, bd, "--prefix", "mb")

	shared := bdCreate(t, bd, dir, "Edited on both sides", "--type", "task")
	untouched := bdCreate(t, bd, dir, "Edited on neither side", "--type", "task")
	base := getCommitHash(t, beadsDir, "mb")

	if out, err := bdRunWithFlockRetry(t, bd, dir, "branch", "side"); err != nil {
		t.Fatalf("bd branch side: %v\n%s", err, out)
	}

	// The side branch: edit the shared issue and file a side-only issue.
	// Embedded bd only writes to main, so commit on side over raw SQL.
	sideOnlyID := "mb-sideonly"
	commitOnSideBranch(t, beadsDir, "mb",
		"UPDATE issues SET title = 'Side title' WHERE id = '"+shared.ID+"'",
		"INSERT INTO issues (id, title, description, design, acceptance_criteria, notes) VALUES ('"+sideOnlyID+"', 'Side only', '', '', '', '')",
	)

	// main: edit the shared issue and file a main-only issue.
	bdUpdate(t, bd, dir, shared.ID, "--status", "in_progress")
	mainOnly := bdCreate(t, bd, dir, "Main only", "--type", "task")

	t.Run("side_changes_since_merge_base", func(t *testing.T) {
		got := mergeBaseDiffIDs(bdDiffJSON(t, bd, dir, "--merge-base", "main", "side"))
		if got[shared.ID] != "modified" {
			t.Errorf("shared issue %s = %q, want modified; diff %v", shared.ID, got[shared.ID], got)
		}
		if got[sideOnlyID] != "added" {
			t.Errorf("side-only issue %s = %q, want added; diff %v", sideOnlyID, got[sideOnlyID], got)
		}
		if dt, ok := got[mainOnly.ID]; ok {
			t.Errorf("main-only issue %s listed as %q; main's own changes must not appear", mainOnly.ID, dt)
		}
		if dt, ok := got[untouched.ID]; ok {
			t.Errorf("untouched issue %s listed as %q", untouched.ID, dt)
		}
	})

	t.Run("main_changes_since_merge_base", func(t *testing.T) {
		got := mergeBaseDiffIDs(bdDiffJSON(t, bd, dir, "--merge-base", "side", "main"))
		if got[shared.ID] != "modified" {
			t.Errorf("shared issue %s = %q, want modified; diff %v", shared.ID, got[shared.ID], got)
		}
		if got[mainOnly.ID] != "added" {
			t.Errorf("main-only issue %s = %q, want added; diff %v", mainOnly.ID, got[mainOnly.ID], got)
		}
		if dt, ok := got[sideOnlyID]; ok {
			t.Errorf("side-only issue %s listed as %q; side's own changes must not appear", sideOnlyID, dt)
		}
	})

	t.Run("plain_diff_still_compares_the_two_refs", func(t *testing.T) {
		got := mergeBaseDiffIDs(bdDiffJSON(t, bd, dir, "main", "side"))
		if got[mainOnly.ID] != "removed" {
			t.Errorf("without --merge-base, main-only issue %s = %q, want removed; diff %v", mainOnly.ID, got[mainOnly.ID], got)
		}
	})

	t.Run("human_output_names_the_merge_base", func(t *testing.T) {
		out := bdDiff(t, bd, dir, "--merge-base", "main", "side")
		if !strings.Contains(out, base) || !strings.Contains(out, "merge base of main and side") {
			t.Errorf("header should name merge base %s of main and side:\n%s", base, out)
		}
	})

	t.Run("no_changes_since_merge_base", func(t *testing.T) {
		// main's merge base with its own ancestor is that ancestor.
		out := bdDiff(t, bd, dir, "--merge-base", "main", base)
		if !strings.Contains(out, "No changes between") || !strings.Contains(out, "merge base of main and "+base) {
			t.Errorf("expected a no-changes line naming the merge base:\n%s", out)
		}
	})

	t.Run("invalid_ref", func(t *testing.T) {
		out := bdDiffFail(t, bd, dir, "--merge-base", "not@valid!", "main")
		if !strings.Contains(out, "merge base") {
			t.Errorf("expected a merge base error:\n%s", out)
		}
	})

	t.Run("unknown_ref", func(t *testing.T) {
		out := bdDiffFail(t, bd, dir, "--merge-base", "main", "no-such-branch")
		if !strings.Contains(out, "failed to find merge base") {
			t.Errorf("expected a merge base error:\n%s", out)
		}
	})

	t.Run("json_no_changes_is_an_empty_array", func(t *testing.T) {
		out, err := bdRunWithFlockRetry(t, bd, dir, "diff", "--json", "--merge-base", "main", base)
		if err != nil {
			t.Fatalf("bd diff --json: %v\n%s", err, out)
		}
		if got := strings.TrimSpace(string(out)); got != "[]" {
			t.Errorf("bd diff --json with no changes = %q, want []", got)
		}
	})
}

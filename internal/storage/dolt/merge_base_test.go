package dolt

import (
	"strings"
	"testing"
)

// TestMergeBase pins DoltStore.MergeBase (#8684): for two branches that each
// committed since they diverged, it returns the commit they share, and a
// diff from it to one side lists only that side's changes.
func TestMergeBase(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx, cancel := testContext(t)
	defer cancel()

	db := store.db
	var current string
	if err := db.QueryRowContext(ctx, "SELECT active_branch()").Scan(&current); err != nil {
		t.Fatalf("get current branch: %v", err)
	}
	insertAndCommit := func(id string) {
		t.Helper()
		if _, err := db.ExecContext(ctx,
			"INSERT INTO issues (id, title, description, design, acceptance_criteria, notes, status, priority, issue_type) VALUES (?, ?, '', '', '', '', 'open', 2, 'task')",
			id, id); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
		if _, err := db.ExecContext(ctx, "CALL DOLT_COMMIT('-Am', ?)", "add "+id); err != nil {
			t.Fatalf("commit %s: %v", id, err)
		}
	}

	insertAndCommit("mb-base")
	base, err := store.GetCurrentCommit(ctx)
	if err != nil {
		t.Fatalf("read base HEAD: %v", err)
	}

	side := current + "_mb_side"
	if _, err := db.ExecContext(ctx, "CALL DOLT_BRANCH(?)", side); err != nil {
		t.Fatalf("create side branch: %v", err)
	}
	t.Cleanup(func() {
		db.ExecContext(ctx, "CALL DOLT_CHECKOUT(?)", current)
		db.ExecContext(ctx, "CALL DOLT_BRANCH('-D', ?)", side)
	})
	if _, err := db.ExecContext(ctx, "CALL DOLT_CHECKOUT(?)", side); err != nil {
		t.Fatalf("checkout side branch: %v", err)
	}
	insertAndCommit("mb-side-only")
	if _, err := db.ExecContext(ctx, "CALL DOLT_CHECKOUT(?)", current); err != nil {
		t.Fatalf("checkout current branch: %v", err)
	}
	insertAndCommit("mb-main-only")

	got, err := store.MergeBase(ctx, current, side)
	if err != nil {
		t.Fatalf("MergeBase: %v", err)
	}
	if got != base {
		t.Fatalf("MergeBase(%s, %s) = %s, want %s", current, side, got, base)
	}

	entries, err := store.Diff(ctx, got, side)
	if err != nil {
		t.Fatalf("Diff from merge base: %v", err)
	}
	if len(entries) != 1 || entries[0].IssueID != "mb-side-only" || entries[0].DiffType != "added" {
		t.Fatalf("diff from merge base to %s = %+v, want only mb-side-only added", side, entries)
	}

	if _, err := store.MergeBase(ctx, current, current+"_no_such_branch"); err == nil {
		t.Fatal("MergeBase with an unknown ref succeeded, want an error")
	}
	if _, err := store.MergeBase(ctx, current, "bad'ref"); err == nil || !strings.Contains(err.Error(), "invalid ref") {
		t.Fatalf("MergeBase with a malformed ref = %v, want an invalid ref error", err)
	}
}

//go:build cgo

package embeddeddolt_test

import (
	"path/filepath"
	"testing"

	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
	"github.com/steveyegge/beads/internal/types"
)

// TestEmbeddedMergeBase pins EmbeddedDoltStore.MergeBase (#8684): for two
// branches that each committed since they diverged, it returns the commit
// they share, and a diff from it to one side lists only that side's changes.
func TestEmbeddedMergeBase(t *testing.T) {
	requireEmbeddedDolt(t)
	ctx := t.Context()
	beadsDir := filepath.Join(t.TempDir(), ".beads")

	store, err := embeddeddolt.Open(ctx, beadsDir, "testdb", "main")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := store.SetConfig(ctx, "issue_prefix", "testdb"); err != nil {
		store.Close()
		t.Fatalf("SetConfig: %v", err)
	}
	seed := &types.Issue{ID: "testdb-base", Title: "base", Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask}
	if err := store.CreateIssue(ctx, seed, "tester"); err != nil {
		store.Close()
		t.Fatalf("CreateIssue: %v", err)
	}
	if err := store.Commit(ctx, "seed"); err != nil {
		store.Close()
		t.Fatalf("Commit: %v", err)
	}
	base, err := store.GetCurrentCommit(ctx)
	store.Close()
	if err != nil {
		t.Fatalf("GetCurrentCommit: %v", err)
	}

	// Diverge: one commit on side, one on main, over a single pinned session.
	db, cleanup, err := embeddeddolt.OpenSQL(ctx, filepath.Join(beadsDir, "embeddeddolt"), "testdb", "main")
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		cleanup()
		t.Fatalf("pin connection: %v", err)
	}
	for _, q := range []string{
		"CALL DOLT_BRANCH('side')",
		"CALL DOLT_CHECKOUT('side')",
		"INSERT INTO issues (id, title, description, design, acceptance_criteria, notes) VALUES ('testdb-side', 'side', '', '', '', '')",
		"CALL DOLT_COMMIT('-Am', 'side only')",
		"CALL DOLT_CHECKOUT('main')",
		"INSERT INTO issues (id, title, description, design, acceptance_criteria, notes) VALUES ('testdb-main', 'main', '', '', '', '')",
		"CALL DOLT_COMMIT('-Am', 'main only')",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			conn.Close()
			cleanup()
			t.Fatalf("%s: %v", q, err)
		}
	}
	conn.Close()
	cleanup()

	store, err = embeddeddolt.Open(ctx, beadsDir, "testdb", "main")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer store.Close()

	got, err := store.MergeBase(ctx, "main", "side")
	if err != nil {
		t.Fatalf("MergeBase: %v", err)
	}
	if got != base {
		t.Fatalf("MergeBase(main, side) = %s, want %s", got, base)
	}
	entries, err := store.Diff(ctx, got, "side")
	if err != nil {
		t.Fatalf("Diff from merge base: %v", err)
	}
	if len(entries) != 1 || entries[0].IssueID != "testdb-side" || entries[0].DiffType != "added" {
		t.Fatalf("diff from merge base to side = %+v, want only testdb-side added", entries)
	}
	if _, err := store.MergeBase(ctx, "main", "no-such-branch"); err == nil {
		t.Fatal("MergeBase with an unknown ref succeeded, want an error")
	}
}

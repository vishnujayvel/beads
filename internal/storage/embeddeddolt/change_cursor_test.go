//go:build cgo

package embeddeddolt_test

import (
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
	"github.com/steveyegge/beads/internal/storage/versioncontrolops"
	"github.com/steveyegge/beads/internal/types"
)

// TestEmbeddedChangeCursorWakeSet pins what a `bd watch` wake source must
// see (GH#5267): every durable issue-graph write and a merged pull moves the
// change cursor; reads, commits, lease refreshes and wisp writes do not. It
// also records, for each step, whether the whole-root StateHash moved, which
// is why the watcher cannot reuse it.
func TestEmbeddedChangeCursorWakeSet(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	te := newTestEnv(t, "cc")
	ctx := t.Context()
	durable := versioncontrolops.DurableIssueTables
	withWisps := append(append([]string(nil), durable...), versioncontrolops.WispTables...)

	cursor := func(tables []string) string {
		t.Helper()
		c, err := te.store.GetChangeCursor(ctx, tables)
		if err != nil {
			t.Fatalf("GetChangeCursor: %v", err)
		}
		return c
	}
	stateHash := func() string {
		t.Helper()
		h, err := te.store.GetStateHash(ctx)
		if err != nil {
			t.Fatalf("GetStateHash: %v", err)
		}
		return h
	}
	newIssue := func(id string, ephemeral bool) *types.Issue {
		return &types.Issue{ID: id, Title: id, Status: types.StatusOpen, Priority: 2,
			IssueType: types.TypeTask, Ephemeral: ephemeral}
	}

	steps := []struct {
		name          string
		act           func() error
		wantDurable   bool
		wantWithWisps bool
		// churn marks a step that moves StateHash with no issue-graph change:
		// the false wake a StateHash-based watcher would take.
		churn bool
	}{
		{"create durable issue", func() error { return te.store.CreateIssue(ctx, newIssue("cc-1", false), "alice") }, true, true, false},
		{"read issue", func() error { _, err := te.store.GetIssue(ctx, "cc-1"); return err }, false, false, false},
		{"search issues", func() error { _, err := te.store.SearchIssues(ctx, "", types.IssueFilter{}); return err }, false, false, false},
		{"commit working set", func() error { return te.store.Commit(ctx, "cc commit") }, false, false, false},
		{"claim issue", func() error { return te.store.ClaimIssue(ctx, "cc-1", "alice") }, true, true, false},
		{"commit claim", func() error { return te.store.Commit(ctx, "cc claim") }, false, false, false},
		// A same-second refresh is a no-op UPDATE, so step past the second the
		// claim wrote.
		{"heartbeat lease", func() error {
			time.Sleep(1100 * time.Millisecond)
			return te.store.HeartbeatIssue(ctx, "cc-1", "alice")
		}, false, false, true},
		{"add label", func() error { return te.store.AddLabel(ctx, "cc-1", "human", "alice") }, true, true, false},
		{"add comment", func() error { _, err := te.store.AddIssueComment(ctx, "cc-1", "alice", "note"); return err }, true, true, false},
		// AddComment records an audit event in the dolt-ignored events table.
		{"record audit event", func() error { return te.store.AddComment(ctx, "cc-1", "alice", "note") }, false, false, true},
		{"create wisp", func() error { return te.store.CreateIssue(ctx, newIssue("cc-wisp-1", true), "alice") }, false, true, true},
	}

	for _, step := range steps {
		beforeDurable, beforeWisps, beforeState := cursor(durable), cursor(withWisps), stateHash()
		if err := step.act(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		movedDurable := cursor(durable) != beforeDurable
		movedWisps := cursor(withWisps) != beforeWisps
		movedState := stateHash() != beforeState
		t.Logf("%-22s durable cursor moved=%-5v +wisps cursor moved=%-5v StateHash moved=%v",
			step.name, movedDurable, movedWisps, movedState)
		if movedDurable != step.wantDurable {
			t.Errorf("%s: durable cursor moved=%v, want %v", step.name, movedDurable, step.wantDurable)
		}
		if step.churn && !movedState {
			t.Errorf("%s: StateHash did not move; this step no longer shows why a watcher cannot use it", step.name)
		}
		if movedWisps != step.wantWithWisps {
			t.Errorf("%s: cursor with wisps moved=%v, want %v", step.name, movedWisps, step.wantWithWisps)
		}
	}
}

// TestEmbeddedChangeCursorMovesOnPull pins the requirement the events table
// cannot meet: a change that arrives by merge (what `bd dolt pull` applies)
// moves the cursor, and ChangedTables names the table it touched.
func TestEmbeddedChangeCursorMovesOnPull(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	te := newTestEnv(t, "ccp")
	ctx := t.Context()
	tables := versioncontrolops.DurableIssueTables

	if err := te.store.CreateIssue(ctx, &types.Issue{ID: "ccp-1", Title: "base", Status: types.StatusOpen,
		Priority: 2, IssueType: types.TypeTask}, "alice"); err != nil {
		t.Fatalf("create base: %v", err)
	}
	if err := te.store.Commit(ctx, "base"); err != nil {
		t.Fatalf("commit base: %v", err)
	}

	// A peer's work: a label added on another branch, as a pull would fetch it.
	// The embedded engine holds the database exclusively while a connection is
	// open, so the peer branch is built on one connection that is closed again
	// before the store reads.
	db, cleanup, err := embeddeddolt.OpenSQL(ctx, te.dataDir, te.database, "main")
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("pin connection: %v", err)
	}
	for _, stmt := range []string{
		"CALL DOLT_BRANCH('peer')",
		"CALL DOLT_CHECKOUT('peer')",
		"INSERT INTO labels (issue_id, label) VALUES ('ccp-1', 'from-peer')",
		"CALL DOLT_COMMIT('-Am', 'peer label')",
		"CALL DOLT_CHECKOUT('main')",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("close connection: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("close peer database: %v", err)
	}

	before, err := te.store.GetChangeCursor(ctx, tables)
	if err != nil {
		t.Fatalf("cursor before pull: %v", err)
	}
	conflicts, err := te.store.Merge(ctx, "peer")
	if err != nil || len(conflicts) > 0 {
		t.Fatalf("merge peer: err=%v conflicts=%v", err, conflicts)
	}
	after, err := te.store.GetChangeCursor(ctx, tables)
	if err != nil {
		t.Fatalf("cursor after pull: %v", err)
	}
	if got := versioncontrolops.ChangedTables(before, after); len(got) != 1 || got[0] != "labels" {
		t.Fatalf("ChangedTables after pulling a label = %v, want [labels]", got)
	}
}

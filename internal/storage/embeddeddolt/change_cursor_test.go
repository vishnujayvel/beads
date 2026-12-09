//go:build cgo

package embeddeddolt_test

import (
	"slices"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
	"github.com/steveyegge/beads/internal/storage/versioncontrolops"
	"github.com/steveyegge/beads/internal/types"
)

// TestEmbeddedChangeCursorWakeSet pins what a `bd watch` wake source must
// see (GH#5267): every durable issue-graph write moves the durable cursor,
// uncommitted ones included; reads, commits, lease refreshes, audit events
// and wisp writes do not. The churn steps also move the whole-root
// StateHash, which is why a watcher cannot reuse it.
func TestEmbeddedChangeCursorWakeSet(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	te := newTestEnv(t, "cc")
	ctx := t.Context()
	durable := []storage.ChangePlane{storage.PlaneDurable}
	withWisps := []storage.ChangePlane{storage.PlaneDurable, storage.PlaneWisp}

	cursor := func(planes []storage.ChangePlane) string {
		t.Helper()
		c, err := te.store.GetChangeCursor(ctx, planes...)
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
	heartbeatAt := func() string {
		t.Helper()
		var at string
		te.queryScalar(t, ctx, "SELECT CAST(heartbeat_at AS CHAR) FROM leases WHERE issue_id = 'cc-1'", nil, &at)
		return at
	}
	newIssue := func(id string, ephemeral bool) *types.Issue {
		return &types.Issue{ID: id, Title: id, Status: types.StatusOpen, Priority: 2,
			IssueType: types.TypeTask, Ephemeral: ephemeral}
	}

	type step struct {
		name          string
		act           func() error
		wantDurable   bool
		wantWithWisps bool
		// churn marks a step that moves StateHash with no issue-graph change:
		// the false wake a StateHash-based watcher would take.
		churn bool
	}
	steps := []step{
		{name: "create durable issue", act: func() error { return te.store.CreateIssue(ctx, newIssue("cc-1", false), "alice") }, wantDurable: true, wantWithWisps: true},
		{name: "create second issue", act: func() error { return te.store.CreateIssue(ctx, newIssue("cc-2", false), "alice") }, wantDurable: true, wantWithWisps: true},
		{name: "read issue", act: func() error { _, err := te.store.GetIssue(ctx, "cc-1"); return err }},
		{name: "search issues", act: func() error { _, err := te.store.SearchIssues(ctx, "", types.IssueFilter{}); return err }},
		{name: "commit working set", act: func() error { return te.store.Commit(ctx, "cc commit") }},
		{name: "update title", act: func() error {
			return te.store.UpdateIssue(ctx, "cc-1", map[string]any{"title": "renamed"}, "alice")
		}, wantDurable: true, wantWithWisps: true},
		{name: "add blocking dependency", act: func() error {
			return te.store.AddDependency(ctx, &types.Dependency{IssueID: "cc-1", DependsOnID: "cc-2", Type: types.DepBlocks}, "alice")
		}, wantDurable: true, wantWithWisps: true},
		{name: "claim issue", act: func() error { return te.store.ClaimIssue(ctx, "cc-1", "alice") }, wantDurable: true, wantWithWisps: true},
		{name: "commit claim", act: func() error { return te.store.Commit(ctx, "cc claim") }},
		{name: "add label", act: func() error { return te.store.AddLabel(ctx, "cc-1", "human", "alice") }, wantDurable: true, wantWithWisps: true},
		{name: "add comment", act: func() error { _, err := te.store.AddIssueComment(ctx, "cc-1", "alice", "note"); return err }, wantDurable: true, wantWithWisps: true},
		// AddComment records an audit event in the dolt-ignored events table.
		{name: "record audit event", act: func() error { return te.store.AddComment(ctx, "cc-1", "alice", "note") }, churn: true},
		{name: "create wisp", act: func() error { return te.store.CreateIssue(ctx, newIssue("cc-wisp-1", true), "alice") }, wantWithWisps: true, churn: true},
		{name: "close blocker", act: func() error { return te.store.CloseIssue(ctx, "cc-2", "done", "alice", "") }, wantDurable: true, wantWithWisps: true},
	}

	for _, s := range steps {
		beforeDurable, beforeWisps, beforeState := cursor(durable), cursor(withWisps), stateHash()
		if err := s.act(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		movedDurable := cursor(durable) != beforeDurable
		movedWisps := cursor(withWisps) != beforeWisps
		movedState := stateHash() != beforeState
		t.Logf("%-24s durable cursor moved=%-5v +wisps cursor moved=%-5v StateHash moved=%v",
			s.name, movedDurable, movedWisps, movedState)
		if movedDurable != s.wantDurable {
			t.Errorf("%s: durable cursor moved=%v, want %v", s.name, movedDurable, s.wantDurable)
		}
		if movedWisps != s.wantWithWisps {
			t.Errorf("%s: cursor with wisps moved=%v, want %v", s.name, movedWisps, s.wantWithWisps)
		}
		if s.churn && !movedState {
			t.Errorf("%s: StateHash did not move; this step no longer shows why a watcher cannot use it", s.name)
		}
	}

	// The lease refresh is checked against the lease row itself rather than a
	// wall-clock assumption: wait until a refresh really rewrites heartbeat_at.
	beforeCursor, beforeState, beforeBeat := cursor(durable), stateHash(), heartbeatAt()
	deadline := time.Now().Add(5 * time.Second)
	for heartbeatAt() == beforeBeat {
		if time.Now().After(deadline) {
			t.Fatal("heartbeat never rewrote the lease row")
		}
		time.Sleep(200 * time.Millisecond)
		if err := te.store.HeartbeatIssue(ctx, "cc-1", "alice"); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
	}
	if cursor(durable) != beforeCursor {
		t.Error("a lease refresh moved the durable cursor")
	}
	if stateHash() == beforeState {
		t.Error("a lease refresh did not move StateHash; the churn claim needs revisiting")
	}
}

// TestEmbeddedChangeCursorSeesUncommittedWrites pins that a write left in the
// working set (batch or off auto-commit, server mode) moves the cursor while
// HEAD stays put.
func TestEmbeddedChangeCursorSeesUncommittedWrites(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	te := newTestEnv(t, "ccu")
	ctx := t.Context()
	if err := te.store.CreateIssue(ctx, &types.Issue{ID: "ccu-1", Title: "t", Status: types.StatusOpen,
		Priority: 2, IssueType: types.TypeTask}, "alice"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := te.store.Commit(ctx, "base"); err != nil {
		t.Fatalf("commit: %v", err)
	}
	headBefore, err := te.store.GetCurrentCommit(ctx)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	before, err := te.store.GetChangeCursor(ctx, storage.PlaneDurable)
	if err != nil {
		t.Fatalf("cursor: %v", err)
	}
	te.exec(t, ctx, "INSERT INTO labels (issue_id, label) VALUES ('ccu-1', 'uncommitted')")
	headAfter, err := te.store.GetCurrentCommit(ctx)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	if headAfter != headBefore {
		t.Fatalf("the raw insert moved HEAD %s -> %s; it must stay uncommitted", headBefore, headAfter)
	}
	after, err := te.store.GetChangeCursor(ctx, storage.PlaneDurable)
	if err != nil {
		t.Fatalf("cursor: %v", err)
	}
	changed, err := versioncontrolops.ChangedTables(before, after)
	if err != nil || !slices.Contains(changed, "labels") {
		t.Fatalf("ChangedTables after an uncommitted insert = %v (err %v), want labels", changed, err)
	}
}

// TestEmbeddedChangeCursorMovesOnMerge pins the requirement the events table
// cannot meet: a change that arrives by merge, as a pull applies it, moves the
// cursor. It merges a local branch in one process; a two-clone `bd dolt pull`
// over a remote is not exercised here.
func TestEmbeddedChangeCursorMovesOnMerge(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	te := newTestEnv(t, "ccp")
	ctx := t.Context()

	if err := te.store.CreateIssue(ctx, &types.Issue{ID: "ccp-1", Title: "base", Status: types.StatusOpen,
		Priority: 2, IssueType: types.TypeTask}, "alice"); err != nil {
		t.Fatalf("create base: %v", err)
	}
	if err := te.store.Commit(ctx, "base"); err != nil {
		t.Fatalf("commit base: %v", err)
	}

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

	before, err := te.store.GetChangeCursor(ctx, storage.PlaneDurable)
	if err != nil {
		t.Fatalf("cursor before merge: %v", err)
	}
	conflicts, err := te.store.Merge(ctx, "peer")
	if err != nil || len(conflicts) > 0 {
		t.Fatalf("merge peer: err=%v conflicts=%v", err, conflicts)
	}
	after, err := te.store.GetChangeCursor(ctx, storage.PlaneDurable)
	if err != nil {
		t.Fatalf("cursor after merge: %v", err)
	}
	if got, err := versioncontrolops.ChangedTables(before, after); err != nil || !slices.Contains(got, "labels") {
		t.Fatalf("ChangedTables after merging a label = %v (err %v), want it to contain labels", got, err)
	}
}

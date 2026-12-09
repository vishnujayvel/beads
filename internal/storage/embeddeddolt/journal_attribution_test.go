//go:build cgo

package embeddeddolt_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/types"
)

type journalAttributionRow struct {
	op          string
	id          string
	actor       string
	attribution sql.NullString
}

func readJournalAttribution(t *testing.T, env *testEnv) []journalAttributionRow {
	t.Helper()
	ctx := context.Background()
	db, cleanup, err := embeddeddolt.OpenSQL(ctx, env.dataDir, env.database, "main")
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	defer cleanup()
	rows, err := db.QueryContext(ctx,
		"SELECT op, issue_id, actor, CAST(attribution AS CHAR) FROM bd_events_journal ORDER BY seq ASC")
	if err != nil {
		t.Fatalf("query journal: %v", err)
	}
	defer rows.Close()
	var out []journalAttributionRow
	for rows.Next() {
		var r journalAttributionRow
		if err := rows.Scan(&r.op, &r.id, &r.actor, &r.attribution); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return out
}

// TestEventsJournal_AttributionRidesEveryWriteWithoutTouchingOwnership pins
// the two halves of GH#6880: a write made under an attribution context
// records how it was made on every journal row it produces, whatever the
// write path, and the attribution changes no ownership decision. Alice's
// agent claims an issue; Alice herself, with no agent, may still close it,
// and both rows name Alice as the actor.
func TestEventsJournal_AttributionRidesEveryWriteWithoutTouchingOwnership(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	env := newTestEnv(t, "wa")
	store := env.store
	store.SetEventsJournalEnabled(true)

	plain := context.Background()
	agent := issueops.WithWriteAttribution(plain, issueops.WriteAttribution{Via: "claude-code", ActorSource: "env"})

	if err := store.CreateIssue(agent, &types.Issue{ID: "wa-1", Title: "agent work", IssueType: types.TypeTask,
		Status: types.StatusOpen, Priority: 2}, "alice"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := store.CreateIssue(plain, &types.Issue{ID: "wa-2", Title: "blocker", IssueType: types.TypeTask,
		Status: types.StatusOpen, Priority: 2}, "alice"); err != nil {
		t.Fatalf("create blocker: %v", err)
	}
	if err := store.UpdateIssue(agent, "wa-1", map[string]any{"title": "agent work, renamed"}, "alice"); err != nil {
		t.Fatalf("update: %v", err)
	}
	if err := store.AddLabel(agent, "wa-1", "human", "alice"); err != nil {
		t.Fatalf("label: %v", err)
	}
	if _, err := store.AddIssueComment(agent, "wa-1", "alice", "found it"); err != nil {
		t.Fatalf("comment: %v", err)
	}
	if err := store.AddDependency(agent, &types.Dependency{IssueID: "wa-1", DependsOnID: "wa-2",
		Type: types.DepRelatesTo}, "alice"); err != nil {
		t.Fatalf("dependency: %v", err)
	}
	if err := store.ClaimIssue(agent, "wa-1", "alice"); err != nil {
		t.Fatalf("agent claim: %v", err)
	}
	// Ownership follows the actor alone: Alice closes the issue her agent
	// claimed, with no attribution of her own.
	if err := store.CloseIssue(plain, "wa-1", "done", "alice", ""); err != nil {
		t.Fatalf("alice closing her agent's claim was refused: %v", err)
	}

	rows := readJournalAttribution(t, env)
	if len(rows) == 0 {
		t.Fatal("journal recorded nothing")
	}
	var attributed, plainRows int
	for _, r := range rows {
		if r.actor != "alice" {
			t.Errorf("%s %s: actor %q, want alice (attribution must not replace the actor)", r.op, r.id, r.actor)
		}
		if !r.attribution.Valid {
			plainRows++
			continue
		}
		attributed++
		var got issueops.WriteAttribution
		if err := json.Unmarshal([]byte(r.attribution.String), &got); err != nil {
			t.Fatalf("%s %s: attribution %q is not JSON: %v", r.op, r.id, r.attribution.String, err)
		}
		if got.Via != "claude-code" || got.ActorSource != "env" {
			t.Errorf("%s %s: attribution %+v, want via=claude-code actor_source=env", r.op, r.id, got)
		}
		if r.id == "wa-2" {
			t.Errorf("%s %s: a write made without attribution carries one", r.op, r.id)
		}
	}
	t.Logf("journal rows: %d attributed, %d plain", attributed, plainRows)
	if attributed < 6 {
		t.Errorf("only %d rows carry the agent attribution; every agent write path must", attributed)
	}
	if plainRows < 2 {
		t.Errorf("only %d plain rows; the blocker create and Alice's close must carry none", plainRows)
	}
	for _, r := range rows {
		if r.op == "close" && r.attribution.Valid {
			t.Errorf("Alice's own close carries attribution %s", r.attribution.String)
		}
	}
}

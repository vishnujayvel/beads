package protocol

import (
	"encoding/json"
	"testing"
)

// TestProtocol_WaitsForAppearsInBlocked asserts that an issue blocked by a
// waits-for dependency appears in bd blocked output. Previously,
// GetBlockedIssues only checked 'blocks' deps, making waits-for blocked
// issues invisible to both bd ready and bd blocked.
func TestProtocol_WaitsForAppearsInBlocked(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)

	// Create a spawner (parent) and a gate issue
	spawner := w.create("--title", "Spawner", "--type", "epic")
	gate := w.create("--title", "Gate issue", "--type", "task")

	// Create a child of the spawner so the waits-for gate is active.
	// The all-children gate blocks while any child of the spawner is active.
	_ = w.create("--title", "Child task", "--type", "task", "--parent", spawner)

	// Add waits-for dependency: gate waits-for spawner's children
	w.run("dep", "add", gate, spawner, "--type", "waits-for")

	// Verify gate does NOT appear in bd ready
	readyIDs := parseReadyIDs(t, w)
	if readyIDs[gate] {
		t.Errorf("gate issue %s should NOT be in bd ready (has waits-for dep on %s)", gate, spawner)
	}

	// Verify gate DOES appear in bd blocked
	blockedOut := w.run("blocked", "--json")
	var blocked []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(blockedOut), &blocked); err != nil {
		t.Fatalf("failed to parse bd blocked --json: %v\noutput: %s", err, blockedOut)
	}

	found := false
	for _, b := range blocked {
		if b.ID == gate {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("gate issue %s should appear in bd blocked (waits-for %s with active child)",
			gate, spawner)
	}
}

// TestProtocol_BlockedParentFilterIsTransitive pins `bd blocked --parent <id>`
// to the scope `bd ready --parent` uses (GH#3396): every descendant by
// parent-child edge, plus dotted ids that have no parent-child edge.
func TestProtocol_BlockedParentFilterIsTransitive(t *testing.T) {
	t.Parallel()
	w := newWorkspace(t)

	epic := w.create("--title", "Program epic", "--type", "epic")
	other := w.create("--title", "Other epic", "--type", "epic")
	child := w.create("--title", "Work package", "--type", "task", "--parent", epic)
	// Control: a dotted grandchild, also linked by parent-child edges.
	dottedGrandchild := w.create("--title", "Unit under the work package", "--type", "task", "--parent", child)
	// Regression: reached only through an explicit parent-child edge, so its
	// id does not start with the epic's.
	adopted := w.create("--title", "Adopted child (edge, not dotted id)", "--type", "task")
	w.run("dep", "add", adopted, epic, "--type", "parent-child")
	edgeGrandchild := w.create("--title", "Child of the adopted child", "--type", "task", "--parent", adopted)
	// Excluded: a dotted id under the epic that now belongs to another parent.
	reparented := w.create("--title", "Moved to the other epic", "--type", "task", "--parent", epic)
	w.run("update", reparented, "--parent", other)
	unrelated := w.create("--title", "Unrelated blocked work", "--type", "task")

	blocker := w.create("--title", "Blocker", "--type", "task")
	for _, id := range []string{dottedGrandchild, edgeGrandchild, reparented, unrelated} {
		w.run("dep", "add", id, blocker)
	}

	out := w.run("blocked", "--parent", epic, "--json")
	var got []string
	for _, item := range parseJSONOutput(t, out) {
		if id, ok := item["id"].(string); ok {
			got = append(got, id)
		}
	}
	requireStringSetEqual(t, got, []string{dottedGrandchild, edgeGrandchild},
		"`bd blocked --parent "+epic+"` blocked descendants")
}

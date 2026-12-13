//go:build cgo

package embeddeddolt_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/steveyegge/beads/internal/types"
	publicops "github.com/steveyegge/beads/issueops"
)

// TestEmbeddedWaitsForStallGateMatchesReadiness ties the #7292 gate to ready
// work. Each shape is built through the store's single-edge write, which
// does not run the gate, except its last edge, which goes through
// DependencyEditor. Where the gate refuses that edge, the test stores it
// anyway and requires that nothing on the loop the refusal names is ready
// (a spawner the loop leaves through one of its children may be: the gate
// waits on the child);
// where the gate accepts it, something in the shape must be. Every spawner already has a
// child, so a refused shape is stalled now, not only once it fans out.
func TestEmbeddedWaitsForStallGateMatchesReadiness(t *testing.T) {
	skipUnlessEmbeddedDolt(t)

	type edge struct {
		source, target string
		depType        types.DependencyType
	}
	pc, blk, wf := types.DepParentChild, types.DepBlocks, types.DepWaitsFor
	// Test-only spellings of a stored waits-for edge carrying gate metadata.
	gateMetadata := map[types.DependencyType]string{
		"test-waits-for-any":         `{"gate":"any-children"}`,
		"test-waits-for-also-blocks": `{"gate":"all-children","also_blocks":true}`,
	}
	wfAny, wfAlso := types.DependencyType("test-waits-for-any"), types.DependencyType("test-waits-for-also-blocks")
	chain := func(top string, depth int) ([]edge, string) {
		var edges []edge
		parent := top
		for i := 1; i <= depth; i++ {
			node := fmt.Sprintf("%sd%d", top, i)
			edges = append(edges, edge{node, parent, pc})
			parent = node
		}
		return edges, parent
	}
	horizon := func(depth int) []edge {
		edges, deepest := chain("p", depth)
		return append(edges, edge{"leaf", deepest, pc}, edge{"p", deepest, wf})
	}

	tests := []struct {
		name string
		// edges ends with the edge the gate decides.
		edges     []edge
		wantStall bool
	}{
		{
			name:  "parent waits for its own child",
			edges: []edge{{"c", "p", pc}, {"g", "c", pc}, {"p", "c", wf}},
		},
		{
			name:      "parent waits for a node that blocks on its child",
			edges:     []edge{{"c", "p", pc}, {"m", "c", blk}, {"m1", "m", pc}, {"p", "m", wf}},
			wantStall: true,
		},
		{
			name:      "the spawner blocks on its waiter",
			edges:     []edge{{"s", "w", blk}, {"s1", "s", pc}, {"w", "s", wf}},
			wantStall: true,
		},
		{
			name:      "a spawner's child blocks on the waiter",
			edges:     []edge{{"c", "s", pc}, {"c", "w", blk}, {"w", "s", wf}},
			wantStall: true,
		},
		{
			name:  "a sibling aggregator",
			edges: []edge{{"s", "r", pc}, {"a", "r", pc}, {"s1", "s", pc}, {"a", "s", wf}},
		},
		{
			// One stuck child does not hold an any-children gate while a
			// sibling can close.
			name:  "an any-children spawner's child blocks on the waiter",
			edges: []edge{{"c", "s", pc}, {"s2", "s", pc}, {"w", "s", wfAny}, {"c", "w", blk}},
		},
		{
			name: "an also_blocks gate on a spawner that waits on its own subtree",
			edges: []edge{
				{"sc", "s", pc}, {"scc", "sc", pc}, {"s", "sc", wf}, {"p", "s", wfAlso}, {"scc", "p", blk},
			},
			wantStall: true,
		},
		{
			// 4 and 5 straddle issueops' subtreeWalkDepth (4).
			name:  "a waits-for target at the subtree horizon",
			edges: horizon(4),
		},
		{
			name:      "a waits-for target past the subtree horizon",
			edges:     horizon(5),
			wantStall: true,
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			prefix := fmt.Sprintf("wfr%d", i)
			te := newTestEnv(t, prefix)
			id := func(key string) string { return prefix + "-" + key }

			members := map[string]bool{}
			childOf := map[[2]string]bool{}
			for _, e := range tt.edges {
				if e.depType == pc {
					childOf[[2]string{id(e.source), id(e.target)}] = true
				}
				for _, key := range []string{e.source, e.target} {
					if _, seen := members[id(key)]; seen {
						continue
					}
					members[id(key)] = true
					issue := &types.Issue{ID: id(key), Title: key, Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask}
					if err := te.store.CreateIssue(ctx, issue, "tester"); err != nil {
						t.Fatalf("create %s: %v", key, err)
					}
				}
			}
			store := func(e edge) {
				t.Helper()
				dep := &types.Dependency{IssueID: id(e.source), DependsOnID: id(e.target), Type: e.depType}
				if metadata, ok := gateMetadata[e.depType]; ok {
					dep.Type, dep.Metadata = wf, metadata
				}
				if err := te.store.AddDependency(ctx, dep, "tester"); err != nil {
					t.Fatalf("store %s -> %s (%s): %v", e.source, e.target, e.depType, err)
				}
			}
			last := tt.edges[len(tt.edges)-1]
			for _, e := range tt.edges[:len(tt.edges)-1] {
				store(e)
			}

			editor, err := te.store.DependencyEditor()
			if err != nil {
				t.Fatalf("DependencyEditor(): %v", err)
			}
			_, err = editor.AddDependencies(ctx, publicops.AddDependenciesRequest{
				Actor: "tester",
				Edges: []publicops.DependencyEdge{{IssueID: id(last.source), DependsOnID: id(last.target), Type: last.depType}},
			})
			var stall *publicops.WaitsForStallError
			refused := errors.As(err, &stall)
			if err != nil && !refused {
				t.Fatalf("closing edge: %v", err)
			}
			if refused != tt.wantStall {
				t.Fatalf("gate refused = %v (err %v), want %v", refused, err, tt.wantStall)
			}
			if refused {
				store(last)
				members = map[string]bool{}
				for i, node := range stall.Path {
					fanout := i+1 < len(stall.Path) && childOf[[2]string{stall.Path[i+1], node}]
					members[node] = !fanout
				}
			}

			ready, err := te.store.GetReadyWork(ctx, types.WorkFilter{})
			if err != nil {
				t.Fatalf("GetReadyWork: %v", err)
			}
			var readyMembers []string
			for _, issue := range ready {
				if members[issue.ID] {
					readyMembers = append(readyMembers, issue.ID)
				}
			}
			if stalled := len(readyMembers) == 0; stalled != tt.wantStall {
				t.Fatalf("ready members %v: stalled = %v, want %v — the gate and ready work disagree", readyMembers, stalled, tt.wantStall)
			}
		})
	}
}

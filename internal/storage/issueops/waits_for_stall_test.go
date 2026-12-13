package issueops

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
	publicops "github.com/steveyegge/beads/issueops"
)

// stallEdge is one stored edge: source waits on target by type.
type stallEdge struct {
	source, target string
	depType        types.DependencyType
}

// Test-only spellings of a waits-for edge carrying gate metadata.
const (
	wfAny  types.DependencyType = "test-waits-for-any"
	wfAlso types.DependencyType = "test-waits-for-also-blocks"
)

func stallGraphOf(edges ...stallEdge) *WaitsForStallGraph {
	g := NewWaitsForStallGraph()
	for _, e := range edges {
		switch e.depType {
		case wfAny:
			g.add(e.source, e.target, types.DepWaitsFor, `{"gate":"any-children"}`)
		case wfAlso:
			g.add(e.source, e.target, types.DepWaitsFor, `{"gate":"all-children","also_blocks":true}`)
		default:
			g.add(e.source, e.target, e.depType, "")
		}
	}
	return g
}

// chainUnder returns the parent-child edges hanging a chain of depth nodes
// under top, deepest last, and the deepest node.
func chainUnder(top string, depth int) ([]stallEdge, string) {
	var edges []stallEdge
	parent := top
	for i := 1; i <= depth; i++ {
		node := fmt.Sprintf("%s.%d", top, i)
		edges = append(edges, stallEdge{node, parent, types.DepParentChild})
		parent = node
	}
	return edges, parent
}

// TestWaitsForStallGraphStallThroughEdges pins the walk behind #7292. Each
// graph already holds the new edge, as the end gates' graphs do. The shapes
// that stay legal were checked against bd on main: a parent waiting for its
// own child leaves the children in bd ready, while the refused shapes leave
// nothing ready once the spawner has a child.
func TestWaitsForStallGraphStallThroughEdges(t *testing.T) {
	t.Parallel()
	const (
		pc  = types.DepParentChild
		blk = types.DepBlocks
		cb  = types.DepConditionalBlocks
		wf  = types.DepWaitsFor
	)

	tests := []struct {
		name  string
		graph []stallEdge
		edges [][2]string
		// wantPath is the rendered loop, "" for no stall.
		wantPath    string
		wantWaiter  string
		wantSpawner string
	}{
		{
			// #7292's second marker case: the hop lands outside the parent's
			// subtree, on a node that blocks on the parent's child.
			name:        "parent waits for a node that blocks on its child",
			graph:       []stallEdge{{"child", "parent", pc}, {"mid", "child", blk}, {"parent", "mid", wf}},
			edges:       [][2]string{{"parent", "mid"}},
			wantPath:    "parent → mid → child → parent",
			wantWaiter:  "parent",
			wantSpawner: "mid",
		},
		{
			name:        "the same loop closed by its blocking edge",
			graph:       []stallEdge{{"child", "parent", pc}, {"mid", "child", blk}, {"parent", "mid", wf}},
			edges:       [][2]string{{"mid", "child"}},
			wantPath:    "mid → child → parent → mid",
			wantWaiter:  "parent",
			wantSpawner: "mid",
		},
		{
			name:        "the same loop closed by its parent-child edge",
			graph:       []stallEdge{{"child", "parent", pc}, {"mid", "child", blk}, {"parent", "mid", wf}},
			edges:       [][2]string{{"child", "parent"}},
			wantPath:    "child → parent → mid → child",
			wantWaiter:  "parent",
			wantSpawner: "mid",
		},
		{
			name:        "a conditional-blocks hop carries like blocks",
			graph:       []stallEdge{{"child", "parent", pc}, {"mid", "child", cb}, {"parent", "mid", wf}},
			edges:       [][2]string{{"parent", "mid"}},
			wantPath:    "parent → mid → child → parent",
			wantWaiter:  "parent",
			wantSpawner: "mid",
		},
		{
			// No hierarchy: the spawner blocks on the waiter, so the
			// spawner's children inherit its blocked state.
			name:        "the spawner blocks on its waiter",
			graph:       []stallEdge{{"spawner", "waiter", blk}, {"waiter", "spawner", wf}},
			edges:       [][2]string{{"waiter", "spawner"}},
			wantPath:    "waiter → spawner → waiter",
			wantWaiter:  "waiter",
			wantSpawner: "spawner",
		},
		{
			name:        "two waits-for gates on each other",
			graph:       []stallEdge{{"a", "b", wf}, {"b", "a", wf}},
			edges:       [][2]string{{"b", "a"}},
			wantPath:    "b → a → b",
			wantWaiter:  "b",
			wantSpawner: "a",
		},
		{
			// The spawner's parent is blocked from outside its subtree, and
			// that reaches the spawner's children through the hierarchy.
			name:        "the spawner's parent blocks on the waiter",
			graph:       []stallEdge{{"spawner", "epic", pc}, {"epic", "waiter", blk}, {"waiter", "spawner", wf}},
			edges:       [][2]string{{"waiter", "spawner"}},
			wantPath:    "waiter → spawner → epic → waiter",
			wantWaiter:  "waiter",
			wantSpawner: "spawner",
		},
		{
			// The gate waits on every child of the spawner: one that blocks on
			// the waiter never closes, whatever the spawner does.
			name:        "a spawner's child blocks on the waiter",
			graph:       []stallEdge{{"c", "s", pc}, {"c", "w", blk}, {"w", "s", wf}},
			edges:       [][2]string{{"w", "s"}},
			wantPath:    "w → s → c → w",
			wantWaiter:  "w",
			wantSpawner: "s",
		},
		{
			name:        "a spawner's child blocks on the waiter, closed by the blocking edge",
			graph:       []stallEdge{{"c", "s", pc}, {"c", "w", blk}, {"w", "s", wf}},
			edges:       [][2]string{{"c", "w"}},
			wantPath:    "c → w → s → c",
			wantWaiter:  "w",
			wantSpawner: "s",
		},
		{
			// The new parent-child edge is crossed spawner to child, as the
			// gate's fanout hop.
			name:        "a spawner's child blocks on the waiter, closed by the parent-child edge",
			graph:       []stallEdge{{"c", "s", pc}, {"c", "w", blk}, {"w", "s", wf}},
			edges:       [][2]string{{"c", "s"}},
			wantPath:    "s → c → w → s",
			wantWaiter:  "w",
			wantSpawner: "s",
		},
		{
			name:  "an any-children spawner's child blocks on the waiter, closed by the parent-child edge",
			graph: []stallEdge{{"c", "s", pc}, {"c", "w", blk}, {"w", "s", wfAny}},
			edges: [][2]string{{"c", "s"}},
		},
		{
			// An any-children gate clears when one child closes, so one stuck
			// child does not hold it.
			name:  "an any-children spawner's child blocks on the waiter",
			graph: []stallEdge{{"c", "s", pc}, {"c", "w", blk}, {"w", "s", wfAny}},
			edges: [][2]string{{"w", "s"}},
		},
		{
			// A spawner darkened from outside its subtree holds every child,
			// so any-children stalls too.
			name:        "an any-children spawner blocks on the waiter",
			graph:       []stallEdge{{"s", "w", blk}, {"w", "s", wfAny}},
			edges:       [][2]string{{"w", "s"}},
			wantPath:    "w → s → w",
			wantWaiter:  "w",
			wantSpawner: "s",
		},
		{
			// also_blocks waits on the spawner itself too, so a reason inside
			// the spawner's own subtree holds it: P waits on S, S on its child
			// Sc's children, and Sc's child blocks on P.
			name: "an also_blocks gate on a spawner that waits on its own subtree",
			graph: []stallEdge{
				{"sc", "s", pc}, {"scc", "sc", pc}, {"scc", "p", blk},
				{"s", "sc", wf}, {"p", "s", wfAlso},
			},
			edges:       [][2]string{{"p", "s"}},
			wantPath:    "p → s → sc → scc → p",
			wantWaiter:  "p",
			wantSpawner: "s",
		},
		{
			name: "the same subtree wait under a plain gate",
			graph: []stallEdge{
				{"sc", "s", pc}, {"scc", "sc", pc}, {"scc", "p", blk},
				{"s", "sc", wf}, {"p", "s", wf},
			},
			edges: [][2]string{{"p", "s"}},
		},
		{
			// The close-gate idiom the hierarchy refusal recommends: a parent
			// waiting for its own child's children darkens neither, because
			// its reason is inside its own subtree (#6506).
			name:  "parent waits for its own child",
			graph: []stallEdge{{"child", "parent", pc}, {"parent", "child", wf}},
			edges: [][2]string{{"parent", "child"}, {"child", "parent"}},
		},
		{
			name:  "parent waits for its own grandchild",
			graph: []stallEdge{{"child", "parent", pc}, {"grand", "child", pc}, {"parent", "grand", wf}},
			edges: [][2]string{{"parent", "grand"}, {"grand", "child"}},
		},
		{
			name:  "parent waits for a child that blocks on a sibling",
			graph: []stallEdge{{"a", "parent", pc}, {"b", "parent", pc}, {"a", "b", blk}, {"parent", "a", wf}},
			edges: [][2]string{{"parent", "a"}},
		},
		{
			name:  "a sibling aggregator is not a loop",
			graph: []stallEdge{{"spawner", "root", pc}, {"aggregate", "root", pc}, {"aggregate", "spawner", wf}},
			edges: [][2]string{{"aggregate", "spawner"}},
		},
		{
			name:  "a stall the new edge is not on does not block it",
			graph: []stallEdge{{"child", "parent", pc}, {"mid", "child", blk}, {"parent", "mid", wf}, {"other", "parent", blk}},
			edges: [][2]string{{"other", "parent"}},
		},
		{
			name:  "no waits-for edge anywhere",
			graph: []stallEdge{{"a", "b", blk}},
			edges: [][2]string{{"a", "b"}},
		},
		{
			name:  "an external spawner has no local path back",
			graph: []stallEdge{{"a", "external:other:x", wf}},
			edges: [][2]string{{"a", "external:other:x"}},
		},
		{
			// A loop of scheduling hops only is the cycle gate's refusal.
			name:  "a scheduling-only loop is left to the cycle gate",
			graph: []stallEdge{{"a", "b", blk}, {"b", "a", blk}, {"c", "a", wf}},
			edges: [][2]string{{"a", "b"}},
		},
		{
			name:  "empty, self and unstored pairs are skipped",
			graph: []stallEdge{{"child", "parent", pc}, {"mid", "child", blk}, {"parent", "mid", wf}},
			edges: [][2]string{{"", "parent"}, {"parent", ""}, {"parent", "parent"}, {"child", "mid"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := stallGraphOf(tt.graph...).StallThroughEdges(tt.edges)
			if tt.wantPath == "" {
				if got != nil {
					t.Fatalf("stall = %v, want none", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("stall = nil, want %q", tt.wantPath)
			}
			if path := strings.Join(got.Path, " → "); path != tt.wantPath {
				t.Errorf("path = %q, want %q", path, tt.wantPath)
			}
			if got.Waiter != tt.wantWaiter || got.Spawner != tt.wantSpawner {
				t.Errorf("waiter/spawner = %s/%s, want %s/%s", got.Waiter, got.Spawner, tt.wantWaiter, tt.wantSpawner)
			}
		})
	}
}

func TestWaitsForStallErrorIsADependencyCycle(t *testing.T) {
	t.Parallel()
	err := error(&publicops.WaitsForStallError{Path: []string{"p", "m", "c", "p"}, Waiter: "p", Spawner: "m"})
	if !errors.Is(err, publicops.ErrDependencyCycle) {
		t.Fatalf("errors.Is(%v, ErrDependencyCycle) = false, want true", err)
	}
	want := "dependency cycle through a waits-for gate: p → m → c → p (p waits for m's children, and this path keeps them blocked for as long as p is; no edges added)"
	if err.Error() != want {
		t.Errorf("message = %q\nwant      %q", err.Error(), want)
	}
}

// TestWaitsForStallGraphHonorsTheSubtreeHorizon pins the descendant test to
// subtreeWalkDepth, the horizon to which readiness reads a reason as inside its
// holder's subtree (TestParentChildCascade_ReasonAtTheWalkHorizon and
// _ReasonPastTheWalkHorizon). A parent waiting for a descendant at the horizon
// darkens nothing; one level further, readiness reads the reason as exogenous
// and the subtree stays dark, so the gate refuses it.
func TestWaitsForStallGraphHonorsTheSubtreeHorizon(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		depth     int
		wantStall bool
	}{
		{depth: subtreeWalkDepth, wantStall: false},
		{depth: subtreeWalkDepth + 1, wantStall: true},
	} {
		t.Run(fmt.Sprintf("depth %d", tt.depth), func(t *testing.T) {
			t.Parallel()
			edges, deepest := chainUnder("p", tt.depth)
			edges = append(edges, stallEdge{"p", deepest, types.DepWaitsFor})
			got := stallGraphOf(edges...).StallThroughEdges([][2]string{{"p", deepest}})
			if (got != nil) != tt.wantStall {
				t.Fatalf("stall = %v, want stall %v", got, tt.wantStall)
			}
		})
	}
}

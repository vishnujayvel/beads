package issueops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/steveyegge/beads/internal/types"
	publicops "github.com/steveyegge/beads/issueops"
)

// WaitsForStallGraph is the readiness graph the waits-for stall gate walks
// (#7292): the scheduling edges, typed, plus waits-for. The cycle gate leaves
// waits-for out because its gate clears on the spawner's children, not on the
// spawner; but when those children cannot close while the waiter is open, the
// gate never clears and nothing on the loop is ever ready.
//
// A loop stalls only if every hop on it carries blockedness:
//
//   - A blocks or conditional-blocks hop always does: its target stays open for
//     as long as anything blocks it.
//   - A parent-child hop carries only the parent's EXOGENOUS blockedness (#6506,
//     parentsExplainedBySubtreeSQL): a reason that targets the parent's own
//     subtree, within subtreeWalkDepth levels, darkens no child. So a parent
//     waiting for its own child, the close-gate idiom, is not a stall.
//   - A waits-for hop waits on the spawner's children. They stay open when the
//     spawner darkens them (as through parent-child) and, for an all-children
//     gate, when any one of them is blocked for a reason of its own. An
//     also_blocks edge also waits on the spawner itself, like a blocks hop.
//
// The gate is structural, like the cycle gate: it reads no status, so it
// refuses a loop through a closed issue, and it refuses a loop whose spawner
// has no child yet, which stalls as soon as the spawner fans out.
type WaitsForStallGraph struct {
	parents  map[string][]string // parent-child: child -> parents
	children map[string][]string // parent-child: parent -> children
	blockers map[string][]string // the other scheduling edges
	waitsFor map[string][]stallWait
}

type stallWait struct {
	spawner     string
	allChildren bool
	alsoBlocks  bool
}

// NewWaitsForStallGraph returns an empty graph for the Append readers.
func NewWaitsForStallGraph() *WaitsForStallGraph {
	return &WaitsForStallGraph{
		parents:  make(map[string][]string),
		children: make(map[string][]string),
		blockers: make(map[string][]string),
		waitsFor: make(map[string][]stallWait),
	}
}

// HasWaitsFor reports whether the graph holds a waits-for edge, without which
// no loop can stall.
func (g *WaitsForStallGraph) HasWaitsFor() bool {
	return len(g.waitsFor) > 0
}

// AppendWaitsForEdgesInTx adds only the waits-for edges from the given tables,
// so a caller can skip the full read when there are none.
func AppendWaitsForEdgesInTx(ctx context.Context, tx DBTX, depTables []string, g *WaitsForStallGraph) error {
	return appendStallRowsInTx(ctx, tx, depTables, "WHERE type = ?", []any{string(types.DepWaitsFor)},
		func(issueID, dependsOnID string, depType types.DependencyType, metadata string) {
			g.add(issueID, dependsOnID, depType, metadata)
		})
}

// AppendWaitsForStallScheduleInTx adds the scheduling edges from the given
// tables, completing a graph AppendWaitsForEdgesInTx started.
func AppendWaitsForStallScheduleInTx(ctx context.Context, tx DBTX, depTables []string, g *WaitsForStallGraph) error {
	return appendStallRowsInTx(ctx, tx, depTables, "", nil,
		func(issueID, dependsOnID string, depType types.DependencyType, metadata string) {
			if types.IsSchedulingEdge(depType) {
				g.add(issueID, dependsOnID, depType, metadata)
			}
		})
}

// AppendSchedulingAndStallGraphsInTx fills AppendSchedulingGraphInTx's graph
// and a WaitsForStallGraph from one read of the given tables.
func AppendSchedulingAndStallGraphsInTx(ctx context.Context, tx DBTX, depTables []string, scheduling map[string][]string, g *WaitsForStallGraph) error {
	return appendStallRowsInTx(ctx, tx, depTables, "", nil,
		func(issueID, dependsOnID string, depType types.DependencyType, metadata string) {
			if types.IsSchedulingEdge(depType) {
				scheduling[issueID] = append(scheduling[issueID], dependsOnID)
			}
			g.add(issueID, dependsOnID, depType, metadata)
		})
}

//nolint:gosec // G201: depTable is "dependencies" or "wisp_dependencies"; where is a constant.
func appendStallRowsInTx(ctx context.Context, tx DBTX, depTables []string, where string, args []any,
	visit func(issueID, dependsOnID string, depType types.DependencyType, metadata string)) error {
	for _, depTable := range depTables {
		rows, err := tx.QueryContext(ctx, fmt.Sprintf(`
			SELECT issue_id, %s AS depends_on_id, type, metadata
			FROM %s
			%s
		`, DepTargetExpr, depTable, where), args...)
		if err != nil {
			return fmt.Errorf("dependency graph: query %s: %w", depTable, err)
		}
		for rows.Next() {
			var issueID, dependsOnID, depType string
			var metadata sql.NullString
			if err := rows.Scan(&issueID, &dependsOnID, &depType, &metadata); err != nil {
				_ = rows.Close()
				return fmt.Errorf("dependency graph: scan %s: %w", depTable, err)
			}
			visit(issueID, dependsOnID, types.DependencyType(depType), metadata.String)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("dependency graph: rows %s: %w", depTable, err)
		}
	}
	return nil
}

func (g *WaitsForStallGraph) add(source, target string, depType types.DependencyType, metadata string) {
	switch {
	case depType == types.DepParentChild:
		g.parents[source] = append(g.parents[source], target)
		g.children[target] = append(g.children[target], source)
	case types.IsSchedulingEdge(depType):
		g.blockers[source] = append(g.blockers[source], target)
	case depType == types.DepWaitsFor:
		g.waitsFor[source] = append(g.waitsFor[source], newStallWait(target, metadata))
	}
}

// newStallWait reads the gate the way waitsForGateBlockedSQL does: a missing
// or unreadable gate is all-children, and also_blocks defaults to false.
func newStallWait(spawner, metadata string) stallWait {
	w := stallWait{spawner: spawner, allChildren: types.ParseWaitsForGateMetadata(metadata) == types.WaitsForAllChildren}
	var meta types.WaitsForMeta
	if json.Unmarshal([]byte(metadata), &meta) == nil {
		w.alsoBlocks = meta.AlsoBlocks
	}
	return w
}

// stallHop is how a node was reached, which decides which of its own reasons
// keep it blocked: every reason after a blocking hop, only the exogenous ones
// after a parent-child or waits-for hop.
type stallHop uint8

const (
	hopBlocks stallHop = iota
	hopParent
	hopWaits
)

// stallState is one node of the search. fanout is set when the node was
// reached as the spawner of an all-children gate, so its children are steps
// too; viaWait marks the hop that reached it as a waits-for edge.
type stallState struct {
	node    string
	in      stallHop
	fanout  bool
	viaWait bool
	sawWait bool
}

func (g *WaitsForStallGraph) waitState(w stallWait) stallState {
	in := hopWaits
	if w.alsoBlocks {
		in = hopBlocks
	}
	return stallState{node: w.spawner, in: in, fanout: w.allChildren, viaWait: true, sawWait: true}
}

// next lists the states one hop on from at, keeping only hops that carry its
// blockedness.
func (g *WaitsForStallGraph) next(at stallState, descends func(string, string) bool) []stallState {
	var out []stallState
	exogenous := func(target string) bool { return at.in == hopBlocks || !descends(target, at.node) }
	for _, parent := range g.parents[at.node] {
		out = append(out, stallState{node: parent, in: hopParent, sawWait: at.sawWait})
	}
	for _, blocker := range g.blockers[at.node] {
		if exogenous(blocker) {
			out = append(out, stallState{node: blocker, in: hopBlocks, sawWait: at.sawWait})
		}
	}
	for _, w := range g.waitsFor[at.node] {
		if exogenous(w.spawner) {
			out = append(out, g.waitState(w))
		}
	}
	if at.fanout {
		for _, child := range g.children[at.node] {
			out = append(out, stallState{node: child, in: hopBlocks, sawWait: at.sawWait})
		}
	}
	return out
}

// isDescendant reports whether node lies within subtreeWalkDepth parent-child
// levels below ancestor, the horizon to which readiness decides "inside my own
// subtree".
func (g *WaitsForStallGraph) isDescendant(node, ancestor string) bool {
	level := []string{node}
	seen := map[string]bool{node: true}
	for depth := 0; depth < subtreeWalkDepth && len(level) > 0; depth++ {
		var up []string
		for _, at := range level {
			for _, parent := range g.parents[at] {
				if parent == ancestor {
					return true
				}
				if !seen[parent] {
					seen[parent] = true
					up = append(up, parent)
				}
			}
		}
		level = up
	}
	return false
}

// StallThroughEdges returns the stall the first of edges closes, or nil. The
// graph must already hold the new edges; a pair with no stored edge is
// skipped. Like CycleThroughEdgesInGraph, a stall none of edges is on never
// blocks them, and a loop with no waits-for hop is left to the cycle gate.
func (g *WaitsForStallGraph) StallThroughEdges(edges [][2]string) *publicops.WaitsForStallError {
	if !g.HasWaitsFor() {
		return nil
	}
	memo := map[[2]string]bool{}
	descends := func(node, ancestor string) bool {
		key := [2]string{node, ancestor}
		if v, ok := memo[key]; ok {
			return v
		}
		v := g.isDescendant(node, ancestor)
		memo[key] = v
		return v
	}
	for _, edge := range edges {
		for _, hop := range g.edgeHops(edge[0], edge[1]) {
			if stall := g.stallFrom(hop, descends); stall != nil {
				return stall
			}
		}
	}
	return nil
}

// edgeHop is one way a loop can cross a stored edge: from source into start.
// A parent-child edge is crossed child to parent, and also parent to child as
// the fanout hop of an all-children gate on the parent; that hop is taken only
// from a fanout state (fanoutOnly).
type edgeHop struct {
	source     string
	start      stallState
	fanoutOnly bool
}

// edgeHops lists the hops the stored edges source -> target add.
func (g *WaitsForStallGraph) edgeHops(source, target string) []edgeHop {
	if source == "" || target == "" || source == target {
		return nil
	}
	var out []edgeHop
	for _, parent := range g.parents[source] {
		if parent == target {
			out = append(out,
				edgeHop{source: source, start: stallState{node: target, in: hopParent}},
				edgeHop{source: target, start: stallState{node: source, in: hopBlocks}, fanoutOnly: true})
		}
	}
	for _, blocker := range g.blockers[source] {
		if blocker == target {
			out = append(out, edgeHop{source: source, start: stallState{node: target, in: hopBlocks}})
		}
	}
	for _, w := range g.waitsFor[source] {
		if w.spawner == target {
			out = append(out, edgeHop{source: source, start: g.waitState(w)})
		}
	}
	return out
}

// stallFrom searches from the hop's start back to its source over hops that
// carry blockedness. Arriving at source closes the loop only if the new hop
// carries source's blockedness on in turn.
func (g *WaitsForStallGraph) stallFrom(hop edgeHop, descends func(string, string) bool) *publicops.WaitsForStallError {
	source, start := hop.source, hop.start
	prev := map[stallState]stallState{start: start}
	queue := []stallState{start}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		for _, next := range g.next(at, descends) {
			if _, seen := prev[next]; seen {
				continue
			}
			prev[next] = at
			if next.node == source && next.sawWait && (next.fanout || !hop.fanoutOnly) && g.closes(next, start, descends) {
				return stallError(source, next, prev)
			}
			queue = append(queue, next)
		}
	}
	return nil
}

// closes reports whether the new edge, the hop into start, is among the hops
// that carry the blockedness of source as reached in at.
func (g *WaitsForStallGraph) closes(at, start stallState, descends func(string, string) bool) bool {
	for _, next := range g.next(at, descends) {
		if next.node == start.node && next.in == start.in && next.viaWait == start.viaWait {
			return true
		}
	}
	return false
}

// stallError renders the loop that ends at end and names its first waits-for
// hop.
func stallError(source string, end stallState, prev map[stallState]stallState) *publicops.WaitsForStallError {
	var back []stallState
	for at := end; ; at = prev[at] {
		back = append(back, at)
		if prev[at] == at {
			break
		}
	}
	stall := &publicops.WaitsForStallError{Path: []string{source}}
	for i := len(back) - 1; i >= 0; i-- {
		if back[i].viaWait && stall.Waiter == "" {
			stall.Waiter, stall.Spawner = stall.Path[len(stall.Path)-1], back[i].node
		}
		stall.Path = append(stall.Path, back[i].node)
	}
	return stall
}

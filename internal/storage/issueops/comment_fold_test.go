package issueops

import (
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"testing"
	"time"
)

func foldEntry(id string, minute int, rel CommentRelation, target string) CommentEntry {
	return CommentEntry{
		ID:        id,
		IssueID:   "bd-1",
		Author:    "agent",
		Text:      "text of " + id,
		CreatedAt: time.Date(2026, 12, 9, 10, minute, 0, 0, time.UTC),
		Relation:  rel,
		Target:    target,
	}
}

func foldStates(folded []FoldedComment) map[string]CommentState {
	states := make(map[string]CommentState, len(folded))
	for _, c := range folded {
		states[c.ID] = c.State
	}
	return states
}

const (
	sup = RelationSupersedes
	ret = RelationRetracts
	cur = StateCurrent
)

func TestFoldCommentThreadStates(t *testing.T) {
	cases := []struct {
		name    string
		entries []CommentEntry
		want    map[string]CommentState
		current []string
	}{
		{
			name:    "plain thread",
			entries: []CommentEntry{foldEntry("c1", 1, RelationNone, ""), foldEntry("c2", 2, RelationNone, "")},
			want:    map[string]CommentState{"c1": cur, "c2": cur},
			current: []string{"c1", "c2"},
		},
		{
			name:    "correction supersedes its target",
			entries: []CommentEntry{foldEntry("c1", 1, RelationNone, ""), foldEntry("c2", 2, sup, "c1")},
			want:    map[string]CommentState{"c1": StateSuperseded, "c2": cur},
			current: []string{"c2"},
		},
		{
			name:    "retraction withdraws its target",
			entries: []CommentEntry{foldEntry("c1", 1, RelationNone, ""), foldEntry("r1", 2, ret, "c1")},
			want:    map[string]CommentState{"c1": StateRetracted, "r1": cur},
			current: []string{"r1"},
		},
		{
			name: "correction chain keeps only the head current",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, sup, "c1"),
				foldEntry("c3", 3, sup, "c2"),
			},
			want:    map[string]CommentState{"c1": StateSuperseded, "c2": StateSuperseded, "c3": cur},
			current: []string{"c3"},
		},
		{
			name: "retracting the visible head withdraws the whole lineage",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, sup, "c1"),
				foldEntry("r1", 3, ret, "c2"),
			},
			want:    map[string]CommentState{"c1": StateRetracted, "c2": StateRetracted, "r1": cur},
			current: []string{"r1"},
		},
		{
			name: "retracting the original withdraws its corrections too",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, sup, "c1"),
				foldEntry("r1", 2, ret, "c1"),
			},
			want:    map[string]CommentState{"c1": StateRetracted, "c2": StateRetracted, "r1": cur},
			current: []string{"r1"},
		},
		{
			name: "retracting a retraction restores the lineage",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, sup, "c1"),
				foldEntry("r1", 3, ret, "c2"),
				foldEntry("r2", 4, ret, "r1"),
			},
			want:    map[string]CommentState{"c1": StateSuperseded, "c2": cur, "r1": StateRetracted, "r2": cur},
			current: []string{"c2", "r2"},
		},
		{
			name: "concurrent corrections contest the original and show both rivals",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("a2", 2, sup, "c1"),
				foldEntry("b2", 2, sup, "c1"),
			},
			want:    map[string]CommentState{"c1": StateContested, "a2": cur, "b2": cur},
			current: []string{"a2", "b2"},
		},
		{
			name: "superseding a retraction is ignored",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("r1", 2, ret, "c1"),
				foldEntry("c3", 3, sup, "r1"),
			},
			want:    map[string]CommentState{"c1": StateRetracted, "r1": cur, "c3": cur},
			current: []string{"r1", "c3"},
		},
		{
			name:    "dangling target is an ordinary comment",
			entries: []CommentEntry{foldEntry("c2", 2, sup, "not-pulled-yet")},
			want:    map[string]CommentState{"c2": cur},
			current: []string{"c2"},
		},
		{
			name: "target on another issue is ignored",
			entries: func() []CommentEntry {
				other := foldEntry("x1", 1, RelationNone, "")
				other.IssueID = "bd-2"
				return []CommentEntry{other, foldEntry("c2", 2, sup, "x1")}
			}(),
			want:    map[string]CommentState{"x1": cur, "c2": cur},
			current: []string{"x1", "c2"},
		},
		{
			name: "every edge on a hand-edited cycle is ignored",
			entries: []CommentEntry{
				foldEntry("r1", 1, ret, "r2"),
				foldEntry("r2", 2, ret, "r1"),
			},
			want:    map[string]CommentState{"r1": cur, "r2": cur},
			current: []string{"r1", "r2"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			folded := FoldCommentThread(tc.entries)
			if got := foldStates(folded); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("states = %v, want %v", got, tc.want)
			}
			var current []string
			for _, c := range CurrentView(folded) {
				current = append(current, c.ID)
			}
			if !reflect.DeepEqual(current, tc.current) {
				t.Fatalf("current view = %v, want %v", current, tc.current)
			}
			if got := referenceStates(tc.entries); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("reference fold disagrees with the table: %v", got)
			}
		})
	}
}

func TestFoldCommentThreadDanglingAndActors(t *testing.T) {
	folded := FoldCommentThread([]CommentEntry{
		foldEntry("c1", 1, RelationNone, ""),
		foldEntry("c2", 2, sup, "c1"),
		foldEntry("r1", 3, ret, "c1"),
		foldEntry("c9", 4, sup, "missing"),
	})
	byID := map[string]FoldedComment{}
	for _, c := range folded {
		byID[c.ID] = c
	}
	if !byID["c9"].Dangling || byID["c2"].Dangling {
		t.Fatalf("dangling flags wrong: c9=%v c2=%v", byID["c9"].Dangling, byID["c2"].Dangling)
	}
	if !reflect.DeepEqual(byID["c1"].SupersededBy, []string{"c2"}) || !reflect.DeepEqual(byID["c1"].RetractedBy, []string{"r1"}) {
		t.Fatalf("c1 acted on by supersede %v retract %v", byID["c1"].SupersededBy, byID["c1"].RetractedBy)
	}
}

// referenceStates is an independent, unmemoized statement of the fold rules,
// written as directly as possible so the property test has something other
// than the implementation to agree with.
func referenceStates(entries []CommentEntry) map[string]CommentState {
	byID := map[string]CommentEntry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	edgeOK := func(e CommentEntry) bool {
		if e.Relation == RelationNone || e.Target == e.ID {
			return false
		}
		t, ok := byID[e.Target]
		if !ok || t.IssueID != e.IssueID || (e.Relation == sup && t.Relation == ret) {
			return false
		}
		// Walk targets; a walk that comes back to e is a cycle.
		at := e.Target
		for range len(entries) + 1 {
			if at == e.ID {
				return false
			}
			next, ok := byID[at]
			if !ok || next.Relation == RelationNone {
				return true
			}
			at = next.Target
		}
		return true
	}
	connected := func(a, b string) bool { // same correction lineage
		reach := map[string]bool{a: true}
		for changed := true; changed; {
			changed = false
			for _, e := range entries {
				if e.Relation != sup || !edgeOK(e) {
					continue
				}
				if reach[e.ID] != reach[e.Target] {
					reach[e.ID], reach[e.Target], changed = true, true, true
				}
			}
		}
		return reach[b]
	}
	var retracted func(id string) bool
	retracted = func(id string) bool {
		for _, r := range entries {
			if r.Relation == ret && edgeOK(r) && connected(id, r.Target) && !retracted(r.ID) {
				return true
			}
		}
		return false
	}
	states := map[string]CommentState{}
	for _, e := range entries {
		supers := 0
		for _, s := range entries {
			if s.Relation == sup && s.Target == e.ID && edgeOK(s) {
				supers++
			}
		}
		switch {
		case retracted(e.ID):
			states[e.ID] = StateRetracted
		case supers > 1:
			states[e.ID] = StateContested
		case supers == 1:
			states[e.ID] = StateSuperseded
		default:
			states[e.ID] = cur
		}
	}
	return states
}

// messyThread builds a thread with the hard cases a real union can hold:
// clock skew (a correction stamped before its target), the same second on
// many rows, rival corrections, retractions of retractions, dangling and
// cross-issue targets, and the occasional hand-edited cycle.
func messyThread(r *rand.Rand, n int) []CommentEntry {
	entries := make([]CommentEntry, 0, n)
	ids := make([]string, n)
	for i := range n {
		ids[i] = fmt.Sprintf("c%02d", i)
	}
	for i := range n {
		e := foldEntry(ids[i], r.Intn(4), RelationNone, "")
		if r.Intn(10) == 0 {
			e.IssueID = "bd-2"
		}
		if i > 0 && r.Intn(3) > 0 {
			e.Relation = sup
			if r.Intn(2) == 0 {
				e.Relation = ret
			}
			switch r.Intn(10) {
			case 0:
				e.Target = "never-pulled"
			case 1:
				e.Target = ids[r.Intn(n)] // may point forward: a cycle or a self-edge
			default:
				e.Target = ids[r.Intn(i)]
			}
		}
		entries = append(entries, e)
	}
	return entries
}

func shuffled(r *rand.Rand, entries []CommentEntry) []CommentEntry {
	out := append([]CommentEntry(nil), entries...)
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// TestFoldCommentThreadAgreesWithReference checks the memoized fold against
// the direct statement of the rules on threads full of hard cases.
func TestFoldCommentThreadAgreesWithReference(t *testing.T) {
	r := rand.New(rand.NewSource(5818))
	seen := map[CommentState]int{}
	dangling := 0
	for trial := range 400 {
		entries := messyThread(r, 2+r.Intn(10))
		folded := FoldCommentThread(entries)
		got, want := foldStates(folded), referenceStates(entries)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("trial %d: fold %v, reference %v\nentries: %+v", trial, got, want, entries)
		}
		for _, c := range folded {
			seen[c.State]++
			if c.Dangling {
				dangling++
			}
		}
	}
	// The generator must actually reach every state, or agreement is cheap.
	for _, st := range []CommentState{StateCurrent, StateSuperseded, StateRetracted, StateContested} {
		if seen[st] < 20 {
			t.Errorf("generator produced only %d %s comments", seen[st], st)
		}
	}
	if dangling < 20 {
		t.Errorf("generator produced only %d dangling edges", dangling)
	}
	t.Logf("states over 400 threads: %v, dangling edges: %d", seen, dangling)
}

// TestFoldCommentThreadConvergesUnderUnion pins the property the design rests
// on. Two clones each hold part of the thread; whichever pulls from the other,
// in whatever order its rows come back, ends with the fold of the full set.
// Each clone's own partial fold must also be the reference answer for the
// rows it holds, so a clone that has not pulled yet is still coherent.
func TestFoldCommentThreadConvergesUnderUnion(t *testing.T) {
	r := rand.New(rand.NewSource(8729))
	for trial := range 400 {
		all := messyThread(r, 2+r.Intn(12))
		want := FoldCommentThread(all)

		var cloneA, cloneB []CommentEntry
		for _, e := range all {
			switch r.Intn(3) {
			case 0:
				cloneA = append(cloneA, e)
			case 1:
				cloneB = append(cloneB, e)
			default:
				cloneA = append(cloneA, e)
				cloneB = append(cloneB, e)
			}
		}
		for _, clone := range [][]CommentEntry{cloneA, cloneB} {
			if got, ref := foldStates(FoldCommentThread(clone)), referenceStates(clone); !reflect.DeepEqual(got, ref) {
				t.Fatalf("trial %d: partial fold %v, reference %v", trial, got, ref)
			}
		}
		aPullsB := FoldCommentThread(shuffled(r, unionByID(cloneA, cloneB)))
		bPullsA := FoldCommentThread(shuffled(r, unionByID(cloneB, cloneA)))
		if !reflect.DeepEqual(aPullsB, want) || !reflect.DeepEqual(bPullsA, want) {
			t.Fatalf("trial %d: clones did not converge on the fold of the full set", trial)
		}
	}
}

func unionByID(a, b []CommentEntry) []CommentEntry {
	seen := map[string]bool{}
	var out []CommentEntry
	for _, e := range append(append([]CommentEntry(nil), a...), b...) {
		if !seen[e.ID] {
			seen[e.ID] = true
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

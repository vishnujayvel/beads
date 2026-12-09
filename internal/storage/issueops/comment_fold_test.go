package issueops

import (
	"fmt"
	"math/rand"
	"reflect"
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
			want:    map[string]CommentState{"c1": StateCurrent, "c2": StateCurrent},
			current: []string{"c1", "c2"},
		},
		{
			name:    "correction replaces its target",
			entries: []CommentEntry{foldEntry("c1", 1, RelationNone, ""), foldEntry("c2", 2, RelationCorrects, "c1")},
			want:    map[string]CommentState{"c1": StateCorrected, "c2": StateCurrent},
			current: []string{"c2"},
		},
		{
			name:    "retraction withdraws its target",
			entries: []CommentEntry{foldEntry("c1", 1, RelationNone, ""), foldEntry("r1", 2, RelationRetracts, "c1")},
			want:    map[string]CommentState{"c1": StateRetracted, "r1": StateCurrent},
			current: []string{"r1"},
		},
		{
			name: "correction chain keeps only the head current",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, RelationCorrects, "c1"),
				foldEntry("c3", 3, RelationCorrects, "c2"),
			},
			want:    map[string]CommentState{"c1": StateCorrected, "c2": StateCorrected, "c3": StateCurrent},
			current: []string{"c3"},
		},
		{
			name: "retracting a correction restores its target",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, RelationCorrects, "c1"),
				foldEntry("r1", 3, RelationRetracts, "c2"),
			},
			want:    map[string]CommentState{"c1": StateCurrent, "c2": StateRetracted, "r1": StateCurrent},
			current: []string{"c1", "r1"},
		},
		{
			name: "retracting a retraction brings the correction back",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, RelationCorrects, "c1"),
				foldEntry("r1", 3, RelationRetracts, "c2"),
				foldEntry("r2", 4, RelationRetracts, "r1"),
			},
			want:    map[string]CommentState{"c1": StateCorrected, "c2": StateCurrent, "r1": StateRetracted, "r2": StateCurrent},
			current: []string{"c2", "r2"},
		},
		{
			name: "concurrent corrections from two clones contest the target",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("a2", 2, RelationCorrects, "c1"),
				foldEntry("b2", 2, RelationCorrects, "c1"),
			},
			want:    map[string]CommentState{"c1": StateContested, "a2": StateCurrent, "b2": StateCurrent},
			current: []string{"c1", "a2", "b2"},
		},
		{
			name: "retraction wins over a correction of the same comment",
			entries: []CommentEntry{
				foldEntry("c1", 1, RelationNone, ""),
				foldEntry("c2", 2, RelationCorrects, "c1"),
				foldEntry("r1", 2, RelationRetracts, "c1"),
			},
			want:    map[string]CommentState{"c1": StateRetracted, "c2": StateCurrent, "r1": StateCurrent},
			current: []string{"c2", "r1"},
		},
		{
			name:    "dangling target is an ordinary comment",
			entries: []CommentEntry{foldEntry("c2", 2, RelationCorrects, "not-pulled-yet")},
			want:    map[string]CommentState{"c2": StateCurrent},
			current: []string{"c2"},
		},
		{
			name: "target on another issue is ignored",
			entries: func() []CommentEntry {
				other := foldEntry("x1", 1, RelationNone, "")
				other.IssueID = "bd-2"
				return []CommentEntry{other, foldEntry("c2", 2, RelationCorrects, "x1")}
			}(),
			want:    map[string]CommentState{"x1": StateCurrent, "c2": StateCurrent},
			current: []string{"x1", "c2"},
		},
		{
			name: "hand-edited cycle does not hang and leaves both current",
			entries: []CommentEntry{
				foldEntry("r1", 1, RelationRetracts, "r2"),
				foldEntry("r2", 2, RelationRetracts, "r1"),
			},
			want:    map[string]CommentState{"r1": StateCurrent, "r2": StateRetracted},
			current: []string{"r1"},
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
		})
	}
}

func TestFoldCommentThreadDanglingFlag(t *testing.T) {
	folded := FoldCommentThread([]CommentEntry{foldEntry("c2", 2, RelationCorrects, "missing")})
	if !folded[0].Dangling {
		t.Fatalf("a correction whose target is absent must be marked dangling")
	}
}

// randomThread builds a well-formed thread: every correction or retraction
// names a comment created before it, as the write path guarantees.
func randomThread(r *rand.Rand, n int) []CommentEntry {
	entries := make([]CommentEntry, 0, n)
	for i := range n {
		id := fmt.Sprintf("c%02d", i)
		// Several comments share a minute so ties are broken on ID.
		e := foldEntry(id, i/3, RelationNone, "")
		if i > 0 && r.Intn(2) == 0 {
			e.Target = entries[r.Intn(len(entries))].ID
			e.Relation = RelationCorrects
			if r.Intn(3) == 0 {
				e.Relation = RelationRetracts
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

// TestFoldCommentThreadConvergesUnderUnion pins the property the design rests
// on: two clones that hold the same SET of insert-only rows, however they got
// them and in whatever order they read them, fold to the same thread. That is
// what lets corrections ride the existing append-only union merge.
func TestFoldCommentThreadConvergesUnderUnion(t *testing.T) {
	r := rand.New(rand.NewSource(8729))
	for trial := range 500 {
		all := randomThread(r, 2+r.Intn(14))
		want := FoldCommentThread(all)

		// Split the rows between two clones (each also holds some shared
		// rows), then union them the way the merge does.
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
		union := unionByID(cloneA, cloneB)
		if got := FoldCommentThread(shuffled(r, union)); !reflect.DeepEqual(got, want) {
			t.Fatalf("trial %d: union fold differs from fold of all rows\n got: %+v\nwant: %+v", trial, got, want)
		}
		if got := FoldCommentThread(shuffled(r, all)); !reflect.DeepEqual(got, want) {
			t.Fatalf("trial %d: fold depends on input order", trial)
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
	return out
}

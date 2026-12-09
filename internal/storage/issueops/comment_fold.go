package issueops

import (
	"sort"
	"time"
)

// Comment supersession (prototype for GH#8729 and GH#5818 item 1).
//
// Comments stay insert-only, so the append-only union merge in
// versioncontrolops/mergesettle.go keeps working unchanged: a correction or a
// retraction is a NEW comment row that names the earlier comment it acts on.
// Nothing is ever updated in place, so two clones that each add rows converge
// by plain union, and FoldCommentThread is the single place that turns the
// union into a current view. It needs the whole thread: a target on an
// earlier page would otherwise read as dangling.
//
// The fold gives the same answer for the same SET of rows whatever order they
// arrive in, because two clones read their rows in whatever order a pull left
// them.

// CommentRelation says how a comment acts on the comment it names. It reuses
// the "supersedes" word the dependency link vocabulary already has.
type CommentRelation string

const (
	// RelationNone is an ordinary comment.
	RelationNone CommentRelation = ""
	// RelationSupersedes replaces the target's content with this comment's.
	RelationSupersedes CommentRelation = "supersedes"
	// RelationRetracts withdraws the target, and every version of it, without
	// replacing it.
	RelationRetracts CommentRelation = "retracts"
)

// CommentState is a comment's standing in the folded thread.
type CommentState string

const (
	// StateCurrent is a comment nothing live acts on.
	StateCurrent CommentState = "current"
	// StateSuperseded is a comment exactly one live correction replaces.
	StateSuperseded CommentState = "superseded"
	// StateRetracted is a comment in a lineage a live retraction withdraws.
	StateRetracted CommentState = "retracted"
	// StateContested is a comment two or more live corrections replace:
	// concurrent corrections from two clones. The fold picks no winner; the
	// rival corrections are current and the contested original is not.
	StateContested CommentState = "contested"
)

// CommentEntry is one stored comment row with its supersession fields.
type CommentEntry struct {
	ID        string
	IssueID   string
	Author    string
	Text      string
	CreatedAt time.Time
	Relation  CommentRelation
	Target    string
}

// FoldedComment is a CommentEntry with its folded standing. SupersededBy and
// RetractedBy list the live comments acting on it directly, in thread order.
// Dangling is true for a correction or retraction the fold ignores: its target
// is absent (not yet pulled), on another issue, a retraction it tries to
// supersede, itself, or on a hand-edited cycle.
type FoldedComment struct {
	CommentEntry
	State        CommentState
	SupersededBy []string
	RetractedBy  []string
	Dangling     bool
}

// FoldCommentThread folds one issue's comments into their current standing,
// in thread order (CreatedAt, then ID).
//
// Corrections form lineages: a comment and every correction that descends
// from it. A live retraction of any member withdraws the whole lineage, so
// retracting what a reader sees never brings back the text it replaced, and a
// correction never outlives the retraction of what it corrected. A retraction
// is live unless a live retraction targets it, so retracting a retraction
// restores its lineage.
func FoldCommentThread(entries []CommentEntry) []FoldedComment {
	ordered := append([]CommentEntry(nil), entries...)
	sort.Slice(ordered, func(i, j int) bool { return threadBefore(ordered[i], ordered[j]) })

	byID := make(map[string]CommentEntry, len(ordered))
	for _, e := range ordered {
		byID[e.ID] = e
	}
	valid := validEdges(ordered, byID)

	f := newFolder(ordered, valid)
	out := make([]FoldedComment, 0, len(ordered))
	for _, e := range ordered {
		out = append(out, f.fold(e, valid[e.ID]))
	}
	return out
}

// CurrentView returns the comments a default reader sees in full. Superseded,
// retracted and contested comments are left out; a caller renders each as a
// one-line tombstone next to what acts on it.
func CurrentView(folded []FoldedComment) []FoldedComment {
	var view []FoldedComment
	for _, c := range folded {
		if c.State == StateCurrent {
			view = append(view, c)
		}
	}
	return view
}

func threadBefore(a, b CommentEntry) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// validEdges decides, for every comment that names a target, whether the fold
// honors the edge. Each comment names at most one target, so following
// targets from any comment either ends or loops; a loop can only come from
// hand-edited data, and every edge on it is ignored.
func validEdges(ordered []CommentEntry, byID map[string]CommentEntry) map[string]bool {
	valid := make(map[string]bool, len(ordered))
	for _, e := range ordered {
		valid[e.ID] = basicEdgeOK(e, byID)
	}
	for _, e := range ordered {
		if valid[e.ID] && onCycle(e.ID, byID) {
			valid[e.ID] = false
		}
	}
	return valid
}

func basicEdgeOK(e CommentEntry, byID map[string]CommentEntry) bool {
	if e.Relation == RelationNone || e.Target == "" || e.Target == e.ID {
		return false
	}
	target, ok := byID[e.Target]
	if !ok || target.IssueID != e.IssueID {
		return false
	}
	// A retraction carries no content to supersede.
	return e.Relation != RelationSupersedes || target.Relation != RelationRetracts
}

// onCycle reports whether following raw target pointers from start leads
// back to start, whatever each edge's own validity.
func onCycle(start string, byID map[string]CommentEntry) bool {
	seen := map[string]bool{start: true}
	id := start
	for {
		e, ok := byID[id]
		if !ok || e.Relation == RelationNone {
			return false
		}
		id = e.Target
		if id == start {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
	}
}

type folder struct {
	byID        map[string]CommentEntry
	supersedes  map[string][]string // target -> correcting comments
	retractions map[string][]string // target -> retracting comments
	retracted   map[string]bool
}

func newFolder(ordered []CommentEntry, valid map[string]bool) *folder {
	f := &folder{
		byID:        map[string]CommentEntry{},
		supersedes:  map[string][]string{},
		retractions: map[string][]string{},
		retracted:   map[string]bool{},
	}
	for _, e := range ordered {
		f.byID[e.ID] = e
		if !valid[e.ID] {
			continue
		}
		if e.Relation == RelationSupersedes {
			f.supersedes[e.Target] = append(f.supersedes[e.Target], e.ID)
		} else {
			f.retractions[e.Target] = append(f.retractions[e.Target], e.ID)
		}
	}
	return f
}

// lineage returns every comment connected to id through valid supersede
// edges, in both directions.
func (f *folder) lineage(id string) []string {
	seen := map[string]bool{id: true}
	queue := []string{id}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		next := append([]string(nil), f.supersedes[cur]...)
		if e := f.byID[cur]; e.Relation == RelationSupersedes && f.isSupersedeEdge(cur) {
			next = append(next, e.Target)
		}
		for _, n := range next {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	return out
}

func (f *folder) isSupersedeEdge(id string) bool {
	e := f.byID[id]
	for _, s := range f.supersedes[e.Target] {
		if s == id {
			return true
		}
	}
	return false
}

// isRetracted reports whether a live retraction withdraws id's lineage.
// Retraction edges cannot form a cycle once validEdges has run, so the
// recursion ends.
func (f *folder) isRetracted(id string) bool {
	if v, ok := f.retracted[id]; ok {
		return v
	}
	result := false
	for _, member := range f.lineage(id) {
		for _, r := range f.retractions[member] {
			if !f.isRetracted(r) {
				result = true
			}
		}
	}
	f.retracted[id] = result
	return result
}

func (f *folder) fold(e CommentEntry, validEdge bool) FoldedComment {
	fc := FoldedComment{CommentEntry: e, State: StateCurrent}
	fc.Dangling = e.Relation != RelationNone && !validEdge
	for _, r := range f.retractions[e.ID] {
		if !f.isRetracted(r) {
			fc.RetractedBy = append(fc.RetractedBy, r)
		}
	}
	for _, s := range f.supersedes[e.ID] {
		fc.SupersededBy = append(fc.SupersededBy, s)
	}
	switch {
	case f.isRetracted(e.ID):
		fc.State = StateRetracted
	case len(fc.SupersededBy) > 1:
		fc.State = StateContested
	case len(fc.SupersededBy) == 1:
		fc.State = StateSuperseded
	}
	return fc
}

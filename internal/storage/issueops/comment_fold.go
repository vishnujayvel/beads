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
// union into a "current view".
//
// The fold must give the same answer for the same SET of rows whatever order
// they arrive in, because two clones read their rows in whatever order a pull
// left them. Every tie is broken on (CreatedAt, ID).

// CommentRelation says how a comment acts on the comment it names.
type CommentRelation string

const (
	// RelationNone is an ordinary comment.
	RelationNone CommentRelation = ""
	// RelationCorrects replaces the target's content with this comment's.
	RelationCorrects CommentRelation = "corrects"
	// RelationRetracts withdraws the target without replacing it.
	RelationRetracts CommentRelation = "retracts"
)

// CommentState is a comment's standing in the folded thread.
type CommentState string

const (
	// StateCurrent is a comment nothing live acts on.
	StateCurrent CommentState = "current"
	// StateCorrected is a comment exactly one live correction replaces.
	StateCorrected CommentState = "corrected"
	// StateRetracted is a comment a live retraction withdraws. A retraction
	// wins over any correction of the same comment.
	StateRetracted CommentState = "retracted"
	// StateContested is a comment two or more live corrections replace, none
	// of which replaces another: concurrent corrections from two clones. The
	// fold does not pick a winner; readers see every competing correction.
	StateContested CommentState = "contested"
)

// CommentEntry is one stored comment row with its supersession columns.
// Target is empty exactly when Relation is RelationNone.
type CommentEntry struct {
	ID        string
	IssueID   string
	Author    string
	Text      string
	CreatedAt time.Time
	Relation  CommentRelation
	Target    string
}

// FoldedComment is a CommentEntry with its folded standing. ActedOnBy lists
// the live comments that correct or retract it, in thread order. Dangling is
// true for a correction or retraction whose target is not in the thread (not
// yet pulled, or on another issue); the fold treats such a comment as an
// ordinary one rather than guessing.
type FoldedComment struct {
	CommentEntry
	State     CommentState
	ActedOnBy []string
	Dangling  bool
}

// FoldCommentThread folds one issue's comments into their current standing,
// in thread order (CreatedAt, then ID).
//
// An edge (a correction or retraction) is live unless its own comment is
// retracted, so retracting a correction restores the comment it corrected,
// and retracting that retraction brings the correction back. Comments are
// insert-only and a new comment can only name one that already exists, so
// edges cannot form a cycle; the fold still guards against one so hand-edited
// data cannot hang a read.
func FoldCommentThread(entries []CommentEntry) []FoldedComment {
	ordered := append([]CommentEntry(nil), entries...)
	sort.Slice(ordered, func(i, j int) bool { return threadBefore(ordered[i], ordered[j]) })

	byID := make(map[string]CommentEntry, len(ordered))
	for _, e := range ordered {
		byID[e.ID] = e
	}
	incoming := make(map[string][]CommentEntry)
	for _, e := range ordered {
		if hasValidTarget(e, byID) {
			incoming[e.Target] = append(incoming[e.Target], e)
		}
	}

	f := folder{incoming: incoming, retracted: map[string]bool{}, visiting: map[string]bool{}}
	out := make([]FoldedComment, 0, len(ordered))
	for _, e := range ordered {
		out = append(out, f.fold(e, byID))
	}
	return out
}

// CurrentView returns the folded comments a default reader sees: current
// comments, plus every side of a contest. Corrected and retracted comments
// are left out; a caller that renders them folds them behind one line.
func CurrentView(folded []FoldedComment) []FoldedComment {
	var view []FoldedComment
	for _, c := range folded {
		if c.State == StateCurrent || c.State == StateContested {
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

// hasValidTarget reports whether e acts on a comment present in the same
// issue's thread. A self-reference is not valid.
func hasValidTarget(e CommentEntry, byID map[string]CommentEntry) bool {
	if e.Relation == RelationNone || e.Target == "" || e.Target == e.ID {
		return false
	}
	target, ok := byID[e.Target]
	return ok && target.IssueID == e.IssueID
}

type folder struct {
	incoming  map[string][]CommentEntry
	retracted map[string]bool
	visiting  map[string]bool
}

// isRetracted reports whether a live retraction targets id. Memoized; a
// cycle (impossible in well-formed data) resolves to "not retracted".
func (f *folder) isRetracted(id string) bool {
	if v, ok := f.retracted[id]; ok {
		return v
	}
	if f.visiting[id] {
		return false
	}
	f.visiting[id] = true
	result := false
	for _, src := range f.incoming[id] {
		if src.Relation == RelationRetracts && !f.isRetracted(src.ID) {
			result = true
			break
		}
	}
	delete(f.visiting, id)
	f.retracted[id] = result
	return result
}

func (f *folder) fold(e CommentEntry, byID map[string]CommentEntry) FoldedComment {
	fc := FoldedComment{CommentEntry: e, State: StateCurrent}
	if e.Relation != RelationNone && !hasValidTarget(e, byID) {
		fc.Dangling = true
	}
	if f.isRetracted(e.ID) {
		fc.State = StateRetracted
	}
	var liveCorrections int
	for _, src := range f.incoming[e.ID] {
		if f.isRetracted(src.ID) {
			continue
		}
		fc.ActedOnBy = append(fc.ActedOnBy, src.ID)
		if src.Relation == RelationCorrects {
			liveCorrections++
		}
	}
	if fc.State == StateRetracted {
		return fc
	}
	switch {
	case liveCorrections == 1:
		fc.State = StateCorrected
	case liveCorrections > 1:
		fc.State = StateContested
	}
	return fc
}

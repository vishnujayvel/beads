package storagecontract

import (
	"context"
	"testing"

	"github.com/steveyegge/beads/internal/storage"
)

// ChangeCursorFixture supplies the store-specific hooks the change-cursor
// contract needs. Every hook must act on the SAME database as Store.
type ChangeCursorFixture struct {
	// Store is the store under test, untyped for the reason StateHasherFixture
	// gives.
	Store any
	// SeedIssue creates one durable issue through the store and commits it.
	SeedIssue func(ctx context.Context, id string) error
	// OtherSessionLabel adds a label to id from a session other than any the
	// store holds, and makes it visible to other sessions (an SQL commit, not
	// a Dolt commit). It stands for another bd process writing while a
	// watcher polls.
	OtherSessionLabel func(ctx context.Context, id, label string) error
	// ReadIssue reads one issue back through the store's normal read path.
	ReadIssue func(ctx context.Context, id string) error
	// Commit makes a Dolt commit of the working set.
	Commit func(ctx context.Context, msg string) error
}

// RunChangeCursorContract pins what `bd watch` relies on (GH#5267) on every
// backend: a poller holding the store sees a write another session made, with
// no Dolt commit in between, and the cursor holds still across reads and a
// commit. The cross-session case is the one a server with auto-commit off can
// get wrong, by serving a poller the snapshot of a transaction it never closed.
func RunChangeCursorContract(t *testing.T, ctx context.Context, fx ChangeCursorFixture) {
	t.Helper()
	reader, ok := fx.Store.(storage.ChangeCursorReader)
	if !ok {
		t.Fatalf("%T does not implement storage.ChangeCursorReader", fx.Store)
	}
	read := func(when string) string {
		t.Helper()
		c, err := reader.GetChangeCursor(ctx, storage.PlaneDurable)
		if err != nil {
			t.Fatalf("GetChangeCursor %s: %v", when, err)
		}
		return c
	}

	const id = "cc-contract-1"
	if err := fx.SeedIssue(ctx, id); err != nil {
		t.Fatalf("SeedIssue: %v", err)
	}
	base := read("after the seed")
	// Poll a few times first, as a watcher would, so a pooled connection that
	// pins a snapshot has had the chance to pin it.
	for range 3 {
		if got := read("while idle"); got != base {
			t.Fatalf("cursor moved with no write: %s -> %s", base, got)
		}
	}
	if err := fx.ReadIssue(ctx, id); err != nil {
		t.Fatalf("ReadIssue: %v", err)
	}
	if got := read("after a read"); got != base {
		t.Fatalf("a read moved the cursor")
	}

	if err := fx.OtherSessionLabel(ctx, id, "from-elsewhere"); err != nil {
		t.Fatalf("OtherSessionLabel: %v", err)
	}
	for range 3 {
		if got := read("after another session's write"); got == base {
			t.Fatalf("the cursor did not see a write another session made: a watcher would never wake")
		}
	}
	moved := read("before the commit")
	if err := fx.Commit(ctx, "commit the other session's label"); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if got := read("after the commit"); got != moved {
		t.Fatalf("a commit that kept the data moved the cursor %s -> %s", moved, got)
	}
}

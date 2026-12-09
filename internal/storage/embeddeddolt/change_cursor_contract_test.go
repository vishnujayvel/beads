//go:build cgo

package embeddeddolt_test

import (
	"context"
	"testing"

	"github.com/steveyegge/beads/internal/storage/storagecontract"
	"github.com/steveyegge/beads/internal/types"
)

// TestChangeCursorContract runs the change-cursor contract against the
// embedded store. The engine holds the database exclusively, so the "other
// session" is a separate connection through the test env's exec helper.
func TestChangeCursorContract(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	te := newTestEnv(t, "cc")
	ctx := t.Context()

	storagecontract.RunChangeCursorContract(t, ctx, storagecontract.ChangeCursorFixture{
		Store: te.store,
		SeedIssue: func(ctx context.Context, id string) error {
			if err := te.store.CreateIssue(ctx, &types.Issue{
				ID:        id,
				Title:     "contract seed",
				Status:    types.StatusOpen,
				Priority:  2,
				IssueType: types.TypeTask,
			}, "tester"); err != nil {
				return err
			}
			return te.store.Commit(ctx, "seed")
		},
		OtherSessionLabel: func(ctx context.Context, id, label string) error {
			te.exec(t, ctx, "INSERT INTO labels (issue_id, label) VALUES (?, ?)", id, label)
			return nil
		},
		ReadIssue: func(ctx context.Context, id string) error {
			_, err := te.store.GetIssue(ctx, id)
			return err
		},
		Commit: te.store.Commit,
	})
}

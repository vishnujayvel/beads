package dolt

import (
	"context"
	"testing"

	"github.com/steveyegge/beads/internal/storage/storagecontract"
	"github.com/steveyegge/beads/internal/types"
)

// TestChangeCursorContract runs the change-cursor contract against the
// server-backed store, where auto-commit is off and a pooled connection could
// otherwise keep serving a poller the snapshot of an unclosed transaction.
func TestChangeCursorContract(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx, cancel := testContext(t)
	defer cancel()

	storagecontract.RunChangeCursorContract(t, ctx, storagecontract.ChangeCursorFixture{
		Store: store,
		SeedIssue: func(ctx context.Context, id string) error {
			if err := store.CreateIssue(ctx, &types.Issue{
				ID:        id,
				Title:     "contract seed",
				Status:    types.StatusOpen,
				Priority:  2,
				IssueType: types.TypeTask,
			}, "tester"); err != nil {
				return err
			}
			return store.Commit(ctx, "seed")
		},
		// A connection of its own, outside every store transaction, with an
		// explicit SQL COMMIT: another bd process writing while the poller runs.
		OtherSessionLabel: func(ctx context.Context, id, label string) error {
			conn, err := store.db.Conn(ctx)
			if err != nil {
				return err
			}
			defer conn.Close()
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO labels (issue_id, label) VALUES (?, ?)", id, label); err != nil {
				_ = tx.Rollback()
				return err
			}
			return tx.Commit()
		},
		ReadIssue: func(ctx context.Context, id string) error {
			_, err := store.GetIssue(ctx, id)
			return err
		},
		Commit: store.Commit,
	})
}

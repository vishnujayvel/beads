package issueops

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"

	"github.com/steveyegge/beads/internal/types"
)

func blockedBatchMockTx(t *testing.T) (DBTX, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectBegin()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	return tx, mock
}

func batchIDs(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("bb-%d", i)
	}
	return ids
}

func batchArgs(ids []string) []driver.Value {
	args := make([]driver.Value, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}

// The blocked listing reads blocking edges for every blocked id. One query per
// table per batch of queryBatchSize ids keeps that cost flat as the blocked set
// grows, and every id still reaches the query exactly once.
func TestLoadBlockingDepsForIssueIDsInTxQueriesOncePerBatch(t *testing.T) {
	tx, mock := blockedBatchMockTx(t)
	ids := batchIDs(queryBatchSize + 1)
	batches := [][]string{ids[:queryBatchSize], ids[queryBatchSize:]}

	for _, table := range []string{"dependencies", "wisp_dependencies"} {
		for i, batch := range batches {
			rows := sqlmock.NewRows([]string{"issue_id", "depends_on_id", "type", "metadata"})
			if table == "dependencies" && i == 1 {
				rows.AddRow(batch[0], "bb-blocker", "blocks", nil)
			}
			mock.ExpectQuery(`FROM ` + table + `\s+WHERE issue_id IN \(\?(,\?){` + fmt.Sprint(len(batch)-1) + `}\)`).
				WithArgs(batchArgs(batch)...).
				WillReturnRows(rows)
		}
	}

	deps, err := loadBlockingDepsForIssueIDsInTx(t.Context(), tx, []string{"dependencies", "wisp_dependencies"}, ids)
	if err != nil {
		t.Fatalf("loadBlockingDepsForIssueIDsInTx: %v", err)
	}
	if len(deps) != 1 || deps[0].issueID != ids[queryBatchSize] || deps[0].dependsOnID != "bb-blocker" {
		t.Fatalf("deps = %+v, want one edge %s -> bb-blocker", deps, ids[queryBatchSize])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestLoadParentIDsForChildrenInTxQueriesOncePerBatch(t *testing.T) {
	tx, mock := blockedBatchMockTx(t)
	ids := batchIDs(queryBatchSize + 1)
	batches := [][]string{ids[:queryBatchSize], ids[queryBatchSize:]}

	for _, table := range []string{"dependencies", "wisp_dependencies"} {
		for _, batch := range batches {
			rows := sqlmock.NewRows([]string{"issue_id", "depends_on_id"})
			if table == "wisp_dependencies" {
				rows.AddRow(batch[0], "bb-parent")
			}
			mock.ExpectQuery(`FROM ` + table + `\s+WHERE issue_id IN \(\?(,\?){` + fmt.Sprint(len(batch)-1) + `}\)\s+AND type = 'parent-child'`).
				WithArgs(batchArgs(batch)...).
				WillReturnRows(rows)
		}
	}

	parents, err := loadParentIDsForChildrenInTx(t.Context(), tx, []string{"dependencies", "wisp_dependencies"}, ids)
	if err != nil {
		t.Fatalf("loadParentIDsForChildrenInTx: %v", err)
	}
	want := map[string]string{ids[0]: "bb-parent", ids[queryBatchSize]: "bb-parent"}
	if len(parents) != len(want) || parents[ids[0]] != "bb-parent" || parents[ids[queryBatchSize]] != "bb-parent" {
		t.Fatalf("parents = %v, want %v", parents, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A missing wisp_dependencies table (a store created before wisps) is the one
// lookup failure the listing tolerates; it must not cost one failed query per
// remaining batch.
func TestLoadParentIDsForChildrenInTxSkipsAMissingWispTableOnce(t *testing.T) {
	tx, mock := blockedBatchMockTx(t)
	ids := batchIDs(queryBatchSize + 1)

	mock.ExpectQuery(`FROM dependencies\s+WHERE issue_id IN`).WillReturnRows(sqlmock.NewRows([]string{"issue_id", "depends_on_id"}))
	mock.ExpectQuery(`FROM dependencies\s+WHERE issue_id IN`).WillReturnRows(sqlmock.NewRows([]string{"issue_id", "depends_on_id"}))
	mock.ExpectQuery(`FROM wisp_dependencies\s+WHERE issue_id IN`).
		WillReturnError(errors.New("Error 1146 (42S02): table not found: wisp_dependencies"))

	if _, err := loadParentIDsForChildrenInTx(t.Context(), tx, []string{"dependencies", "wisp_dependencies"}, ids); err != nil {
		t.Fatalf("loadParentIDsForChildrenInTx with no wisp table: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// An issue held only by its parent is listed with that parent as its blocker.
// When the parent lookup fails, bd blocked must report the failure rather than
// print a list with that issue missing.
func TestGetBlockedIssuesInTxReturnsTheParentLookupError(t *testing.T) {
	tx, mock := blockedBatchMockTx(t)

	mock.ExpectQuery(`SELECT id FROM issues\s+WHERE is_blocked = 1`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("bb-child"))
	mock.ExpectQuery(`SELECT id FROM wisps\s+WHERE is_blocked = 1`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	for _, table := range []string{"dependencies", "wisp_dependencies"} {
		mock.ExpectQuery(`FROM ` + table + `\s+WHERE issue_id IN \(\?\)\s+AND \(type = 'blocks'`).
			WithArgs("bb-child").
			WillReturnRows(sqlmock.NewRows([]string{"issue_id", "depends_on_id", "type", "metadata"}))
	}
	lookupErr := errors.New("connection reset by peer")
	mock.ExpectQuery(`FROM dependencies\s+WHERE issue_id IN \(\?\)\s+AND type = 'parent-child'`).
		WithArgs("bb-child").
		WillReturnError(lookupErr)

	got, err := GetBlockedIssuesInTx(t.Context(), tx, types.WorkFilter{})
	if !errors.Is(err, lookupErr) {
		t.Fatalf("GetBlockedIssuesInTx = (%v, %v), want the parent lookup error", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

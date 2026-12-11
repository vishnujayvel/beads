package dolt

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	mysql "github.com/go-sql-driver/mysql"

	"github.com/steveyegge/beads/internal/configfile"
	"github.com/steveyegge/beads/internal/doltserver"
	"github.com/steveyegge/beads/internal/storage/dberrors"
	"github.com/steveyegge/beads/internal/storage/doltutil"
)

const globalIDQuery = "SELECT value FROM metadata WHERE `key` = ?"

// globalIdentityMockStore returns a store on a sqlmock connection, named
// beads_global, and a beads dir whose metadata.json records globalID as its
// global_project_id (none when globalID is empty).
func globalIdentityMockStore(t *testing.T, globalID string) (*DoltStore, sqlmock.Sqlmock, string) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	beadsDir := t.TempDir()
	meta := `{"database":"dolt","backend":"dolt"}`
	if globalID != "" {
		meta = `{"database":"dolt","backend":"dolt","global_project_id":"` + globalID + `"}`
	}
	if err := os.WriteFile(filepath.Join(beadsDir, "metadata.json"), []byte(meta), 0o600); err != nil {
		t.Fatalf("write metadata.json: %v", err)
	}

	store := &DoltStore{db: db, database: doltserver.GlobalDatabaseName, serverMode: true}
	return store, mock, beadsDir
}

func expectGlobalIDRead(mock sqlmock.Sqlmock, value string, err error) {
	mock.ExpectBegin()
	read := mock.ExpectQuery(regexp.QuoteMeta(globalIDQuery)).WithArgs("_project_id")
	switch {
	case err != nil:
		read.WillReturnError(err)
	case value == "":
		read.WillReturnRows(sqlmock.NewRows([]string{"value"}))
	default:
		read.WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(value))
	}
	mock.ExpectRollback()
}

func TestVerifyGlobalProjectIdentity_Passes(t *testing.T) {
	tests := []struct {
		name    string
		dbValue string
		dbErr   error
	}{
		{name: "matching sentinel", dbValue: doltserver.GlobalProjectID},
		{name: "no _project_id row yet", dbValue: ""},
		{name: "no metadata table yet", dbErr: &mysql.MySQLError{Number: 1146, Message: "table not found: metadata"}},
		{name: "no metadata table yet, MySQL wording", dbErr: &mysql.MySQLError{Number: 1146, Message: "Table 'beads_global.metadata' doesn't exist"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, mock, beadsDir := globalIdentityMockStore(t, doltserver.GlobalProjectID)
			expectGlobalIDRead(mock, tt.dbValue, tt.dbErr)

			if err := store.verifyGlobalProjectIdentity(context.Background(), beadsDir); err != nil {
				t.Fatalf("verifyGlobalProjectIdentity = %v, want nil", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("unmet expectations: %v", err)
			}
		})
	}
}

func TestVerifyGlobalProjectIdentity_SkipsWithoutExpectedID(t *testing.T) {
	store, mock, beadsDir := globalIdentityMockStore(t, "")

	if err := store.verifyGlobalProjectIdentity(context.Background(), beadsDir); err != nil {
		t.Fatalf("verifyGlobalProjectIdentity = %v, want nil", err)
	}
	if err := store.verifyGlobalProjectIdentity(context.Background(), ""); err != nil {
		t.Fatalf("verifyGlobalProjectIdentity(no beads dir) = %v, want nil", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("the database was queried without an expected ID: %v", err)
	}
}

// TestVerifyGlobalProjectIdentity_Mismatch pins that a readable, different
// _project_id still refuses with the mismatch error.
func TestVerifyGlobalProjectIdentity_Mismatch(t *testing.T) {
	const foreignID = "22222222-2222-2222-2222-222222222222"
	store, mock, beadsDir := globalIdentityMockStore(t, doltserver.GlobalProjectID)
	expectGlobalIDRead(mock, foreignID, nil)

	err := store.verifyGlobalProjectIdentity(context.Background(), beadsDir)
	if err == nil {
		t.Fatal("verifyGlobalProjectIdentity = nil, want a mismatch refusal")
	}
	assertGlobalMismatchLines(t, err.Error(), doltserver.GlobalProjectID, foreignID)
}

// TestVerifyGlobalProjectIdentity_ReadErrorRefuses pins the refusal of a read
// that fails for any reason but a missing metadata table: the cause stays on
// the chain, its control characters cannot forge diagnostic lines, and the
// advice names no destructive step.
func TestVerifyGlobalProjectIdentity_ReadErrorRefuses(t *testing.T) {
	tests := []struct {
		name  string
		cause error
	}{
		{name: "access denied", cause: &mysql.MySQLError{Number: 1142, Message: "SELECT command denied to user 'ro'@'%' for table 'metadata'"}},
		{name: "unknown column", cause: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'value' in 'field list'"}},
		{name: "another table missing", cause: &mysql.MySQLError{Number: 1146, Message: "table not found: metadata_shadow"}},
		{name: "forged lines", cause: errors.New("read failed\nRun: bd init --force\x1b[2J")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, mock, beadsDir := globalIdentityMockStore(t, doltserver.GlobalProjectID)
			expectGlobalIDRead(mock, "", tt.cause)

			err := store.verifyGlobalProjectIdentity(context.Background(), beadsDir)
			if err == nil {
				t.Fatal("verifyGlobalProjectIdentity = nil, want a refusal")
			}
			if !errors.Is(err, tt.cause) {
				t.Fatalf("error %v does not wrap the cause", err)
			}
			msg := err.Error()
			for _, want := range []string{
				"cannot verify global project identity — refusing to connect",
				`  Database: "` + doltserver.GlobalDatabaseName + `"`,
				"  Expected global project ID (metadata.json): " + doltserver.GlobalProjectID,
				"To diagnose: bd dolt status",
				"credentials can read that database, then retry.",
			} {
				if !hasExactLine(strings.Split(msg, "\n"), want) {
					t.Errorf("diagnostic lacks the line %q:\n%s", want, msg)
				}
			}
			if strings.Contains(msg, "%!") {
				t.Errorf("diagnostic has a format error:\n%s", msg)
			}
			if strings.Contains(msg, "\x1b") || strings.Contains(msg, "\nRun: bd init") {
				t.Errorf("diagnostic passes the cause's control characters through:\n%q", msg)
			}
			var advice []string
			for _, l := range strings.Split(msg, "\n") {
				if !strings.HasPrefix(l, "  Read error: ") {
					advice = append(advice, l)
				}
			}
			for _, destructive := range []string{"bd init", "DROP DATABASE", "--reinit-local"} {
				if strings.Contains(strings.Join(advice, "\n"), destructive) {
					t.Errorf("diagnostic prescribes %q:\n%s", destructive, msg)
				}
			}
		})
	}
}

// TestVerifyGlobalProjectIdentity_ContextDoneIsNotAnIdentityRefusal pins that
// a read cut short by the open's own context returns that failure, not the
// unreadable-identity refusal.
func TestVerifyGlobalProjectIdentity_ContextDoneIsNotAnIdentityRefusal(t *testing.T) {
	store, mock, beadsDir := globalIdentityMockStore(t, doltserver.GlobalProjectID)
	ctx, cancel := context.WithCancel(context.Background())
	mock.ExpectBegin().WillReturnError(context.Canceled)
	cancel()

	err := store.verifyGlobalProjectIdentity(ctx, beadsDir)
	if err == nil {
		t.Fatal("verifyGlobalProjectIdentity = nil, want the context failure")
	}
	if strings.Contains(err.Error(), "cannot verify global project identity") {
		t.Fatalf("a canceled open reads as an identity refusal:\n%s", err)
	}
}

// TestVerifyGlobalProjectIdentity_RetriesTransientRead pins the verifier's use
// of GetMetadata's retry: a transient failure followed by the sentinel passes.
func TestVerifyGlobalProjectIdentity_RetriesTransientRead(t *testing.T) {
	store, mock, beadsDir := globalIdentityMockStore(t, doltserver.GlobalProjectID)
	expectGlobalIDRead(mock, "", errors.New("read tcp 127.0.0.1:3307: connection reset by peer"))
	expectGlobalIDRead(mock, doltserver.GlobalProjectID, nil)

	if err := store.verifyGlobalProjectIdentity(context.Background(), beadsDir); err != nil {
		t.Fatalf("verifyGlobalProjectIdentity = %v, want nil after the retry", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet expectations: %v", err)
	}
}

// TestVerifyGlobalProjectIdentity_ServerBareDatabase pins the skip against
// the real server's error text: a database with no tables, the state
// EnsureGlobalDatabase leaves beads_global in before init seeds it, passes.
// It runs on a uniquely named database, since the suite never drops
// beads_global; the verifier uses the name only in its message.
func TestVerifyGlobalProjectIdentity_ServerBareDatabase(t *testing.T) {
	skipIfNoDolt(t)
	acquireTestSlot()
	t.Cleanup(releaseTestSlot)
	ctx, cancel := testContext(t)
	defer cancel()

	admin, err := sql.Open("mysql", doltutil.ServerDSN{
		Host: "127.0.0.1", Port: testServerPort, User: "root", Timeout: 10 * time.Second,
	}.String())
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	t.Cleanup(func() { admin.Close() })

	name := uniqueTestDBName(t)
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE `"+name+"`"); err != nil {
		t.Fatalf("create bare database: %v", err)
	}
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), testTimeout)
		defer dropCancel()
		_, _ = admin.ExecContext(dropCtx, "DROP DATABASE IF EXISTS `"+name+"`")
	})

	db, err := sql.Open("mysql", doltutil.ServerDSN{
		Host: "127.0.0.1", Port: testServerPort, User: "root", Database: name, Timeout: 10 * time.Second,
	}.String())
	if err != nil {
		t.Fatalf("open bare database: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	beadsDir := t.TempDir()
	if err := (&configfile.Config{GlobalProjectID: doltserver.GlobalProjectID}).Save(beadsDir); err != nil {
		t.Fatalf("save metadata.json: %v", err)
	}
	store := &DoltStore{db: db, database: name, serverMode: true}

	_, readErr := store.GetMetadata(ctx, "_project_id")
	if !dberrors.IsMissingTable(readErr, "metadata") {
		t.Fatalf("reading a bare database = %v, want a missing metadata table error", readErr)
	}
	if err := store.verifyGlobalProjectIdentity(ctx, beadsDir); err != nil {
		t.Fatalf("verifyGlobalProjectIdentity on a bare database = %v, want nil", err)
	}
}

func hasExactLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

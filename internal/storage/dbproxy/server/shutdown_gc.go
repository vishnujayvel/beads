package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StatsGCFingerprintFileName holds, in rootDir, the version state of every
// database as the last successful shutdown DOLT_STATS_GC found it. A shutdown
// that finds the same state skips DOLT_STATS_GC, which waits for a stats
// worker cycle while proxy-child.lock is held.
const StatsGCFingerprintFileName = "proxy-child.stats-gc-fingerprint"

// systemDatabases hold no user data and no statistics.
var systemDatabases = map[string]bool{
	"information_schema": true,
	"mysql":              true,
	"performance_schema": true,
	"sys":                true,
}

// statsGCRecordMatches reports whether state equals the recorded one. A
// missing or unreadable record never matches.
func (s *DoltServer) statsGCRecordMatches(state string) bool {
	recorded, err := os.ReadFile(s.statsGCFingerprintPath())
	return err == nil && string(recorded) == state
}

// recordStatsGC stores state, or removes the record when state is empty or
// cannot be written, so the next shutdown runs DOLT_STATS_GC.
func (s *DoltServer) recordStatsGC(state string) {
	if state != "" && writeFileAtomic(s.statsGCFingerprintPath(), []byte(state)) == nil {
		return
	}
	_ = os.Remove(s.statsGCFingerprintPath())
}

func (s *DoltServer) statsGCFingerprintPath() string {
	return filepath.Join(s.rootDir, StatsGCFingerprintFileName)
}

// versionState hashes, for every user database on the server, the heads of
// its branches, remote branches and tags, and the working and staged roots
// of each branch. conn is left on s.database, on failure too, so the
// shutdown GC that follows runs against the server's own database.
func (s *DoltServer) versionState(ctx context.Context, conn *sql.Conn) (state string, err error) {
	defer func() {
		if _, useErr := conn.ExecContext(ctx, "USE "+quoteIdent(s.database)); useErr != nil && err == nil {
			state, err = "", useErr
		}
	}()
	dbs, err := queryStrings(ctx, conn, "SHOW DATABASES")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, db := range dbs {
		if systemDatabases[strings.ToLower(db)] {
			continue
		}
		if err := hashDatabaseState(ctx, conn, db, h); err != nil {
			return "", fmt.Errorf("database %s: %w", db, err)
		}
	}
	return "v1 " + hex.EncodeToString(h.Sum(nil)) + "\n", nil
}

func hashDatabaseState(ctx context.Context, conn *sql.Conn, db string, w io.Writer) error {
	_, _ = fmt.Fprintf(w, "db\x00%s\n", db)
	for _, q := range []string{
		"SELECT name, hash FROM %s.dolt_branches ORDER BY name",
		"SELECT name, hash FROM %s.dolt_remote_branches ORDER BY name",
		"SELECT tag_name, tag_hash FROM %s.dolt_tags ORDER BY tag_name",
	} {
		if err := hashRowsInto(ctx, conn, fmt.Sprintf(q, quoteIdent(db)), w); err != nil {
			return err
		}
	}
	branches, err := queryStrings(ctx, conn, "SELECT name FROM "+quoteIdent(db)+".dolt_branches ORDER BY name")
	if err != nil {
		return err
	}
	for _, b := range branches {
		if _, err := conn.ExecContext(ctx, "USE "+quoteIdent(db+"/"+b)); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(w, "branch\x00%s\n", b)
		if err := hashRowsInto(ctx, conn, "SELECT DOLT_HASHOF_DB('WORKING'), DOLT_HASHOF_DB('STAGED')", w); err != nil {
			return err
		}
	}
	return nil
}

func queryStrings(ctx context.Context, conn *sql.Conn, query string) ([]string, error) {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func hashRowsInto(ctx context.Context, conn *sql.Conn, query string, w io.Writer) error {
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		return err
	}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	_, _ = fmt.Fprintf(w, "%s\n", query)
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		for _, v := range vals {
			_, _ = fmt.Fprintf(w, "%t\x00%s\x00", v.Valid, v.String)
		}
		_, _ = io.WriteString(w, "\n")
	}
	return rows.Err()
}

func quoteIdent(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

// logShutdownGC writes a beads line into server.log; extra is empty or
// starts with ", field=value".
func (s *DoltServer) logShutdownGC(extra, msg string) {
	if s.logFile == nil {
		return
	}
	_, _ = fmt.Fprintf(s.logFile, "%s beads: database=%s%s | %s\n", time.Now().UTC().Format(time.RFC3339), s.database, extra, msg)
}

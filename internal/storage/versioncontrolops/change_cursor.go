package versioncontrolops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/sqlbuild"
)

// Change cursor (prototype for GH#5267, `bd watch`).
//
// DOLT_HASHOF_DB() (StateHash) is the wrong wake signal for a watcher: it
// hashes the whole working root, dolt-ignored tables included, so a lease
// heartbeat, an audit event or a wisp write moves it although no tracked issue
// changed. A change cursor hashes only the tables of the planes a watcher
// names, one DOLT_HASHOF_TABLE() each, read in the caller's transaction so
// every hash describes one root. Like StateHash it moves on an uncommitted
// write and on a merge (a pull), and holds still across reads and across a
// commit that leaves the data as it was. Content-addressed hashes cannot see
// a change undone between two reads (A to B to A), and a migration that
// alters a watched table moves the cursor; both are acceptable for a wake
// signal whose payload is advisory.

func planeTables(p storage.ChangePlane) ([]string, error) {
	var ft sqlbuild.FilterTables
	switch p {
	case storage.PlaneDurable:
		ft = sqlbuild.IssuesFilterTables
	case storage.PlaneWisp:
		ft = sqlbuild.WispsFilterTables
	default:
		return nil, fmt.Errorf("change cursor: unknown plane %q", p)
	}
	return []string{ft.Main, ft.Labels, ft.Dependencies, ft.Comments}, nil
}

// ErrMalformedCursor reports a --since value that is not a change cursor, or
// one taken from another database or branch. It is a usage error: waking on
// it would read a typo as a change.
var ErrMalformedCursor = errors.New("watch: not a change cursor for this workspace")

const cursorVersion = "c2."

// ChangeCursor reads the change cursor over planes. db should be one
// transaction (a *sql.Tx), so the table list, the hashes and the database and
// branch all come from the same root; on a server with auto-commit off a bare
// pooled read can sit on a stale snapshot. A table a plane names that does not
// exist hashes as "-".
func ChangeCursor(ctx context.Context, db DBConn, planes ...storage.ChangePlane) (string, error) {
	if len(planes) == 0 {
		return "", errors.New("change cursor: no planes to watch")
	}
	var names []string
	for _, p := range planes {
		tables, err := planeTables(p)
		if err != nil {
			return "", err
		}
		names = append(names, tables...)
	}
	sort.Strings(names)
	names = dedupSorted(names)

	var database, branch string
	if err := db.QueryRowContext(ctx, "SELECT DATABASE(), active_branch()").Scan(&database, &branch); err != nil {
		return "", fmt.Errorf("change cursor: read database and branch: %w", err)
	}
	hashes, err := tableHashes(ctx, db, names)
	if err != nil {
		return "", err
	}
	return encodeCursor(database, branch, names, hashes), nil
}

// tableHashes lists the tables and hashes them in one statement, so a table
// dropped between a separate existence probe and the hash cannot fail the read.
func tableHashes(ctx context.Context, db DBConn, names []string) (map[string]string, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	//nolint:gosec // G202: placeholders is a run of "?"
	rows, err := db.QueryContext(ctx,
		"SELECT TABLE_NAME, DOLT_HASHOF_TABLE(TABLE_NAME) FROM INFORMATION_SCHEMA.TABLES "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ("+placeholders+")", args...)
	if err != nil {
		return nil, fmt.Errorf("change cursor: hash tables: %w", err)
	}
	defer rows.Close()
	hashes := make(map[string]string, len(names))
	for _, n := range names {
		hashes[n] = "-"
	}
	for rows.Next() {
		var name, hash string
		if err := rows.Scan(&name, &hash); err != nil {
			return nil, fmt.Errorf("change cursor: hash tables: %w", err)
		}
		hashes[strings.ToLower(name)] = hash
	}
	return hashes, rows.Err()
}

func dedupSorted(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

type decodedCursor struct {
	database, branch string
	hashes           map[string]string
}

func encodeCursor(database, branch string, names []string, hashes map[string]string) string {
	parts := make([]string, 0, len(names)+2)
	parts = append(parts, "@db="+database, "@branch="+branch)
	for _, name := range names {
		parts = append(parts, name+"="+hashes[name])
	}
	return cursorVersion + base64.RawURLEncoding.EncodeToString([]byte(strings.Join(parts, ",")))
}

func decodeCursor(cursor string) (decodedCursor, bool) {
	body, ok := strings.CutPrefix(cursor, cursorVersion)
	if !ok {
		return decodedCursor{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return decodedCursor{}, false
	}
	d := decodedCursor{hashes: map[string]string{}}
	for _, part := range strings.Split(string(raw), ",") {
		name, hash, ok := strings.Cut(part, "=")
		if !ok || name == "" {
			return decodedCursor{}, false
		}
		switch name {
		case "@db":
			d.database = hash
		case "@branch":
			d.branch = hash
		default:
			d.hashes[name] = hash
		}
	}
	return d, len(d.hashes) > 0
}

// ChangedTables names the tables whose hash differs between two cursors, in
// sorted order. since must be a cursor of the same database and branch,
// else ErrMalformedCursor. A cursor over a different table set (the watcher
// changed its planes) counts as every table changed.
func ChangedTables(since, now string) ([]string, error) {
	after, ok := decodeCursor(now)
	if !ok {
		return nil, fmt.Errorf("change cursor: current cursor does not decode: %q", now)
	}
	before, ok := decodeCursor(since)
	if !ok || before.database != after.database || before.branch != after.branch {
		return nil, ErrMalformedCursor
	}
	names := make([]string, 0, len(after.hashes))
	for name := range after.hashes {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(before.hashes) != len(after.hashes) {
		return names, nil
	}
	var changed []string
	for _, name := range names {
		if prev, ok := before.hashes[name]; !ok || prev != after.hashes[name] {
			changed = append(changed, name)
		}
	}
	return changed, nil
}

// ErrWatchTimeout is returned by WaitForChange when its own timeout passes
// with no change. The CLI maps it to its own exit code.
var ErrWatchTimeout = errors.New("watch: no change before the timeout")

// WatchPolicy is how WaitForChange polls. A real `bd watch` would own this in
// cmd/bd; it lives beside the cursor in the prototype so one package tests it.
type WatchPolicy struct {
	// Interval is the wait between reads.
	Interval time.Duration
	// Timeout ends the watch with ErrWatchTimeout; 0 waits until ctx ends.
	Timeout time.Duration
	// MaxReadFailures is how many reads in a row may fail before the watch
	// gives up. A poll can fail while another process holds the embedded
	// database or a pull is applying; that must not end a long watch.
	MaxReadFailures int
	// After stands in for time.After in tests.
	After func(time.Duration) <-chan time.Time
}

// WaitForChange blocks until read returns a cursor whose tables differ from
// since, then returns that cursor and the tables that changed. An empty since
// takes the first read as the baseline. Its own timeout yields
// ErrWatchTimeout; a deadline or cancellation from ctx yields ctx's error, so
// a caller's deadline is never reported as "nothing changed".
func WaitForChange(ctx context.Context, read func(context.Context) (string, error), since string,
	policy WatchPolicy) (string, []string, error) {
	after := policy.After
	if after == nil {
		after = time.After
	}
	watchCtx := ctx
	if policy.Timeout > 0 {
		var cancel context.CancelFunc
		watchCtx, cancel = context.WithTimeoutCause(ctx, policy.Timeout, ErrWatchTimeout)
		defer cancel()
	}
	failures := 0
	for {
		now, err := read(watchCtx)
		switch {
		case err != nil && watchCtx.Err() != nil:
			return since, nil, watchStopReason(ctx, watchCtx)
		case err != nil:
			failures++
			if failures > policy.MaxReadFailures {
				return since, nil, fmt.Errorf("watch: %d reads in a row failed: %w", failures, err)
			}
		case since == "":
			failures = 0
			since = now
		default:
			failures = 0
			changed, err := ChangedTables(since, now)
			if err != nil {
				return since, nil, err
			}
			if len(changed) > 0 {
				return now, changed, nil
			}
		}
		select {
		case <-watchCtx.Done():
			return since, nil, watchStopReason(ctx, watchCtx)
		case <-after(policy.Interval):
		}
	}
}

func watchStopReason(parent, watchCtx context.Context) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if cause := context.Cause(watchCtx); errors.Is(cause, ErrWatchTimeout) {
		return ErrWatchTimeout
	}
	return watchCtx.Err()
}

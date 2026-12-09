package versioncontrolops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Change cursor (prototype for GH#5267, `bd watch`).
//
// DOLT_HASHOF_DB() (StateHash) is the wrong wake signal for a watcher: it
// hashes the whole working root, dolt-ignored tables included, so a lease
// heartbeat, a wisp write or an events-journal append moves it although no
// tracked issue changed. A change cursor instead hashes only the tables a
// watcher names, one DOLT_HASHOF_TABLE() each. Like StateHash it moves on an
// uncommitted write and on a merge (a pull), and holds still across reads and
// across a commit that leaves the data as it was.

// DurableIssueTables are the tables a default watch covers: the versioned
// issue graph. Wisp tables are dolt-ignored and opt-in.
var DurableIssueTables = []string{"issues", "dependencies", "labels", "comments"}

// WispTables are the ephemeral-plane twins a watch can add.
var WispTables = []string{"wisps", "wisp_dependencies", "wisp_labels", "wisp_comments"}

// ErrWatchTimeout is returned by WaitForChange when its context's deadline
// passes with no change. The CLI maps it to its own exit code so a caller can
// tell "nothing changed" from a failure.
var ErrWatchTimeout = errors.New("watch: no change before the deadline")

const cursorVersion = "c1."

// ChangeCursor reads one DOLT_HASHOF_TABLE() per table, in one statement so
// every hash describes the same working root, and encodes them as an opaque
// cursor. A table that does not exist hashes as "-", so a cursor still forms
// on a store that has not created an optional table.
func ChangeCursor(ctx context.Context, db DBConn, tables []string) (string, error) {
	if len(tables) == 0 {
		return "", errors.New("change cursor: no tables to watch")
	}
	names := append([]string(nil), tables...)
	sort.Strings(names)
	present, err := existingTables(ctx, db, names)
	if err != nil {
		return "", err
	}
	hashes := make(map[string]string, len(names))
	var cols []string
	var args []any
	var hashed []string
	for _, name := range names {
		if !present[name] {
			hashes[name] = "-"
			continue
		}
		cols = append(cols, "DOLT_HASHOF_TABLE(?)")
		args = append(args, name)
		hashed = append(hashed, name)
	}
	if len(cols) > 0 {
		dest := make([]string, len(cols))
		ptrs := make([]any, len(cols))
		for i := range dest {
			ptrs[i] = &dest[i]
		}
		//nolint:gosec // G202: cols is a list of constant placeholders
		if err := db.QueryRowContext(ctx, "SELECT "+strings.Join(cols, ", "), args...).Scan(ptrs...); err != nil {
			return "", fmt.Errorf("change cursor: hash tables: %w", err)
		}
		for i, name := range hashed {
			hashes[name] = dest[i]
		}
	}
	return encodeCursor(names, hashes), nil
}

func existingTables(ctx context.Context, db DBConn, names []string) (map[string]bool, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	//nolint:gosec // G202: placeholders is a run of "?"
	rows, err := db.QueryContext(ctx,
		"SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN ("+placeholders+")",
		args...)
	if err != nil {
		return nil, fmt.Errorf("change cursor: list tables: %w", err)
	}
	defer rows.Close()
	present := make(map[string]bool, len(names))
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("change cursor: list tables: %w", err)
		}
		present[name] = true
	}
	return present, rows.Err()
}

func encodeCursor(names []string, hashes map[string]string) string {
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + "=" + hashes[name]
	}
	return cursorVersion + base64.RawURLEncoding.EncodeToString([]byte(strings.Join(parts, ",")))
}

func decodeCursor(cursor string) (map[string]string, bool) {
	body, ok := strings.CutPrefix(cursor, cursorVersion)
	if !ok {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, false
	}
	hashes := map[string]string{}
	for _, part := range strings.Split(string(raw), ",") {
		name, hash, ok := strings.Cut(part, "=")
		if !ok || name == "" {
			return nil, false
		}
		hashes[name] = hash
	}
	return hashes, true
}

// ChangedTables names the tables whose hash differs between two cursors, in
// sorted order. A cursor that does not decode, or that covers a different
// table set, counts as every table changed: a stale or foreign cursor must
// wake the caller at once rather than hide a change.
func ChangedTables(since, now string) []string {
	before, okBefore := decodeCursor(since)
	after, okAfter := decodeCursor(now)
	if !okAfter {
		return nil
	}
	names := make([]string, 0, len(after))
	for name := range after {
		names = append(names, name)
	}
	sort.Strings(names)
	if !okBefore || len(before) != len(after) {
		return names
	}
	var changed []string
	for _, name := range names {
		if prev, ok := before[name]; !ok || prev != after[name] {
			changed = append(changed, name)
		}
	}
	return changed
}

// WaitForChange blocks until read returns a cursor whose tables differ from
// since, then returns that cursor and the tables that changed. An empty since
// takes the first read as the baseline. It polls, waiting interval between
// reads (after takes the place of time.After in tests). When ctx's deadline
// passes first it returns since and ErrWatchTimeout; when ctx is cancelled
// it returns ctx.Err().
func WaitForChange(ctx context.Context, read func(context.Context) (string, error), since string,
	interval time.Duration, after func(time.Duration) <-chan time.Time) (string, []string, error) {
	if after == nil {
		after = time.After
	}
	for {
		now, err := read(ctx)
		if err != nil {
			if ctxErr := watchContextError(ctx); ctxErr != nil {
				return since, nil, ctxErr
			}
			return since, nil, err
		}
		if since == "" {
			since = now
		} else if changed := ChangedTables(since, now); len(changed) > 0 {
			return now, changed, nil
		}
		select {
		case <-ctx.Done():
			return since, nil, watchContextError(ctx)
		case <-after(interval):
		}
	}
}

func watchContextError(ctx context.Context) error {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ErrWatchTimeout
	default:
		return ctx.Err()
	}
}

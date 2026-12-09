package versioncontrolops

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"
)

func testCursorAt(database, branch string, hashes map[string]string) string {
	names := make([]string, 0, len(hashes))
	for n := range hashes {
		names = append(names, n)
	}
	sort.Strings(names)
	return encodeCursor(database, branch, names, hashes)
}

func testCursor(hashes map[string]string) string { return testCursorAt("beads", "main", hashes) }

func TestChangedTables(t *testing.T) {
	base := testCursor(map[string]string{"issues": "a", "labels": "b"})
	cases := []struct {
		name    string
		since   string
		want    []string
		wantErr error
	}{
		{"same cursor", base, nil, nil},
		{"one table moved", testCursor(map[string]string{"issues": "a", "labels": "z"}), []string{"labels"}, nil},
		{"different table set wakes on every table", testCursor(map[string]string{"issues": "a"}), []string{"issues", "labels"}, nil},
		{"table that was missing", testCursor(map[string]string{"issues": "a", "labels": "-"}), []string{"labels"}, nil},
		{"typo is a usage error, not a change", "c2.not-a-cursor", nil, ErrMalformedCursor},
		{"old cursor version is a usage error", "c1.aXNzdWVzPWE", nil, ErrMalformedCursor},
		{"cursor from another database", testCursorAt("other", "main", map[string]string{"issues": "a", "labels": "b"}), nil, ErrMalformedCursor},
		{"cursor from another branch", testCursorAt("beads", "feature", map[string]string{"issues": "a", "labels": "b"}), nil, ErrMalformedCursor},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ChangedTables(tc.since, base)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ChangedTables = %v, want %v", got, tc.want)
			}
		})
	}
}

// fakeReads returns each result in turn, repeating the last one.
type fakeRead struct {
	cursor string
	err    error
}

func fakeReads(results ...fakeRead) func(context.Context) (string, error) {
	i := 0
	return func(context.Context) (string, error) {
		r := results[min(i, len(results)-1)]
		i++
		return r.cursor, r.err
	}
}

func immediately(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

var (
	cursorA = testCursor(map[string]string{"issues": "a"})
	cursorB = testCursor(map[string]string{"issues": "b"})
	errBusy = errors.New("database is locked")
)

func TestWaitForChangeWakesOnChange(t *testing.T) {
	got, changed, err := WaitForChange(t.Context(),
		fakeReads(fakeRead{cursor: cursorA}, fakeRead{cursor: cursorA}, fakeRead{cursor: cursorB}), "",
		WatchPolicy{Interval: time.Second, After: immediately})
	if err != nil || got != cursorB || !reflect.DeepEqual(changed, []string{"issues"}) {
		t.Fatalf("got %q %v %v, want %q [issues] nil", got, changed, err, cursorB)
	}
}

// TestWaitForChangeSinceClosesTheArmRace pins --since: a change that landed
// between the caller's read and arming the watch wakes it on the first read.
func TestWaitForChangeSinceClosesTheArmRace(t *testing.T) {
	reads := 0
	read := func(context.Context) (string, error) { reads++; return cursorB, nil }
	got, _, err := WaitForChange(t.Context(), read, cursorA, WatchPolicy{Interval: time.Hour, After: immediately})
	if err != nil || got != cursorB || reads != 1 {
		t.Fatalf("got %q after %d reads (err %v), want %q after 1 read", got, reads, err, cursorB)
	}
}

func TestWaitForChangeRejectsAMalformedSince(t *testing.T) {
	_, _, err := WaitForChange(t.Context(), fakeReads(fakeRead{cursor: cursorA}), "c2.typo",
		WatchPolicy{Interval: time.Millisecond, After: immediately})
	if !errors.Is(err, ErrMalformedCursor) {
		t.Fatalf("err = %v, want ErrMalformedCursor", err)
	}
}

func TestWaitForChangeTimesOutOnItsOwnTimeout(t *testing.T) {
	got, changed, err := WaitForChange(t.Context(), fakeReads(fakeRead{cursor: cursorA}), "",
		WatchPolicy{Interval: time.Millisecond, Timeout: 20 * time.Millisecond})
	if !errors.Is(err, ErrWatchTimeout) || got != cursorA || changed != nil {
		t.Fatalf("got %q %v %v, want the unchanged cursor and ErrWatchTimeout", got, changed, err)
	}
}

// TestWaitForChangeParentDeadlineIsNotATimeout pins that only the watch's own
// timeout reads as "nothing changed" (exit 2); a caller's deadline does not.
func TestWaitForChangeParentDeadlineIsNotATimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, _, err := WaitForChange(ctx, fakeReads(fakeRead{cursor: cursorA}), "",
		WatchPolicy{Interval: time.Millisecond, Timeout: time.Hour})
	if errors.Is(err, ErrWatchTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the parent's DeadlineExceeded", err)
	}
}

func TestWaitForChangeRidesOutTransientReadFailures(t *testing.T) {
	got, _, err := WaitForChange(t.Context(),
		fakeReads(fakeRead{cursor: cursorA}, fakeRead{err: errBusy}, fakeRead{err: errBusy}, fakeRead{cursor: cursorB}), "",
		WatchPolicy{Interval: time.Millisecond, MaxReadFailures: 3, After: immediately})
	if err != nil || got != cursorB {
		t.Fatalf("got %q %v, want %q after two failed polls", got, err, cursorB)
	}
}

func TestWaitForChangeGivesUpAfterTooManyFailures(t *testing.T) {
	_, _, err := WaitForChange(t.Context(), fakeReads(fakeRead{cursor: cursorA}, fakeRead{err: errBusy}), "",
		WatchPolicy{Interval: time.Millisecond, MaxReadFailures: 2, After: immediately})
	if !errors.Is(err, errBusy) {
		t.Fatalf("err = %v, want the read error after the failure budget", err)
	}
}

package versioncontrolops

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"
)

func testCursor(hashes map[string]string) string {
	names := make([]string, 0, len(hashes))
	for n := range hashes {
		names = append(names, n)
	}
	sort.Strings(names)
	return encodeCursor(names, hashes)
}

func TestChangedTables(t *testing.T) {
	base := testCursor(map[string]string{"issues": "a", "labels": "b"})
	cases := []struct {
		name  string
		since string
		now   string
		want  []string
	}{
		{"same cursor", base, base, nil},
		{"one table moved", base, testCursor(map[string]string{"issues": "a", "labels": "c"}), []string{"labels"}},
		{"garbled since wakes on every table", "not-a-cursor", base, []string{"issues", "labels"}},
		{"different table set wakes on every table", testCursor(map[string]string{"issues": "a"}), base, []string{"issues", "labels"}},
		{"missing table hashes as dash", testCursor(map[string]string{"issues": "a", "labels": "-"}), base, []string{"labels"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ChangedTables(tc.since, tc.now); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ChangedTables = %v, want %v", got, tc.want)
			}
		})
	}
}

// fakeReads returns each cursor in turn, repeating the last one.
func fakeReads(cursors ...string) func(context.Context) (string, error) {
	i := 0
	return func(context.Context) (string, error) {
		c := cursors[min(i, len(cursors)-1)]
		i++
		return c, nil
	}
}

func immediately(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func TestWaitForChangeWakesOnChange(t *testing.T) {
	a := testCursor(map[string]string{"issues": "a"})
	b := testCursor(map[string]string{"issues": "b"})
	got, changed, err := WaitForChange(t.Context(), fakeReads(a, a, a, b), "", time.Second, immediately)
	if err != nil {
		t.Fatalf("WaitForChange: %v", err)
	}
	if got != b || !reflect.DeepEqual(changed, []string{"issues"}) {
		t.Fatalf("got cursor %q changed %v, want %q [issues]", got, changed, b)
	}
}

// TestWaitForChangeSinceClosesTheArmRace pins --since: a change that landed
// between the caller's last read and arming the watch wakes it at once.
func TestWaitForChangeSinceClosesTheArmRace(t *testing.T) {
	a := testCursor(map[string]string{"issues": "a"})
	b := testCursor(map[string]string{"issues": "b"})
	reads := 0
	read := func(context.Context) (string, error) { reads++; return b, nil }
	got, _, err := WaitForChange(t.Context(), read, a, time.Hour, immediately)
	if err != nil || got != b || reads != 1 {
		t.Fatalf("got %q after %d reads (err %v), want %q after 1 read", got, reads, err, b)
	}
}

func TestWaitForChangeTimesOut(t *testing.T) {
	a := testCursor(map[string]string{"issues": "a"})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	got, changed, err := WaitForChange(ctx, fakeReads(a), "", time.Millisecond, nil)
	if !errors.Is(err, ErrWatchTimeout) {
		t.Fatalf("err = %v, want ErrWatchTimeout", err)
	}
	if got != a || changed != nil {
		t.Fatalf("a timeout returns the unchanged cursor; got %q %v", got, changed)
	}
}

func TestWaitForChangeReturnsReadError(t *testing.T) {
	boom := errors.New("boom")
	read := func(context.Context) (string, error) { return "", boom }
	if _, _, err := WaitForChange(t.Context(), read, "", time.Millisecond, immediately); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
}

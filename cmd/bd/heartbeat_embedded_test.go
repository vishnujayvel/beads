//go:build cgo

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/configfile"
	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
)

// runHeartbeatEmbedded runs bd <verb> (heartbeat or hb) as actor and returns
// stdout, stderr and the exit error.
func runHeartbeatEmbedded(t *testing.T, bd, dir, actor, verb string, args ...string) (string, string, error) {
	t.Helper()
	cmd := exec.Command(bd, append([]string{"--actor", actor, verb}, args...)...)
	cmd.Dir = dir
	cmd.Env = bdEnv(dir)
	stdout, stderr, err := runCommandBuffers(t, cmd)
	return stdout.String(), stderr.String(), err
}

// requireLeaseAtLeast fails unless id's lease expires at least atLeast from now.
func requireLeaseAtLeast(t *testing.T, bd, dir, id string, atLeast time.Duration) {
	t.Helper()
	got := bdShow(t, bd, dir, id)
	if got.LeaseExpiresAt == nil {
		t.Fatalf("%s has no lease after heartbeat", id)
	}
	if until := time.Until(*got.LeaseExpiresAt); until < atLeast {
		t.Errorf("%s lease expires in %v, want at least %v", id, until, atLeast)
	}
}

// embeddedDoltCommitCount counts the workspace's Dolt commits.
func embeddedDoltCommitCount(t *testing.T, beadsDir string) int {
	t.Helper()
	database := ""
	if cfg, _ := configfile.Load(beadsDir); cfg != nil {
		database = cfg.GetDoltDatabase()
	}
	db, cleanup, err := embeddeddolt.OpenSQL(t.Context(), filepath.Join(beadsDir, "embeddeddolt"), database, "main")
	if err != nil {
		t.Fatalf("OpenSQL: %v", err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Fatalf("cleanup: %v", err)
		}
	}()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM dolt_log").Scan(&n); err != nil {
		t.Fatalf("count dolt_log: %v", err)
	}
	return n
}

// requireInOrder fails unless each want appears in text after the previous one.
func requireInOrder(t *testing.T, label, text string, wants ...string) {
	t.Helper()
	pos := 0
	for _, w := range wants {
		i := strings.Index(text[pos:], w)
		if i < 0 {
			t.Errorf("%s lacks %q after offset %d (or out of order):\n%s", label, w, pos, text)
			return
		}
		pos += i + len(w)
	}
}

// TestEmbeddedHeartbeatMultipleIDs covers bd heartbeat with several IDs
// (GH#8369): each lease is refreshed on its own, a failure on one ID does not
// stop the others, the exit status is nonzero when any ID failed, and --json
// prints one entry per ID in the order given.
func TestEmbeddedHeartbeatMultipleIDs(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt integration tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)
	dir, beadsDir, _ := bdInit(t, bd, "--prefix", "hm")

	claim := func(t *testing.T, title, actor string) string {
		t.Helper()
		issue := bdCreate(t, bd, dir, title, "--type", "task")
		bdUpdate(t, bd, dir, issue.ID, "--claim", "--actor", actor)
		return issue.ID
	}

	t.Run("refreshes_every_lease", func(t *testing.T) {
		a := claim(t, "Batch A", "worker-1")
		b := claim(t, "Batch B", "worker-1")

		// The claims carry the default lease; --ttl 4h on the heartbeat makes
		// a refreshed lease unmistakable. A refresh writes only the lease
		// table, so the batch mints no Dolt commit.
		commitsBefore := embeddedDoltCommitCount(t, beadsDir)
		out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "heartbeat", a, b, "--ttl", "4h")
		if err != nil {
			t.Fatalf("heartbeat %s %s: %v\nstdout:\n%s\nstderr:\n%s", a, b, err, out, stderr)
		}
		if commitsAfter := embeddedDoltCommitCount(t, beadsDir); commitsAfter != commitsBefore {
			t.Errorf("batch heartbeat minted Dolt commits: %d -> %d", commitsBefore, commitsAfter)
		}
		requireInOrder(t, "stdout", out, "Heartbeat "+a, "Heartbeat "+b)
		for _, id := range []string{a, b} {
			if !strings.Contains(out, "Heartbeat "+id) {
				t.Errorf("missing success line for %s:\n%s", id, out)
			}
			requireLeaseAtLeast(t, bd, dir, id, 3*time.Hour)
		}
	})

	t.Run("hb_alias", func(t *testing.T) {
		a := claim(t, "Alias A", "worker-1")
		b := claim(t, "Alias B", "worker-1")
		if out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "hb", a, b, "--ttl", "4h"); err != nil {
			t.Fatalf("hb %s %s: %v\nstdout:\n%s\nstderr:\n%s", a, b, err, out, stderr)
		}
		requireLeaseAtLeast(t, bd, dir, a, 3*time.Hour)
		requireLeaseAtLeast(t, bd, dir, b, 3*time.Hour)
	})

	t.Run("partial_failure_keeps_going", func(t *testing.T) {
		first := claim(t, "Mine first", "worker-1")
		theirs := claim(t, "Theirs", "worker-2")
		closed := claim(t, "Closed", "worker-1")
		if out, err := bdRunWithFlockRetry(t, bd, dir, "--actor", "worker-1", "close", closed); err != nil {
			t.Fatalf("close %s: %v\n%s", closed, err, out)
		}
		last := claim(t, "Mine last", "worker-1")
		missing := "hm-doesnotexist"

		out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "heartbeat", first, theirs, closed, missing, last, "--ttl", "4h")
		if err == nil {
			t.Fatalf("expected nonzero exit when some heartbeats fail\nstdout:\n%s\nstderr:\n%s", out, stderr)
		}
		requireInOrder(t, "stdout", out, "Heartbeat "+first, "Heartbeat "+last)
		for _, id := range []string{first, last} {
			requireLeaseAtLeast(t, bd, dir, id, 3*time.Hour)
		}
		requireInOrder(t, "stderr", stderr,
			"heartbeat "+theirs+": ", "heartbeat "+closed+": ", "resolving "+missing+": ")
		if got := bdShow(t, bd, dir, theirs); got.LeaseExpiresAt != nil && time.Until(*got.LeaseExpiresAt) > time.Hour {
			t.Errorf("another actor's lease on %s was refreshed to %v", theirs, got.LeaseExpiresAt)
		}
	})

	t.Run("json_one_entry_per_id", func(t *testing.T) {
		mine := claim(t, "JSON mine", "worker-1")
		theirs := claim(t, "JSON theirs", "worker-2")
		missing := "hm-nojson"

		out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "heartbeat", mine, theirs, missing, "--json")
		if err == nil {
			t.Fatalf("expected nonzero exit when some heartbeats fail\nstdout:\n%s\nstderr:\n%s", out, stderr)
		}
		requireInOrder(t, "stderr", stderr, "Error: heartbeat "+theirs+": ", "Error: resolving "+missing+": ")
		var entries []map[string]any
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(out)), &entries); jerr != nil {
			t.Fatalf("parse heartbeat --json array: %v\n%s", jerr, out)
		}
		want := []map[string]any{
			{"id": mine, "status": "heartbeat", "owner": "worker-1"},
			{"id": theirs, "status": "error"},
			{"id": missing, "status": "error"},
		}
		if len(entries) != len(want) {
			t.Fatalf("got %d entries, want %d:\n%s", len(entries), len(want), out)
		}
		for i, w := range want {
			for k, v := range w {
				if entries[i][k] != v {
					t.Errorf("entry %d .%s = %v, want %v", i, k, entries[i][k], v)
				}
			}
			_, hasErr := entries[i]["error"]
			_, hasOwner := entries[i]["owner"]
			if failed := w["status"] == "error"; hasErr != failed || hasOwner == failed {
				t.Errorf("entry %d keys wrong for status %v: %v", i, w["status"], entries[i])
			}
		}
	})

	t.Run("all_fail_still_reports_each", func(t *testing.T) {
		theirs := claim(t, "All fail theirs", "worker-2")
		missing := "hm-allfailmissing"
		out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "heartbeat", theirs, missing, "--json")
		if err == nil {
			t.Fatalf("expected nonzero exit when every heartbeat fails\nstdout:\n%s\nstderr:\n%s", out, stderr)
		}
		var entries []map[string]any
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(out)), &entries); jerr != nil {
			t.Fatalf("parse heartbeat --json array: %v\n%s", jerr, out)
		}
		if len(entries) != 2 || entries[0]["status"] != "error" || entries[1]["status"] != "error" {
			t.Errorf("want two error entries, got %v", entries)
		}
	})

	t.Run("duplicate_id_refreshed_twice", func(t *testing.T) {
		mine := claim(t, "Duplicate", "worker-1")
		out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "heartbeat", mine, mine, "--json")
		if err != nil {
			t.Fatalf("heartbeat %s %s: %v\nstdout:\n%s\nstderr:\n%s", mine, mine, err, out, stderr)
		}
		var entries []map[string]any
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(out)), &entries); jerr != nil {
			t.Fatalf("parse heartbeat --json array: %v\n%s", jerr, out)
		}
		if len(entries) != 2 || entries[0]["status"] != "heartbeat" || entries[1]["status"] != "heartbeat" {
			t.Errorf("want two heartbeat entries, got %v", entries)
		}
	})

	t.Run("single_id_json_unchanged", func(t *testing.T) {
		mine := claim(t, "Single JSON", "worker-1")
		out, stderr, err := runHeartbeatEmbedded(t, bd, dir, "worker-1", "heartbeat", mine, "--json")
		if err != nil {
			t.Fatalf("heartbeat --json: %v\nstdout:\n%s\nstderr:\n%s", err, out, stderr)
		}
		var got map[string]any
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); jerr != nil {
			t.Fatalf("single-ID heartbeat --json must stay one object: %v\n%s", jerr, out)
		}
		delete(got, "schema_version")
		want := map[string]any{"id": mine, "status": "heartbeat", "owner": "worker-1"}
		if len(got) != len(want) {
			t.Errorf("single-ID heartbeat --json shape drifted: %v", got)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf(".%s = %v, want %v", k, got[k], v)
			}
		}
	})
}

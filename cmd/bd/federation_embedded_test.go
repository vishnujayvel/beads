//go:build cgo

package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/steveyegge/beads/internal/storage"
)

// bdFederation runs "bd federation" with extra args. Returns combined output.
func bdFederation(t *testing.T, bd, dir string, args ...string) string {
	t.Helper()
	fullArgs := append([]string{"federation"}, args...)
	cmd := exec.Command(bd, fullArgs...)
	cmd.Dir = dir
	cmd.Env = bdEnv(dir)
	stdout, stderr, err := runCommandBuffers(t, cmd)
	if err != nil {
		t.Fatalf("bd federation %s failed: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

// bdFederationFail runs "bd federation" expecting failure.
func bdFederationFail(t *testing.T, bd, dir string, args ...string) string {
	t.Helper()
	fullArgs := append([]string{"federation"}, args...)
	cmd := exec.Command(bd, fullArgs...)
	cmd.Dir = dir
	cmd.Env = bdEnv(dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("bd federation %s should have failed, got: %s", strings.Join(args, " "), out)
	}
	return string(out)
}

// assertExactJSONKeys pins a JSON object's key set: every wanted key present,
// nothing else added.
func assertExactJSONKeys(t *testing.T, what string, obj map[string]json.RawMessage, want ...string) {
	t.Helper()
	wanted := make(map[string]bool, len(want))
	for _, key := range want {
		wanted[key] = true
		if _, ok := obj[key]; !ok {
			t.Errorf("%s is missing key %q", what, key)
		}
	}
	for key := range obj {
		if !wanted[key] {
			t.Errorf("%s gained key %q, want only %v", what, key, want)
		}
	}
}

func TestFormatFederationPeerListJSONPreservesLegacyKeys(t *testing.T) {
	formatted := formatFederationPeerListJSON([]storage.RemoteInfo{{
		Name: "town-beta",
		URL:  "file:///tmp/town-beta",
	}})

	raw, err := json.Marshal(formatted)
	if err != nil {
		t.Fatalf("marshal federation peer JSON: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `"Name":"town-beta"`) || !strings.Contains(body, `"URL":"file:///tmp/town-beta"`) {
		t.Fatalf("formatted JSON should preserve legacy Name/URL keys, got %s", body)
	}
	if strings.Contains(body, `"name"`) || strings.Contains(body, `"url"`) {
		t.Fatalf("formatted JSON should not expose lowercase RemoteInfo storage tags, got %s", body)
	}
}

func TestFederationSyncFailuresExitCode(t *testing.T) {
	conflict := []storage.Conflict{{Field: "issues"}}
	tests := []struct {
		name       string
		strategy   string
		results    []*storage.SyncResult
		wantFailed int
		wantCode   int
	}{
		{"all synced", "", []*storage.SyncResult{{Peer: "a"}, {Peer: "b"}}, 0, 0},
		{"skipped push is not a failure", "", []*storage.SyncResult{{Peer: "a", PushError: errors.New("no push")}}, 0, 0},
		{"fetch failure", "", []*storage.SyncResult{{Peer: "a", Error: errors.New("fetch failed")}}, 1, 1},
		{"one of two fails", "", []*storage.SyncResult{{Peer: "a"}, {Peer: "b", Error: errors.New("fetch failed")}}, 1, 1},
		{"unresolved conflicts only", "", []*storage.SyncResult{{Peer: "a", Conflicts: conflict, Error: errors.New("merge conflicts")}}, 1, ExitSyncConflict},
		{"conflict plus transport failure", "", []*storage.SyncResult{
			{Peer: "a", Conflicts: conflict, Error: errors.New("merge conflicts")},
			{Peer: "b", Error: errors.New("fetch failed")},
		}, 2, 1},
		{"failure after conflicts were resolved", "ours", []*storage.SyncResult{
			{Peer: "a", Conflicts: conflict, ConflictsResolved: true, Error: errors.New("recompute failed")},
		}, 1, 1},
		{"resolution failed with a strategy", "theirs", []*storage.SyncResult{
			{Peer: "a", Conflicts: conflict, Error: errors.New("conflict resolution failed for issues")},
		}, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed, code := federationSyncFailures(tt.results, tt.strategy)
			if failed != tt.wantFailed || code != tt.wantCode {
				t.Errorf("federationSyncFailures() = (%d, %d), want (%d, %d)", failed, code, tt.wantFailed, tt.wantCode)
			}
		})
	}
}

func TestFederationSyncJSONResultRendersErrorText(t *testing.T) {
	raw, err := json.Marshal([]federationSyncJSONResult{
		newFederationSyncJSONResult(&storage.SyncResult{Peer: "down", Error: errors.New("fetch failed: no such remote")}),
		newFederationSyncJSONResult(&storage.SyncResult{Peer: "up", Fetched: true, PushError: errors.New("permission denied")}),
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
	legacyKeys := []string{"Peer", "StartTime", "EndTime", "Fetched", "Merged", "Pushed",
		"PulledCommits", "PushedCommits", "Conflicts", "ConflictsResolved", "Error", "PushError"}
	for i, obj := range got {
		assertExactJSONKeys(t, fmt.Sprintf("results[%d]", i), obj, legacyKeys...)
	}
	if string(got[0]["Error"]) != `"fetch failed: no such remote"` || string(got[0]["PushError"]) != "null" {
		t.Errorf("failed peer: Error=%s PushError=%s", got[0]["Error"], got[0]["PushError"])
	}
	if string(got[1]["Error"]) != "null" || string(got[1]["PushError"]) != `"permission denied"` {
		t.Errorf("synced peer: Error=%s PushError=%s", got[1]["Error"], got[1]["PushError"])
	}
}

// TestEmbeddedFederationSyncFailingPeer runs bd federation sync against peers
// whose remotes do not exist: the command must exit non-zero and say why.
func TestEmbeddedFederationSyncFailingPeer(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt federation tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)
	dir, _, _ := bdInit(t, bd, "--prefix", "fdsyf")
	for _, peer := range []string{"gone-a", "gone-b"} {
		bdFederation(t, bd, dir, "add-peer", peer, "file://"+filepath.Join(t.TempDir(), peer))
	}

	runSync := func(args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(bd, append([]string{"federation", "sync"}, args...)...)
		cmd.Dir = dir
		cmd.Env = bdEnv(dir)
		stdout, stderr, err := runCommandBuffers(t, cmd)
		var exitErr *exec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			t.Fatalf("bd federation sync %v: %v", args, err)
		}
		code := 0
		if exitErr != nil {
			code = exitErr.ExitCode()
		}
		return stdout.String(), stderr.String(), code
	}

	t.Run("text", func(t *testing.T) {
		stdout, stderr, code := runSync()
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "federation sync failed for 2 of 2 peer(s)") {
			t.Errorf("stderr should summarize the failed peers, got:\n%s", stderr)
		}
	})

	t.Run("json", func(t *testing.T) {
		stdout, stderr, code := runSync("--json")
		if code != 1 {
			t.Fatalf("exit code = %d, want 1\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		var out struct {
			Results []struct {
				Peer  string
				Error *string
			}
		}
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("parse --json output: %v\n%s", err, stdout)
		}
		if strings.Contains(stderr, "federation sync failed") {
			t.Errorf("--json should not add the text-mode summary, stderr:\n%s", stderr)
		}
		if len(out.Results) != 2 {
			t.Fatalf("want 2 results, got %d: %s", len(out.Results), stdout)
		}
		for _, r := range out.Results {
			if r.Error == nil || *r.Error == "" {
				t.Errorf("peer %s: Error should carry the failure text, got:\n%s", r.Peer, stdout)
			}
		}
	})
}

// TestEmbeddedFederationPeers and TestEmbeddedFederationStatus were split
// from TestEmbeddedFederation (originally ~282s, measured under
// --config=embedded) into 2 top-level tests over disjoint subtest groups,
// for CI shard balance (see scripts/ci/embedded_cmd_test_durations.json and
// engdocs/TESTING.md). Every original subtest is preserved exactly once.
func TestEmbeddedFederationPeers(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt federation tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)

	t.Run("list_peers_empty", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdlst0")

		out := bdFederation(t, bd, dir, "list-peers")
		if !strings.Contains(out, "No federation peers") {
			t.Errorf("expected 'No federation peers', got: %s", out)
		}
	})

	t.Run("list_peers_empty_json", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdlstj")

		out := bdFederation(t, bd, dir, "list-peers", "--json")
		// Should be valid JSON (empty array or null)
		out = strings.TrimSpace(out)
		if out != "null" && out != "[]" {
			// Try parsing as JSON array
			var result []interface{}
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatalf("expected valid JSON array, got: %s", out)
			}
		}
	})

	t.Run("add_peer_simple", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdadd")

		out := bdFederation(t, bd, dir, "add-peer", "test-peer", "file:///tmp/fake-peer")
		if !strings.Contains(out, "test-peer") {
			t.Errorf("expected peer name in output, got: %s", out)
		}

		// Verify it appears in list
		listOut := bdFederation(t, bd, dir, "list-peers")
		if !strings.Contains(listOut, "test-peer") {
			t.Errorf("expected 'test-peer' in list, got: %s", listOut)
		}
	})

	t.Run("add_peer_json", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdaddj")

		out := bdFederation(t, bd, dir, "add-peer", "json-peer", "file:///tmp/json-peer", "--json")
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("failed to parse JSON: %v\n%s", err, out)
		}
		if added, _ := result["added"].(string); added != "json-peer" {
			t.Errorf("expected added='json-peer', got %q", added)
		}
	})

	t.Run("add_peer_with_credentials", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdcred")

		out := bdFederation(t, bd, dir, "add-peer", "auth-peer", "file:///tmp/auth-peer",
			"--user", "admin", "--password", "secret", "--json")
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("failed to parse JSON: %v\n%s", err, out)
		}
		if hasAuth, _ := result["has_auth"].(bool); !hasAuth {
			t.Error("expected has_auth=true")
		}
	})

	t.Run("add_peer_with_sovereignty", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdsov")

		out := bdFederation(t, bd, dir, "add-peer", "sov-peer", "file:///tmp/sov-peer",
			"--sovereignty", "T2", "--json")
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("failed to parse JSON: %v\n%s", err, out)
		}
		if sov, _ := result["sovereignty"].(string); sov != "T2" {
			t.Errorf("expected sovereignty='T2', got %q", sov)
		}
	})
}

func TestEmbeddedFederationStatus(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt federation tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)

	t.Run("remove_peer", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdrm")

		bdFederation(t, bd, dir, "add-peer", "removable", "file:///tmp/removable")

		// Verify it exists
		listOut := bdFederation(t, bd, dir, "list-peers")
		if !strings.Contains(listOut, "removable") {
			t.Fatalf("peer should exist before removal, got: %s", listOut)
		}

		// Remove it
		out := bdFederation(t, bd, dir, "remove-peer", "removable")
		if !strings.Contains(out, "removable") {
			t.Errorf("expected peer name in removal output, got: %s", out)
		}

		// Verify it's gone
		listOut = bdFederation(t, bd, dir, "list-peers")
		if strings.Contains(listOut, "removable") {
			t.Errorf("peer should be gone after removal, got: %s", listOut)
		}
	})

	t.Run("remove_peer_json", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdrmj")

		bdFederation(t, bd, dir, "add-peer", "rm-json", "file:///tmp/rm-json")

		out := bdFederation(t, bd, dir, "remove-peer", "rm-json", "--json")
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("failed to parse JSON: %v\n%s", err, out)
		}
		if removed, _ := result["removed"].(string); removed != "rm-json" {
			t.Errorf("expected removed='rm-json', got %q", removed)
		}
	})

	t.Run("status_no_peers", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdst0")

		out := bdFederation(t, bd, dir, "status")
		if !strings.Contains(out, "No federation peers") {
			t.Errorf("expected 'No federation peers', got: %s", out)
		}
	})

	// Machine B: the peer row arrived with the database, the machine-local
	// credential key did not. Status must point at the local key rather than
	// report the peer as unreachable (GH#5085 review).
	t.Run("status_credential_key_mismatch", func(t *testing.T) {
		dir, beadsDir, _ := bdInit(t, bd, "--prefix", "fdkey")

		bdFederation(t, bd, dir, "add-peer", "keyless", "file:///tmp/keyless",
			"--user", "admin", "--password", "secret")

		otherKey := make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, otherKey); err != nil {
			t.Fatalf("generate replacement key: %v", err)
		}
		if err := os.WriteFile(filepath.Join(beadsDir, ".beads-credential-key"), otherKey, 0600); err != nil {
			t.Fatalf("write replacement key: %v", err)
		}

		out := bdFederation(t, bd, dir, "status")
		if !strings.Contains(out, "Local credential error") {
			t.Errorf("expected the local-credential label, got: %s", out)
		}
		if strings.Contains(out, "Unreachable:") {
			t.Errorf("a local key failure should not be reported as unreachable, got: %s", out)
		}
		for _, want := range []string{".beads-credential-key", "machine-local", "bd federation add-peer"} {
			if !strings.Contains(out, want) {
				t.Errorf("status output does not mention %q, got: %s", want, out)
			}
		}

		// The local-credential signal is a text-mode label carried by an
		// unexported field, so --json keeps exactly the keys it had before that
		// field existed. Asserted with the failing peer present, which is the
		// only shape where the field is set.
		jsonOut := bdFederation(t, bd, dir, "status", "--json")
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(jsonOut), &payload); err != nil {
			t.Fatalf("failed to parse status --json: %v\n%s", err, jsonOut)
		}
		// schema_version comes from the outputJSON envelope, not from this command.
		assertExactJSONKeys(t, "status --json", payload, "peers", "pendingChanges", "schema_version")

		var peers []map[string]json.RawMessage
		if err := json.Unmarshal(payload["peers"], &peers); err != nil {
			t.Fatalf("failed to parse status --json peers: %v\n%s", err, jsonOut)
		}
		if len(peers) != 1 {
			t.Fatalf("status --json peers length = %d, want 1: %s", len(peers), jsonOut)
		}
		assertExactJSONKeys(t, "status --json peer", peers[0], "Status", "URL", "Reachable", "ReachError")
	})

	t.Run("status_json_no_peers", func(t *testing.T) {
		dir, _, _ := bdInit(t, bd, "--prefix", "fdstj")

		out := bdFederation(t, bd, dir, "status", "--json")
		var result map[string]interface{}
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("failed to parse JSON: %v\n%s", err, out)
		}
		if _, ok := result["peers"]; !ok {
			t.Error("missing 'peers' in status JSON")
		}
	})
}

func TestEmbeddedFederationConcurrent(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt federation tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)
	dir, _, _ := bdInit(t, bd, "--prefix", "fdconc")

	const numWorkers = 10

	type result struct {
		worker int
		out    string
		err    error
	}

	results := make([]result, numWorkers)
	var wg sync.WaitGroup
	wg.Add(numWorkers)

	for w := 0; w < numWorkers; w++ {
		go func(worker int) {
			defer wg.Done()
			peerName := fmt.Sprintf("conc-peer-%d", worker)
			peerURL := fmt.Sprintf("file:///tmp/conc-peer-%d", worker)
			cmd := exec.Command(bd, "federation", "add-peer", peerName, peerURL)
			cmd.Dir = dir
			cmd.Env = bdEnv(dir)
			out, err := cmd.CombinedOutput()
			results[worker] = result{worker: worker, out: string(out), err: err}
		}(w)
	}
	wg.Wait()

	successes := 0
	for _, r := range results {
		if strings.Contains(r.out, "panic") {
			t.Errorf("worker %d panicked:\n%s", r.worker, r.out)
		}
		if r.err == nil {
			successes++
		} else if !strings.Contains(r.out, "one writer at a time") {
			t.Errorf("worker %d failed with unexpected error: %v\n%s", r.worker, r.err, r.out)
		}
	}
	if successes < 1 {
		t.Errorf("expected at least 1 successful add-peer, got %d", successes)
	}
	t.Logf("%d/%d federation workers succeeded", successes, numWorkers)
}

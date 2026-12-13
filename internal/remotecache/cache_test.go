package remotecache

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// skipIfNoDolt skips the test if the dolt CLI is not installed. Under
// GitHub Actions the test fails instead — CI must install dolt.
//
// (Duplicated inline rather than importing testutil.RequireDoltBinary to avoid
// an import cycle: testutil → doltutil → remotecache.)
func skipIfNoDolt(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("dolt"); err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatalf("dolt binary missing under GITHUB_ACTIONS: %v — the CI workflow must install dolt", err)
		}
		t.Skipf("dolt CLI not found, skipping integration test: %v", err)
	}
}

// isolateDoltConfig gives the test a private dolt global config holding the
// identity and switches that tools/bazel/test_env.sh writes, so a run outside
// that wrapper neither needs the operator's dolt identity nor reads or writes
// their ~/.dolt. The test and the Cache under test both run dolt with the
// inherited environment, hence t.Setenv.
func isolateDoltConfig(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".dolt"), 0o750); err != nil {
		t.Fatal(err)
	}
	config := `{"user.email":"test@beads.local","user.name":"beads-test","metrics.disabled":"true","versioncheck.disabled":"true"}`
	if err := os.WriteFile(filepath.Join(root, ".dolt", "config_global.json"), []byte(config+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOLT_ROOT_PATH", root)
	// Stops dolt forking a `dolt send-metrics` child that outlives the
	// command and writes into root during TempDir cleanup.
	t.Setenv("DOLT_DISABLE_EVENT_FLUSH", "1")
}

// TestEnsureRefusesOptionShapedSSHRemote pins that Ensure refuses an ssh://
// URL whose user name ssh would read as an option before it creates the
// cache entry or runs dolt: a committed config.yaml reaches Ensure through
// routing.* (bd create) and repos.additional (bd repo sync), and Dolt's ssh
// transport would run `ssh -oProxyCommand=<command>@host ...`.
func TestEnsureRefusesOptionShapedSSHRemote(t *testing.T) {
	pwned := filepath.Join(t.TempDir(), "pwned")
	remote := "ssh://-oProxyCommand=touch%20" + strings.ReplaceAll(pwned, "/", "%2F") + "@host/path"
	cache := &Cache{Dir: t.TempDir()}

	_, err := cache.Ensure(context.Background(), remote)

	if err == nil || !strings.Contains(err.Error(), "user name in a remote URL must not start with a dash") {
		t.Fatalf("Ensure(%q) error = %v, want the option-shaped user name refused", remote, err)
	}
	if _, statErr := os.Stat(cache.entryDir(remote)); !os.IsNotExist(statErr) {
		t.Errorf("Ensure created the cache entry for a refused remote (stat err = %v)", statErr)
	}
	if _, statErr := os.Stat(pwned); statErr == nil {
		t.Fatal("the injected ssh ProxyCommand ran")
	}
}

func TestDoltCloneArgs(t *testing.T) {
	t.Setenv("DOLT_REMOTE_USER", "")
	got := doltCloneArgs("https://example.com/repo", "/tmp/clone")
	want := []string{"clone", "https://example.com/repo", "/tmp/clone"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("doltCloneArgs() = %q, want %q", got, want)
	}

	t.Setenv("DOLT_REMOTE_USER", "alice")
	got = doltCloneArgs("https://example.com/repo", "/tmp/clone")
	want = []string{"clone", "--user", "alice", "https://example.com/repo", "/tmp/clone"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("doltCloneArgs() = %q, want %q", got, want)
	}
}

// initDoltRemote creates a file:// dolt remote by initializing a dolt repo,
// adding a file:// remote, and pushing to it. Returns the file:// URL that
// can be used with dolt clone.
func initDoltRemote(t *testing.T, dir string) string {
	t.Helper()

	// Create the "source" repo that we'll push from
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0o750); err != nil {
		t.Fatal(err)
	}

	// dolt init
	cmd := exec.Command("dolt", "init", "--name", "test", "--email", "test@test.com")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt init failed: %v\n%s", err, out)
	}

	// Create a table so there's data to clone
	cmd = exec.Command("dolt", "sql", "-q", "CREATE TABLE test_table (id INT PRIMARY KEY, name VARCHAR(100))")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create table failed: %v\n%s", err, out)
	}

	cmd = exec.Command("dolt", "add", ".")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt add failed: %v\n%s", err, out)
	}

	cmd = exec.Command("dolt", "commit", "-m", "init")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt commit failed: %v\n%s", err, out)
	}

	// Create the remote directory and add it as a file:// remote
	remoteDir := filepath.Join(dir, "remote-storage")
	if err := os.MkdirAll(remoteDir, 0o750); err != nil {
		t.Fatal(err)
	}
	remoteURL := "file://" + remoteDir

	cmd = exec.Command("dolt", "remote", "add", "origin", remoteURL)
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt remote add failed: %v\n%s", err, out)
	}

	// Push to create the remote storage
	cmd = exec.Command("dolt", "push", "origin", "main")
	cmd.Dir = srcDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt push failed: %v\n%s", err, out)
	}

	return remoteURL
}

func TestEnsureColdStart(t *testing.T) {
	skipIfNoDolt(t)
	isolateDoltConfig(t)
	ctx := context.Background()

	tmpDir := t.TempDir()
	remoteURL := initDoltRemote(t, filepath.Join(tmpDir, "remote"))

	cache := &Cache{Dir: filepath.Join(tmpDir, "cache")}
	entryDir, err := cache.Ensure(ctx, remoteURL)
	if err != nil {
		t.Fatalf("Ensure (cold) failed: %v", err)
	}

	// Verify the clone exists
	target := cache.cloneTarget(remoteURL)
	if !cache.doltExists(target) {
		t.Errorf("expected .dolt directory at %s", target)
	}

	// Verify metadata was written
	meta := cache.readMeta(remoteURL)
	if meta.RemoteURL != remoteURL {
		t.Errorf("meta.RemoteURL = %q, want %q", meta.RemoteURL, remoteURL)
	}
	if meta.LastPull == 0 {
		t.Error("meta.LastPull should be set after Ensure")
	}

	// Entry dir should be the parent of the clone target
	if entryDir != cache.entryDir(remoteURL) {
		t.Errorf("entryDir = %q, want %q", entryDir, cache.entryDir(remoteURL))
	}
}

func TestEnsureWarmStart(t *testing.T) {
	skipIfNoDolt(t)
	isolateDoltConfig(t)
	ctx := context.Background()

	tmpDir := t.TempDir()
	remoteURL := initDoltRemote(t, filepath.Join(tmpDir, "remote"))

	cache := &Cache{Dir: filepath.Join(tmpDir, "cache")}

	// Cold start
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (cold) failed: %v", err)
	}

	firstMeta := cache.readMeta(remoteURL)

	// Warm start (should pull, not clone)
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (warm) failed: %v", err)
	}

	secondMeta := cache.readMeta(remoteURL)
	if secondMeta.LastPull <= firstMeta.LastPull {
		t.Error("LastPull should update on warm start")
	}
}

func TestEvict(t *testing.T) {
	skipIfNoDolt(t)
	isolateDoltConfig(t)
	ctx := context.Background()

	tmpDir := t.TempDir()
	remoteURL := initDoltRemote(t, filepath.Join(tmpDir, "remote"))

	cache := &Cache{Dir: filepath.Join(tmpDir, "cache")}
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	// Verify cache exists
	if !cache.doltExists(cache.cloneTarget(remoteURL)) {
		t.Fatal("expected cache entry to exist before eviction")
	}

	// Evict
	if err := cache.Evict(remoteURL); err != nil {
		t.Fatalf("Evict failed: %v", err)
	}

	// Verify gone
	if cache.doltExists(cache.cloneTarget(remoteURL)) {
		t.Error("expected cache entry to be gone after eviction")
	}
}

func TestPush(t *testing.T) {
	skipIfNoDolt(t)
	isolateDoltConfig(t)
	ctx := context.Background()

	tmpDir := t.TempDir()
	remoteURL := initDoltRemote(t, filepath.Join(tmpDir, "remote"))

	cache := &Cache{Dir: filepath.Join(tmpDir, "cache")}

	// Clone the remote
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}

	// Make a local change in the cached clone
	target := cache.cloneTarget(remoteURL)
	cmd := exec.Command("dolt", "sql", "-q", "INSERT INTO test_table VALUES (1, 'pushed')")
	cmd.Dir = target
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("insert failed: %v\n%s", err, out)
	}

	cmd = exec.Command("dolt", "add", ".")
	cmd.Dir = target
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt add failed: %v\n%s", err, out)
	}

	cmd = exec.Command("dolt", "commit", "-m", "add row")
	cmd.Dir = target
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dolt commit failed: %v\n%s", err, out)
	}

	// Push back to remote
	if err := cache.Push(ctx, remoteURL); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	// Verify push timestamp was recorded
	meta := cache.readMeta(remoteURL)
	if meta.LastPush == 0 {
		t.Error("meta.LastPush should be set after Push")
	}

	// Verify the data made it to the remote by cloning into a fresh dir
	verifyDir := filepath.Join(tmpDir, "verify")
	cmd = exec.Command("dolt", "clone", remoteURL, verifyDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("verification clone failed: %v\n%s", err, out)
	}

	cmd = exec.Command("dolt", "sql", "-q", "SELECT name FROM test_table WHERE id = 1", "-r", "csv")
	cmd.Dir = verifyDir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("verification query failed: %v", err)
	}
	if !strings.Contains(string(out), "pushed") {
		t.Errorf("expected 'pushed' in verification output, got: %s", out)
	}
}

// doltIn runs dolt with args in dir and returns its stdout.
func doltIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("dolt", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			stderr = string(exitErr.Stderr)
		}
		t.Fatalf("dolt %s in %s: %v\n%s%s", strings.Join(args, " "), dir, err, out, stderr)
	}
	return string(out)
}

// TestEnsureRefreshMergeNamesTheTrackingRef is a regression test for #8434: a
// refresh that must merge (a commit the cache could not push, a remote that
// moved on) names the tracking ref, never the remote URL, which can carry a
// token that Push would publish; and it keeps both sides' rows.
func TestEnsureRefreshMergeNamesTheTrackingRef(t *testing.T) {
	skipIfNoDolt(t)
	isolateDoltConfig(t)
	ctx := context.Background()
	tmpDir := t.TempDir()
	remoteURL := initDoltRemote(t, filepath.Join(tmpDir, "remote"))
	cache := &Cache{Dir: filepath.Join(tmpDir, "cache")}
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (cold) failed: %v", err)
	}
	target := cache.cloneTarget(remoteURL)

	// Another clone moves the remote on.
	peer := filepath.Join(tmpDir, "peer")
	doltIn(t, tmpDir, "clone", remoteURL, peer)
	doltIn(t, peer, "sql", "-q", "INSERT INTO test_table VALUES (2, 'from-peer')")
	doltIn(t, peer, "commit", "-Am", "peer row")
	doltIn(t, peer, "push", "origin", "main")

	// The cache holds a commit it never pushed.
	doltIn(t, target, "sql", "-q", "INSERT INTO test_table VALUES (1, 'unpushed')")
	doltIn(t, target, "commit", "-Am", "local row")

	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (warm, diverged) failed: %v", err)
	}

	log := doltIn(t, target, "log", "-n", "5")
	remotePath := strings.TrimPrefix(remoteURL, "file://")
	if strings.Contains(log, remotePath) {
		t.Errorf("a refresh merge commit quotes the remote URL:\n%s", log)
	}
	if !strings.Contains(log, "Merge branch 'origin/main' into main") {
		t.Errorf("dolt log has no merge of the tracking ref; the check above proves nothing:\n%s", log)
	}
	rows := doltIn(t, target, "sql", "-r", "csv", "-q", "SELECT name FROM test_table ORDER BY id")
	for _, want := range []string{"unpushed", "from-peer"} {
		if !strings.Contains(rows, want) {
			t.Errorf("after the refresh, test_table = %q, want %q kept or merged in", rows, want)
		}
	}
	if err := cache.Push(ctx, remoteURL); err != nil {
		t.Fatalf("Push after the merge failed: %v", err)
	}
}

func TestEnsureFreshFor(t *testing.T) {
	skipIfNoDolt(t)
	isolateDoltConfig(t)
	ctx := context.Background()

	tmpDir := t.TempDir()
	remoteURL := initDoltRemote(t, filepath.Join(tmpDir, "remote"))

	cache := &Cache{
		Dir:      filepath.Join(tmpDir, "cache"),
		FreshFor: 1 * time.Hour, // very long TTL so second call skips pull
	}

	// Cold start (always clones)
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (cold) failed: %v", err)
	}

	firstMeta := cache.readMeta(remoteURL)

	// Second call should skip pull because of FreshFor
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (warm, fresh) failed: %v", err)
	}

	secondMeta := cache.readMeta(remoteURL)
	if secondMeta.LastPull != firstMeta.LastPull {
		t.Error("LastPull should NOT update when cache is still fresh")
	}

	// With FreshFor=0, should always pull
	cache.FreshFor = 0
	if _, err := cache.Ensure(ctx, remoteURL); err != nil {
		t.Fatalf("Ensure (warm, FreshFor=0) failed: %v", err)
	}

	thirdMeta := cache.readMeta(remoteURL)
	if thirdMeta.LastPull <= firstMeta.LastPull {
		t.Error("LastPull should update when FreshFor=0")
	}
}

func TestDefaultCache(t *testing.T) {
	cache, err := DefaultCache()
	if err != nil {
		t.Fatalf("DefaultCache failed: %v", err)
	}
	if cache.Dir == "" {
		t.Error("cache.Dir should not be empty")
	}
	// Should end with beads/remotes
	if filepath.Base(filepath.Dir(cache.Dir)) != "beads" || filepath.Base(cache.Dir) != "remotes" {
		t.Errorf("unexpected cache dir: %s", cache.Dir)
	}
}

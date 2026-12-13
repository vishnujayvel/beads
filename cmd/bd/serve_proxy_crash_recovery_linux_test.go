//go:build cgo && linux

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/storage/dbproxy/pidfile"
	"github.com/steveyegge/beads/internal/storage/dbproxy/proxy"
)

// GH#8145: `bd serve` must recover, without a restart, when the proxy child it
// reads through is killed. The kill is the crash shape the idle-exit tests do
// not cover: the proxy goes away while serve's pool still holds open
// connections to it, and with no idle timeout (server mode) it would never go
// away on its own.

// TestServerModeServeRecoversAfterProxyKilled drives the topology the issue
// reports: `bd init --server` against an external dolt sql-server, which serve
// fronts through a proxy child it spawns with no idle timeout.
func TestServerModeServeRecoversAfterProxyKilled(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newServerModeProject(t, bd, "srvkill")

	sp := startServe(t, bd, p.dir, p.env)
	t.Cleanup(func() { sp.shutdown(t) })

	proxyRoot := filepath.Join(p.beadsDir, "dolt")
	id := requireServeRecoversAfterProxyKills(t, sp, proxyRoot, "srvkill")
	// The replacement is spawned from the provider's own open options, so it
	// keeps the never-idle policy that server-mode serve depends on.
	assertProxyChildNeverIdles(t, proxyRoot)

	if out := p.run(t, bd, "list"); !strings.Contains(out, id) {
		t.Errorf("bd list does not show %s, written through serve after the proxy was killed:\n%s", id, out)
	}
}

// proxiedKillIdleTimeout is the proxied twin's workspace idle timeout: long
// enough that the proxy does not idle out during the test, and unlike the
// built-in default, so the replacement's own flag shows it was started under
// the workspace's policy.
const proxiedKillIdleTimeout = 47 * time.Second

// TestProxiedServerServeRecoversAfterProxyKilled is the proxied-server twin:
// the workspace proxy fronts the shared external server under a finite idle
// timeout, and is killed while serve's pool is still connected to it.
func TestProxiedServerServeRecoversAfterProxyKilled(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newSharedProxiedProject(t, bd, "prxkill",
		"--proxied-server-idle-timeout", proxiedKillIdleTimeout.String())

	sp := startServe(t, bd, p.dir, bdProxiedEnv(p.dir))
	t.Cleanup(func() { sp.shutdown(t) })

	id := requireServeRecoversAfterProxyKills(t, sp, p.proxyRoot, "prxkill")
	pid := readProxyPID(t, p.proxyRoot)
	if got, want := proxyChildFlag(t, pid, "--idle-timeout"), proxiedKillIdleTimeout.String(); got != want {
		t.Errorf("replacement proxy --idle-timeout = %q, want the workspace's %q", got, want)
	}
	if shown := bdProxiedShow(t, bd, p.dir, id); shown.ID != id {
		t.Errorf("bd show %s = %q, want the issue written through serve after the proxy was killed", id, shown.ID)
	}
}

// proxyKillBurst is how many reads run at once to open several pooled
// connections before a kill, and to read again after it; it stays under
// serve's in-flight and pool caps.
const proxyKillBurst = 6

// requireServeRecoversAfterProxyKills kills serve's proxy twice, each time
// while serve holds at least two connections to it. After each kill /healthz
// stays 200, a read answers 200 within 60s (an interim 503 db_unavailable with
// Retry-After is allowed), a new proxy has replaced the killed one, and a burst
// of reads answers 200: connections the pool still holds to the killed proxy
// do not fail later requests. A create through serve then lands; its id is
// returned for the caller to read back through the CLI.
func requireServeRecoversAfterProxyKills(t *testing.T, sp *serveProcess, proxyRoot, prefix string) string {
	t.Helper()

	for round := 1; round <= 2; round++ {
		requireConnectionsToProxy(t, sp, proxyRoot, 2)
		killed := killProxyChild(t, proxyRoot)
		requireHealthzStays200(t, sp)
		what := fmt.Sprintf("kill %d of the proxy (pid %d)", round, killed)
		requireReadRecovers(t, sp, what)

		replacement := readProxyPID(t, proxyRoot)
		if replacement == killed {
			t.Fatalf("after %s the proxy pid record still names the killed process", what)
		}
		if !processRunning(replacement) {
			t.Fatalf("after %s the proxy pid record names pid %d, which is not running", what, replacement)
		}
		requireReadBurst(t, sp, "after "+what)
	}

	id := prefix + "-afterkill"
	status, body := sp.createIssue(t, `{"actor":"http-agent","id":"`+id+`","title":"written after the proxy was killed","issue_type":"task"}`)
	if status != http.StatusOK {
		t.Fatalf("create after the proxy was killed: status = %d, want 200: %v\nstderr:\n%s", status, body, sp.stderr.String())
	}
	return id
}

// requireConnectionsToProxy runs read bursts until serve holds at least want
// established TCP connections to the proxy's port, so the kill that follows
// lands on several pooled connections. Whether a burst's reads overlap is up
// to the scheduler, so it tries a few bursts before failing.
func requireConnectionsToProxy(t *testing.T, sp *serveProcess, proxyRoot string, want int) {
	t.Helper()

	rec, err := pidfile.Read(proxyRoot, proxy.PIDFileName)
	if err != nil || rec == nil {
		t.Fatalf("read %s in %s: record=%v err=%v", proxy.PIDFileName, proxyRoot, rec, err)
	}
	got := 0
	for range 5 {
		requireReadBurst(t, sp, "before a kill")
		got = establishedConnsTo(t, sp.cmd.Process.Pid, rec.Port)
		if got >= want {
			return
		}
	}
	t.Fatalf("serve holds %d connections to the proxy on port %d after 5 read bursts, want at least %d", got, rec.Port, want)
}

// requireReadBurst runs proxyKillBurst reads at once and requires every one to
// answer 200. A read that opens a new connection looks the proxy up, and that
// lookup's identity probe has a short timeout, so a read answered 503
// db_unavailable is retried once before it counts as a failure.
func requireReadBurst(t *testing.T, sp *serveProcess, when string) {
	t.Helper()

	statuses := make([]int, proxyKillBurst)
	errs := make([]error, proxyKillBurst)
	var wg sync.WaitGroup
	for i := range proxyKillBurst {
		wg.Go(func() {
			statuses[i], errs[i] = readyStatus(sp)
			if errs[i] == nil && statuses[i] == http.StatusServiceUnavailable {
				statuses[i], errs[i] = readyStatus(sp)
			}
		})
	}
	wg.Wait()

	for i := range proxyKillBurst {
		if errs[i] != nil {
			t.Fatalf("read %d of a burst %s: %v\nstderr:\n%s", i, when, errs[i], sp.stderr.String())
		}
		if statuses[i] != http.StatusOK {
			t.Fatalf("read %d of a burst %s: status = %d, want 200\nstderr:\n%s", i, when, statuses[i], sp.stderr.String())
		}
	}
}

// readyStatus runs one database-backed read and returns its status. A 503
// whose code is not db_unavailable is returned as an error.
func readyStatus(sp *serveProcess) (int, error) {
	resp, err := sp.client.Get(sp.url("/v0/beads/ready?limit=1"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode == http.StatusServiceUnavailable && !strings.Contains(string(body), `"db_unavailable"`) {
		return 0, fmt.Errorf("503 without code db_unavailable: %s", body)
	}
	return resp.StatusCode, nil
}

// establishedConnsTo counts pid's established TCP connections whose remote
// port is port, by matching the socket inodes in /proc/<pid>/fd against the
// process's /proc/<pid>/net/tcp and tcp6 tables.
func establishedConnsTo(t *testing.T, pid, port int) int {
	t.Helper()

	fdDir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		t.Fatalf("list %s: %v", fdDir, err)
	}
	inodes := map[string]bool{}
	for _, e := range entries {
		link, err := os.Readlink(filepath.Join(fdDir, e.Name()))
		if err != nil {
			continue
		}
		if inode, ok := strings.CutPrefix(link, "socket:["); ok {
			inodes[strings.TrimSuffix(inode, "]")] = true
		}
	}

	wantPort := fmt.Sprintf("%04X", port)
	count := 0
	for _, table := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "net", table))
		if err != nil {
			continue
		}
		lines := strings.Split(string(data), "\n")
		for _, line := range lines[1:] {
			// sl local_address rem_address st tx:rx tr:when retrnsmt uid timeout inode
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "01" || !inodes[f[9]] {
				continue
			}
			if _, remPort, ok := strings.Cut(f[2], ":"); ok && remPort == wantPort {
				count++
			}
		}
	}
	return count
}

// killProxyChild sends SIGKILL to the proxy named in proxyRoot's pid record,
// after checking the pid is that workspace's proxy, and waits until it is no
// longer running. It returns the killed pid.
func killProxyChild(t *testing.T, proxyRoot string) int {
	t.Helper()

	pid := readProxyPID(t, proxyRoot)
	if root := proxyChildFlag(t, pid, "--root"); root != proxyRoot {
		t.Fatalf("pid %d from the proxy record is not this workspace's proxy: --root = %q, want %q", pid, root, proxyRoot)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL proxy pid %d: %v", pid, err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for processRunning(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("proxy pid %d still running 10s after SIGKILL", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return pid
}

// readProxyPID returns the pid in proxyRoot's proxy pid record, which must exist.
func readProxyPID(t *testing.T, proxyRoot string) int {
	t.Helper()

	rec, err := pidfile.Read(proxyRoot, proxy.PIDFileName)
	if err != nil || rec == nil {
		t.Fatalf("read %s in %s: record=%v err=%v", proxy.PIDFileName, proxyRoot, rec, err)
	}
	return rec.Pid
}

// proxyChildFlag returns the value of flag on pid's command line, which must
// be a `bd db-proxy-child` process.
func proxyChildFlag(t *testing.T, pid int, flag string) string {
	t.Helper()

	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		t.Fatalf("read the command line of pid %d: %v", pid, err)
	}
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	if len(args) < 2 || args[1] != "db-proxy-child" {
		t.Fatalf("pid %d is not a bd db-proxy-child process: argv %q", pid, args)
	}
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1]
		}
	}
	t.Fatalf("pid %d has no %s flag: argv %q", pid, flag, args)
	return ""
}

// processRunning reports whether pid is a running process. Unlike
// processAlive, it counts a zombie as gone: a killed proxy whose parent has
// not reaped it yet serves nothing.
func processRunning(pid int) bool {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	// The state field follows the parenthesized command name, which can
	// itself contain spaces or parentheses.
	rest := string(stat)
	if i := strings.LastIndexByte(rest, ')'); i >= 0 {
		rest = rest[i+1:]
	}
	fields := strings.Fields(rest)
	return len(fields) > 0 && fields[0] != "Z" && fields[0] != "X"
}

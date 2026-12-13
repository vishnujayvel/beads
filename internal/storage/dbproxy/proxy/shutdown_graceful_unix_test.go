//go:build !windows

package proxy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/procid"
	"github.com/steveyegge/beads/internal/storage/dbproxy/pidfile"
	"github.com/steveyegge/beads/internal/storage/dbproxy/server"
	"github.com/steveyegge/beads/internal/storage/dbproxy/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each script gets its marker path as $0. It writes "$0.ready" once its
// SIGTERM disposition is in place, so the test never signals it earlier.
const (
	exitOnTermScript = `trap 'echo term > "$0"; exit 0' TERM; : > "$0.ready"; while :; do sleep 0.05; done`
	ignoreTermScript = `trap 'echo term > "$0"' TERM; : > "$0.ready"; while :; do sleep 0.05; done`
)

type shellHelper struct {
	helperProcess
	marker string
	state  <-chan *os.ProcessState
}

func startShellHelper(t *testing.T, script string) shellHelper {
	t.Helper()
	marker := filepath.Join(t.TempDir(), "term")
	cmd := exec.Command("sh", "-c", script, marker)
	require.NoError(t, cmd.Start())
	token, err := procid.Capture(cmd.Process.Pid)
	require.NoError(t, err)
	done := make(chan error, 1)
	state := make(chan *os.ProcessState, 1)
	go func() {
		_ = cmd.Wait()
		state <- cmd.ProcessState
		close(done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
	})
	require.Eventually(t, func() bool {
		_, statErr := os.Stat(marker + ".ready")
		return statErr == nil
	}, 5*time.Second, 10*time.Millisecond, "helper never installed its SIGTERM trap")
	return shellHelper{
		helperProcess: helperProcess{cmd: cmd, token: token, done: done},
		marker:        marker,
		state:         state,
	}
}

// exitState waits for the helper and reports whether it got SIGTERM and
// which signal, if any, ended it.
func (h shellHelper) exitState(t *testing.T) (sawTerm bool, killedBy syscall.Signal) {
	t.Helper()
	var st *os.ProcessState
	select {
	case st = <-h.state:
	case <-time.After(5 * time.Second):
		t.Fatalf("helper pid %d did not exit", h.cmd.Process.Pid)
	}
	data, err := os.ReadFile(h.marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
	ws, ok := st.Sys().(syscall.WaitStatus)
	require.True(t, ok)
	if ws.Signaled() {
		killedBy = ws.Signal()
	}
	return string(data) == "term\n", killedBy
}

// holdLockUntilExit takes lockName for the helper, the way a live proxy or
// backend holds its lock, and releases it when the helper exits.
func holdLockUntilExit(t *testing.T, root, lockName string, h shellHelper) {
	t.Helper()
	lock, err := util.TryLock(filepath.Join(root, lockName))
	require.NoError(t, err)
	released := make(chan struct{})
	go func() {
		<-h.done
		lock.Unlock()
		close(released)
	}()
	t.Cleanup(func() { <-released })
}

func shortenGracePeriod(t *testing.T, d time.Duration) {
	t.Helper()
	old := shutdownGracePeriod
	shutdownGracePeriod = d
	t.Cleanup(func() { shutdownGracePeriod = old })
}

// GH#6721: bd dolt stop must give the proxy and its backend a SIGTERM to shut
// down cleanly, and send SIGKILL only to a process that outlives the grace
// period.
func TestShutdownSendsSIGTERMBeforeSIGKILL(t *testing.T) {
	cases := []struct {
		name     string
		lockName string
		pidName  string
		kind     string
		holdLock bool
	}{
		{"proxy holding proxy.lock", LockFileName, PIDFileName, pidfile.KindProxy, true},
		{"orphaned backend with a free lock", server.LockFileName, server.PIDFileName, pidfile.KindDoltBackend, false},
	}
	for _, tc := range cases {
		t.Run(tc.name+"/exits on SIGTERM", func(t *testing.T) {
			root := t.TempDir()
			helper := startShellHelper(t, exitOnTermScript)
			require.NoError(t, pidfile.Write(root, tc.pidName, v2Record(t, root, tc.kind, helper.helperProcess)))
			if tc.holdLock {
				holdLockUntilExit(t, root, tc.lockName, helper)
			}

			start := time.Now()
			require.NoError(t, Shutdown(root))
			sawTerm, killedBy := helper.exitState(t)
			assert.True(t, sawTerm, "helper never got SIGTERM")
			assert.Zero(t, killedBy, "helper should exit on its own, not by signal %v", killedBy)
			assert.Less(t, time.Since(start), shutdownGracePeriod, "a process that exits on SIGTERM must not wait out the grace period")
			assert.NoFileExists(t, pidfile.Path(root, tc.pidName))
		})

		t.Run(tc.name+"/ignores SIGTERM", func(t *testing.T) {
			shortenGracePeriod(t, time.Second)
			root := t.TempDir()
			helper := startShellHelper(t, ignoreTermScript)
			require.NoError(t, pidfile.Write(root, tc.pidName, v2Record(t, root, tc.kind, helper.helperProcess)))
			if tc.holdLock {
				holdLockUntilExit(t, root, tc.lockName, helper)
			}

			start := time.Now()
			require.NoError(t, Shutdown(root))
			sawTerm, killedBy := helper.exitState(t)
			assert.True(t, sawTerm, "helper never got SIGTERM")
			assert.Equal(t, syscall.SIGKILL, killedBy)
			assert.GreaterOrEqual(t, time.Since(start), shutdownGracePeriod, "SIGKILL must wait for the grace period")
			assert.NoFileExists(t, pidfile.Path(root, tc.pidName))
		})
	}
}

type gcCountingServer struct {
	*server.TestDatabaseServerImpl
	stopsWithGC    atomic.Int32
	stopsWithoutGC atomic.Int32
	// stopEntered, when set, is closed as Stop starts; Stop then holds until
	// its ctx is done and records why in stopCtxErr.
	stopEntered chan struct{}
	stopCtxErr  error
}

func (s *gcCountingServer) Stop(ctx context.Context) error {
	s.stopsWithGC.Add(1)
	if s.stopEntered != nil {
		close(s.stopEntered)
		<-ctx.Done()
		s.stopCtxErr = ctx.Err()
	}
	return s.TestDatabaseServerImpl.Stop(ctx)
}

func (s *gcCountingServer) StopWithoutGC(ctx context.Context) error {
	s.stopsWithoutGC.Add(1)
	return s.TestDatabaseServerImpl.Stop(ctx)
}

func startSignaledProxy(t *testing.T, backend server.DatabaseServer, idle time.Duration) (*proxyServer, <-chan error) {
	t.Helper()
	root := t.TempDir()
	baseline, err := readStopEpoch(root)
	require.NoError(t, err)
	p := NewProxyServer(ProxyOpts{RootDir: root, Port: 0, Server: backend, StopEpoch: baseline, IdleTimeout: idle})
	p.signals = make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- p.ListenAndServe(context.Background()) }()
	require.Eventually(t, func() bool {
		pf, readErr := pidfile.Read(root, PIDFileName)
		return readErr == nil && pf != nil
	}, 10*time.Second, 10*time.Millisecond, "proxy never published proxy.pid")
	return p, done
}

func waitServe(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("ListenAndServe did not return")
		return nil
	}
}

// A signaled proxy (bd dolt stop) stops its backend without the shutdown GC,
// which can outlast Shutdown's grace period.
func TestListenAndServeSignalStopsBackendWithoutGC(t *testing.T) {
	gs := &gcCountingServer{TestDatabaseServerImpl: server.New()}
	p, done := startSignaledProxy(t, gs, 0)

	p.signals <- syscall.SIGTERM
	require.NoError(t, waitServe(t, done))
	assert.Equal(t, int32(1), gs.stopsWithoutGC.Load())
	assert.Equal(t, int32(0), gs.stopsWithGC.Load())
}

// A signal that arrives while an idle exit is already stopping the backend
// cuts that stop's GC short instead of being dropped.
func TestListenAndServeSignalDuringIdleStopCancelsGC(t *testing.T) {
	gs := &gcCountingServer{TestDatabaseServerImpl: server.New(), stopEntered: make(chan struct{})}
	p, done := startSignaledProxy(t, gs, 500*time.Millisecond)

	select {
	case <-gs.stopEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("idle exit never stopped the backend")
	}
	p.signals <- syscall.SIGTERM
	require.NoError(t, waitServe(t, done))
	assert.ErrorIs(t, gs.stopCtxErr, context.Canceled)
	assert.Equal(t, int32(1), gs.stopsWithGC.Load())
}

// A backend with no GC-free stop gets its plain Stop.
func TestStopBackendWithoutGCBoundedFallsBackToStop(t *testing.T) {
	plain := server.New()
	require.NoError(t, stopBackendWithoutGCBounded(plain))
	assert.Equal(t, int64(1), plain.Snapshot().StopCalls)
}

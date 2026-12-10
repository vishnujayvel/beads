package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeAged(t *testing.T, path string, size int, mtime time.Time) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, make([]byte, size), 0o600))
	require.NoError(t, os.Chtimes(path, mtime, mtime))
}

func TestSweepStaleTmpFilesRemovesOnlyRegularFilesOlderThanCutoff(t *testing.T) {
	dir := t.TempDir()
	cutoff := time.Now()
	old := cutoff.Add(-time.Hour)
	writeAged(t, filepath.Join(dir, "nbs-spool-1"), 100, old)
	writeAged(t, filepath.Join(dir, "buffered_file_byte_sink_2"), 23, old)
	writeAged(t, filepath.Join(dir, "nbs-spool-new"), 7, cutoff.Add(time.Second))
	sub := filepath.Join(dir, "subdir")
	require.NoError(t, os.Mkdir(sub, 0o755))
	writeAged(t, filepath.Join(sub, "nbs-spool-nested"), 5, old)
	require.NoError(t, os.Chtimes(sub, old, old))
	target := filepath.Join(t.TempDir(), "outside")
	writeAged(t, target, 9, old)
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Symlink(target, filepath.Join(dir, "nbs-spool-link")))
	}

	res, err := sweepStaleTmpFiles(dir, cutoff)
	require.NoError(t, err)
	assert.Equal(t, tmpSweepResult{Files: 2, Bytes: 123}, res)

	assert.NoFileExists(t, filepath.Join(dir, "nbs-spool-1"))
	assert.NoFileExists(t, filepath.Join(dir, "buffered_file_byte_sink_2"))
	assert.FileExists(t, filepath.Join(dir, "nbs-spool-new"), "a file newer than the cutoff may belong to a live server")
	assert.FileExists(t, filepath.Join(sub, "nbs-spool-nested"), "the sweep does not recurse")
	assert.DirExists(t, sub)
	assert.FileExists(t, target, "a symlink's target is never touched")
	if runtime.GOOS != "windows" {
		_, err := os.Lstat(filepath.Join(dir, "nbs-spool-link"))
		assert.NoError(t, err, "symlinks are kept")
	}
}

func TestSweepStaleTmpFilesMissingDirIsNoop(t *testing.T) {
	res, err := sweepStaleTmpFiles(filepath.Join(t.TempDir(), "absent"), time.Now())
	require.NoError(t, err)
	assert.Equal(t, tmpSweepResult{}, res)
}

// TestDoltServerStartSweepsStaleTmpBeforeSpawn covers GH#8661: Start removes
// the temp files a stopped or crashed server left in <data_dir>/.dolt/tmp and
// records a receipt in the server log.
func TestDoltServerStartSweepsStaleTmpBeforeSpawn(t *testing.T) {
	s, rootDir := newFakeDoltServer(t, "ready", freeTestPort(t))
	tmp := filepath.Join(rootDir, ".dolt", "tmp")
	require.NoError(t, os.MkdirAll(tmp, 0o755))
	old := time.Now().Add(-time.Hour)
	writeAged(t, filepath.Join(tmp, "nbs-spool-a"), 40, old)
	writeAged(t, filepath.Join(tmp, "nbs-spool-b"), 2, old)

	require.NoError(t, s.Start(context.Background()))

	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	assert.Empty(t, entries)
	logBody, err := os.ReadFile(s.logFile.Name())
	require.NoError(t, err)
	log := string(logBody)
	receipt := strings.Index(log, fmt.Sprintf("bd: removed 2 stale temp files (42 bytes) from %s before start", tmp))
	require.GreaterOrEqual(t, receipt, 0, "server log:\n%s", log)
	ready := strings.Index(log, "Server ready")
	require.GreaterOrEqual(t, ready, 0, "server log:\n%s", log)
	assert.Less(t, receipt, ready, "the sweep must finish before dolt is spawned")
}

func TestDoltServerStartSweepsConfiguredRelativeDataDir(t *testing.T) {
	s, rootDir := newFakeDoltServer(t, "ready", freeTestPort(t))
	cfg := fmt.Sprintf("data_dir: data\nlog_level: info\nlistener:\n  host: 127.0.0.1\n  port: %d\n", s.config.Port())
	require.NoError(t, os.WriteFile(s.configPath, []byte(cfg), 0o600))
	rootTmp := filepath.Join(rootDir, ".dolt", "tmp")
	dataTmp := filepath.Join(rootDir, "data", ".dolt", "tmp")
	require.NoError(t, os.MkdirAll(rootTmp, 0o755))
	require.NoError(t, os.MkdirAll(dataTmp, 0o755))
	old := time.Now().Add(-time.Hour)
	writeAged(t, filepath.Join(rootTmp, "nbs-spool-root"), 1, old)
	writeAged(t, filepath.Join(dataTmp, "nbs-spool-data"), 1, old)

	require.NoError(t, s.Start(context.Background()))

	assert.NoFileExists(t, filepath.Join(dataTmp, "nbs-spool-data"))
	assert.FileExists(t, filepath.Join(rootTmp, "nbs-spool-root"), "only the data_dir dolt serves is swept")
}

func TestDoltServerStartSweepsDotDataDir(t *testing.T) {
	s, rootDir := newFakeDoltServer(t, "ready", freeTestPort(t))
	cfg := fmt.Sprintf("data_dir: .\nlog_level: info\nlistener:\n  host: 127.0.0.1\n  port: %d\n", s.config.Port())
	require.NoError(t, os.WriteFile(s.configPath, []byte(cfg), 0o600))
	tmp := filepath.Join(rootDir, ".dolt", "tmp")
	require.NoError(t, os.MkdirAll(tmp, 0o755))
	writeAged(t, filepath.Join(tmp, "nbs-spool-x"), 1, time.Now().Add(-time.Hour))

	require.NoError(t, s.Start(context.Background()))

	assert.NoFileExists(t, filepath.Join(tmp, "nbs-spool-x"))
}

// A data_dir outside rootDir is not covered by LockFileName, so another
// server may be using it.
func TestDoltServerStartLeavesDataDirOutsideRootAlone(t *testing.T) {
	s, _ := newFakeDoltServer(t, "ready", freeTestPort(t))
	outside := t.TempDir()
	cfg := fmt.Sprintf("data_dir: %q\nlog_level: info\nlistener:\n  host: 127.0.0.1\n  port: %d\n", outside, s.config.Port())
	require.NoError(t, os.WriteFile(s.configPath, []byte(cfg), 0o600))
	tmp := filepath.Join(outside, ".dolt", "tmp")
	require.NoError(t, os.MkdirAll(tmp, 0o755))
	writeAged(t, filepath.Join(tmp, "nbs-spool-other"), 1, time.Now().Add(-time.Hour))

	require.NoError(t, s.Start(context.Background()))

	assert.FileExists(t, filepath.Join(tmp, "nbs-spool-other"))
	logBody, err := os.ReadFile(s.logFile.Name())
	require.NoError(t, err)
	assert.Contains(t, string(logBody), "bd: not sweeping "+tmp)
}

func TestWithinDir(t *testing.T) {
	root := t.TempDir()
	assert.True(t, withinDir(root, root))
	assert.True(t, withinDir(root, filepath.Join(root, "a", ".dolt", "tmp")))
	assert.False(t, withinDir(root, filepath.Join(root, "..", "elsewhere")))
	assert.False(t, withinDir(root, t.TempDir()))
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		link := filepath.Join(root, "link")
		require.NoError(t, os.Symlink(outside, link))
		assert.False(t, withinDir(root, filepath.Join(link, ".dolt", "tmp")), "a symlink out of the root is outside it")
	}
}

func TestDoltServerStartWithoutStaleTmpLogsNothing(t *testing.T) {
	s, _ := newFakeDoltServer(t, "ready", freeTestPort(t))
	require.NoError(t, s.Start(context.Background()))
	logBody, err := os.ReadFile(s.logFile.Name())
	require.NoError(t, err)
	assert.NotContains(t, string(logBody), "stale temp files")
}

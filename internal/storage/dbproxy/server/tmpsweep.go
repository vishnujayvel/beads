package server

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// tmpSweepResult counts what sweepStaleTmpFiles removed and what it could not.
type tmpSweepResult struct {
	Files  int
	Bytes  int64
	Failed int
}

// doltTmpDir is the .dolt/tmp directory dolt sql-server uses for movable
// temp files (nbs-spool-*, among others) when files cannot be moved from
// TMPDIR into the data directory. Dolt resolves a relative data_dir against
// its working directory, which Start sets to rootDir.
func (s *DoltServer) doltTmpDir() string {
	dataDir := s.config.DataDir()
	if !filepath.IsAbs(dataDir) {
		dataDir = filepath.Join(s.rootDir, dataDir)
	}
	return filepath.Join(dataDir, ".dolt", "tmp")
}

// sweepStaleTmp removes temp files an earlier dolt sql-server left in the data
// directory's .dolt/tmp and logs a one-line receipt (GH#8661). Start calls it
// holding LockFileName and before spawning dolt; the spawning proxy reaps any
// orphan backend first, so no server of this root is running. That lock only
// covers rootDir, so a data_dir outside it is never swept. A failure here
// never stops the start.
func (s *DoltServer) sweepStaleTmp(now time.Time) {
	dir := s.doltTmpDir()
	if !withinDir(s.rootDir, dir) {
		s.logSweep(fmt.Sprintf("bd: not sweeping %s: it is outside %s", dir, s.rootDir))
		return
	}
	res, err := sweepStaleTmpFiles(dir, now)
	if res.Files == 0 && res.Failed == 0 && err == nil {
		return
	}
	line := fmt.Sprintf("bd: removed %d stale temp files (%d bytes) from %s before start", res.Files, res.Bytes, dir)
	if res.Failed > 0 {
		line += fmt.Sprintf("; %d could not be removed", res.Failed)
	}
	if err != nil {
		line += fmt.Sprintf("; sweep stopped: %v", err)
	}
	s.logSweep(line)
}

func (s *DoltServer) logSweep(line string) {
	if s.logFile == nil {
		return
	}
	_, _ = fmt.Fprintf(s.logFile, "%s %s\n", time.Now().Format(time.RFC3339), line)
}

// withinDir reports whether path is root or lies under it once both are
// resolved through symlinks. A path that does not exist yet is judged by
// its nearest existing ancestor.
func withinDir(root, path string) bool {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	p := resolveExisting(filepath.Clean(path))
	rel, err := filepath.Rel(r, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolveExisting resolves symlinks in the longest existing prefix of path
// and appends the rest unchanged.
func resolveExisting(path string) string {
	rest := ""
	for p := path; ; p = filepath.Dir(p) {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		if filepath.Dir(p) == p {
			return path
		}
		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// sweepStaleTmpFiles removes the regular files directly in dir whose mtime is
// before cutoff. Directories, symlinks and newer files are kept. A missing
// dir is not an error.
func sweepStaleTmpFiles(dir string, cutoff time.Time) (tmpSweepResult, error) {
	var res tmpSweepResult
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return res, nil
	}
	if err != nil {
		return res, err
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		size, err := removeIfOlder(filepath.Join(dir, e.Name()), e, cutoff)
		switch {
		case err == nil && size >= 0:
			res.Files++
			res.Bytes += size
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			res.Failed++
		}
	}
	return res, nil
}

// removeIfOlder removes path when its mtime is before cutoff and returns its
// size, or -1 when it is newer and kept.
func removeIfOlder(path string, e fs.DirEntry, cutoff time.Time) (int64, error) {
	info, err := e.Info()
	if err != nil {
		return 0, err
	}
	if !info.ModTime().Before(cutoff) {
		return -1, nil
	}
	if err := os.Remove(path); err != nil {
		return 0, err
	}
	return info.Size(), nil
}

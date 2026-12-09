package dolt

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/steveyegge/beads/internal/configfile"
	"github.com/steveyegge/beads/internal/doltserver"
	"github.com/steveyegge/beads/internal/githooksenv"
	"github.com/steveyegge/beads/internal/gittraceenv"
	"github.com/steveyegge/beads/internal/remotecache"
	"github.com/steveyegge/beads/internal/storage/doltutil"
)

// BootstrapFromRemote clones a Dolt database from a remote URL.
// This is used when no local .beads/dolt/ exists but config.yaml has
// sync.remote configured, enabling cold-start from any Dolt-compatible
// remote (git, DoltHub, S3, GCS, file, etc.).
//
// dolt clone creates <target>/.dolt/ directly (no database subdirectory),
// but the embedded driver expects <doltDir>/<database>/.dolt/. To reconcile,
// we clone into <doltDir>/<database>/ so the embedded driver finds it.
// Uses the default database name ("beads"). Prefer BootstrapFromRemoteWithDB
// when a configured database name is available.
//
// Returns true if the clone was performed, false if skipped (dolt dir already exists).
func BootstrapFromRemote(ctx context.Context, doltDir, remoteURL string) (bool, error) {
	return BootstrapFromRemoteWithDB(ctx, doltDir, remoteURL, configfile.DefaultDoltDatabase)
}

// BootstrapFromGitRemote is deprecated. Use BootstrapFromRemote instead.
func BootstrapFromGitRemote(ctx context.Context, doltDir, gitRemoteURL string) (bool, error) {
	return BootstrapFromRemote(ctx, doltDir, gitRemoteURL)
}

// BootstrapFromRemoteWithDB is like BootstrapFromRemote but allows
// specifying the database name (used by the embedded driver for the
// subdirectory structure). The database parameter must not be empty;
// callers should use cfg.GetDoltDatabase() which applies the fallback chain
// (env var → config → default).
func BootstrapFromRemoteWithDB(ctx context.Context, doltDir, remoteURL, database string) (bool, error) {
	return BootstrapFromRemoteWithDBRef(ctx, doltDir, remoteURL, database, "")
}

// BootstrapFromRemoteWithDBRef is BootstrapFromRemoteWithDB for a git-backed
// remote whose Dolt data lives on the git ref ref (`dolt clone --ref`). An
// empty ref is Dolt's default, refs/dolt/data.
func BootstrapFromRemoteWithDBRef(ctx context.Context, doltDir, remoteURL, database, ref string) (bool, error) {
	// The ref is checked before the already-exists early return so the same
	// --ref argument is accepted or refused the same way on every host, rather
	// than surfacing a typo only on a machine that has not bootstrapped yet.
	// The URL and database checks keep their existing position below it.
	if err := doltutil.ValidateGitDataRefArg(strings.TrimSpace(ref)); err != nil {
		return false, fmt.Errorf("invalid git data ref: %w", err)
	}

	// Skip if Dolt database already exists
	if doltExists(doltDir) {
		return false, nil
	}

	if err := remotecache.ValidateRemoteURL(remoteURL); err != nil {
		return false, fmt.Errorf("invalid remote URL: %w", err)
	}

	if err := ValidateDatabaseName(database); err != nil {
		return false, fmt.Errorf("invalid database name %q (use cfg.GetDoltDatabase() to resolve the configured name): %w", database, err)
	}

	// Verify dolt CLI is available
	doltBin, err := exec.LookPath("dolt")
	if err != nil {
		return false, fmt.Errorf("dolt CLI not found (required for remote bootstrap): %w", err)
	}
	// Refuse a dolt CLI older than bd's minimum before it writes the clone.
	// bd clones with the CLI for a workspace whose server it starts on that
	// same binary, which Start refuses (doltserver.RequireDoltBinaryVersion),
	// so the clone would be left where no command opens it.
	if err := doltserver.RequireDoltBinaryVersion(doltBin); err != nil {
		return false, err
	}

	// Create the parent dolt directory
	if err := os.MkdirAll(doltDir, 0o750); err != nil {
		return false, fmt.Errorf("failed to create dolt directory: %w", err)
	}

	// Clone into <doltDir>/<database>/ so the embedded driver can find it.
	// `dolt clone <url> <target>` creates <target>/.dolt/ directly.
	cloneTarget := filepath.Join(doltDir, database)
	// Record whether the target already existed before this clone attempt.
	// If it did, the failed-clone cleanup below must never touch it: it
	// wasn't created by us, so it could be a pre-existing Dolt repo (e.g.
	// from an earlier bootstrap that a stale/empty doltExists() check
	// missed) that we must not delete.
	targetPreExisted := pathExists(cloneTarget)
	cmd := bootstrapCloneCmd(ctx, remoteURL, cloneTarget, ref)
	if output, err := cmd.CombinedOutput(); err != nil {
		if targetPreExisted {
			return false, fmt.Errorf("dolt clone failed: %w\nOutput: %s\nClone target %q already existed before this attempt; left untouched to avoid deleting a pre-existing Dolt repo", err, output, cloneTarget)
		}
		cleaned, cleanupErr := removeFailedCloneTargetWithRetry(cloneTarget)
		return false, formatFailedCloneTargetError(err, output, cloneTarget, cleaned, cleanupErr)
	}

	fmt.Fprintf(os.Stderr, "Bootstrapped from remote: %s\n", remoteURL)
	return true, nil
}

// bootstrapCloneCmd builds the `dolt clone` for remote bootstrap. It does not
// route through prepareDoltCLITransferCommand, so it applies the remote env
// guards itself (see internal/gittraceenv and internal/githooksenv).
func bootstrapCloneCmd(ctx context.Context, remoteURL, cloneTarget, ref string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "dolt", doltCloneArgs(remoteURL, cloneTarget, ref)...) // #nosec G204 -- validated remote URL; the ref is an option value, taken verbatim by dolt's argparser and checked by doltutil.ValidateGitDataRefArg
	cmd.Env = githooksenv.DisabledEnv(gittraceenv.ScrubEnv(os.Environ()))
	return cmd
}

var failedCloneCleanupRetryDelays = []time.Duration{
	50 * time.Millisecond,
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
}

func removeFailedCloneTargetWithRetry(path string) (bool, error) {
	info, err := os.Lstat(filepath.Join(path, ".dolt"))
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}

	for attempt := 0; ; attempt++ {
		err := os.RemoveAll(path)
		if err == nil || os.IsNotExist(err) {
			return true, nil
		}
		if attempt >= len(failedCloneCleanupRetryDelays) {
			return true, err
		}
		time.Sleep(failedCloneCleanupRetryDelays[attempt])
	}
}

func formatFailedCloneTargetError(cloneErr error, output []byte, cloneTarget string, cleaned bool, cleanupErr error) error {
	if cleanupErr == nil && cleaned {
		return fmt.Errorf("dolt clone failed: %w\nOutput: %s\nCleaned up failed clone target %q; fix the clone error above and retry `bd bootstrap`", cloneErr, output, cloneTarget)
	}
	if cleanupErr == nil {
		return fmt.Errorf("dolt clone failed: %w\nOutput: %s", cloneErr, output)
	}
	if !cleaned {
		return fmt.Errorf("dolt clone failed: %w\nOutput: %s\nCould not inspect failed clone target %q before cleanup: %v\nOn Windows this usually means a dolt or bd process, or antivirus scanner, still has a file handle open under `.dolt/noms/LOCK`. Stop stuck dolt/bd processes, wait a moment, delete the directory manually if it remains, then retry `bd bootstrap`", cloneErr, output, cloneTarget, cleanupErr)
	}
	return fmt.Errorf("dolt clone failed: %w\nOutput: %s\nCould not clean up failed clone target %q after retrying: %v\nOn Windows this usually means a dolt or bd process, or antivirus scanner, still has a file handle open under `.dolt/noms/LOCK`. Stop stuck dolt/bd processes, wait a moment, delete the directory manually if it remains, then retry `bd bootstrap`", cloneErr, output, cloneTarget, cleanupErr)
}

// doltCloneArgs builds the `dolt clone` argv. A non-empty ref adds --ref so
// the clone reads a git-backed remote's Dolt data from that git ref instead
// of the default refs/dolt/data.
func doltCloneArgs(remoteURL, target, ref string) []string {
	args := []string{"clone"}
	if user := os.Getenv("DOLT_REMOTE_USER"); user != "" {
		args = append(args, "--user", user)
	}
	if ref = strings.TrimSpace(ref); ref != "" {
		args = append(args, "--ref", ref)
	}
	return append(args, remoteURL, target)
}

// BootstrapFromGitRemoteWithDB is deprecated. Use BootstrapFromRemoteWithDB instead.
func BootstrapFromGitRemoteWithDB(ctx context.Context, doltDir, gitRemoteURL, database string) (bool, error) {
	return BootstrapFromRemoteWithDB(ctx, doltDir, gitRemoteURL, database)
}

// pathExists reports whether path exists (of any type), without following
// symlinks. Used to detect whether a clone target pre-existed before a
// clone attempt, so failed-clone cleanup never deletes something it didn't
// create.
func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// doltExists checks if a Dolt database directory exists
func doltExists(doltPath string) bool {
	// The embedded Dolt driver creates the database in a subdirectory
	// named after the database (default: "beads"), with .dolt inside that.
	// So we check for any subdirectory containing a .dolt directory.
	entries, err := os.ReadDir(doltPath)
	if err != nil {
		return false
	}

	for _, entry := range entries {
		// Use os.Stat to follow symlinks - entry.IsDir() returns false for symlinks
		fullPath := filepath.Join(doltPath, entry.Name())
		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}
		if info.IsDir() {
			doltDir := filepath.Join(fullPath, ".dolt")
			if doltInfo, err := os.Stat(doltDir); err == nil && doltInfo.IsDir() {
				return true
			}
		}
	}
	return false
}

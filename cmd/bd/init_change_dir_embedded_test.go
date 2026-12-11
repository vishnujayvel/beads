//go:build cgo

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/configfile"
	"github.com/steveyegge/beads/internal/testutil"
	"github.com/stretchr/testify/require"
)

// changeDirInitFixture is a caller directory and an initialized workspace
// "ws" whose git repository nests a second repository "ws/inner" with no
// workspace of its own: the layout from GH#7985.
type changeDirInitFixture struct {
	bd     string
	home   string
	caller string
	ws     string
	inner  string
}

func newChangeDirInitFixture(t *testing.T) changeDirInitFixture {
	t.Helper()
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt init tests")
	}
	bd := buildEmbeddedBD(t)
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	f := changeDirInitFixture{
		bd:     bd,
		home:   filepath.Join(root, "home"),
		caller: filepath.Join(root, "caller"),
		ws:     filepath.Join(root, "ws"),
		inner:  filepath.Join(root, "ws", "inner"),
	}
	for _, dir := range []string{f.home, f.caller, f.inner} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}
	initGitRepoAt(t, f.caller)
	initGitRepoAt(t, f.ws)
	initGitRepoAt(t, f.inner)
	out, err := f.runIn(t, f.ws, nil, "init", "--prefix", "ws", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd init in ws: %s", out)
	return f
}

// run runs bd from the caller directory with extra environment entries.
func (f changeDirInitFixture) run(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	return f.runIn(t, f.caller, env, args...)
}

func (f changeDirInitFixture) runIn(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(f.bd, args...)
	cmd.Dir = dir
	cmd.Env = append(bdEnv(f.home), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func requireEmbeddedWorkspace(t *testing.T, beadsDir, prefix string) {
	t.Helper()
	cfg, err := configfile.Load(beadsDir)
	require.NoError(t, err)
	require.NotNil(t, cfg, "no metadata.json in %s", beadsDir)
	info, err := os.Stat(filepath.Join(beadsDir, "embeddeddolt", prefix, ".dolt"))
	require.NoError(t, err, "no %s database in %s", prefix, beadsDir)
	require.True(t, info.IsDir())
}

// requireCallerUntouched checks that init left no workspace, scaffolding or
// hook setting in the directory bd was started from.
func (f changeDirInitFixture) requireCallerUntouched(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.caller)
	require.NoError(t, err)
	for _, entry := range entries {
		require.Equal(t, ".git", entry.Name(), "init wrote %s into the caller directory", entry.Name())
	}
	out, err := gitCommandInDir(f.caller, "config", "--local", "--get", "core.hooksPath")
	require.NoError(t, err)
	require.Equal(t, ".git/hooks", strings.TrimSpace(out), "init changed the caller repository's hooks path")
}

func gitCommandInDir(dir string, args ...string) (string, error) {
	cmd := gitCommand(args...)
	cmd.Dir = dir
	cmd.Env = testutil.WithoutGitRepoLocationEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// GH#7985: `bd -C <dir> init` initializes <dir> the way `bd init` run in <dir>
// does, not the ancestor workspace discovery finds above it, and its
// scaffolding lands in <dir>, not in the directory bd was started from.
func TestEmbeddedInitChangeDirNestedRepoUnderWorkspace(t *testing.T) {
	f := newChangeDirInitFixture(t)

	out, err := f.run(t, nil, "-C", f.inner, "init", "--prefix", "inner", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd -C inner init: %s", out)

	requireEmbeddedWorkspace(t, filepath.Join(f.inner, ".beads"), "inner")
	hooksPath, err := gitCommandInDir(f.inner, "config", "--local", "--get", "core.hooksPath")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(f.inner, ".beads", "hooks"), filepath.Clean(strings.TrimSpace(hooksPath)))
	f.requireCallerUntouched(t)

	// The ancestor workspace is unchanged, and each directory resolves to
	// its own workspace afterwards.
	requireEmbeddedWorkspace(t, filepath.Join(f.ws, ".beads"), "ws")
	for dir, want := range map[string]string{f.inner: "inner", f.ws: "ws"} {
		where, err := f.run(t, nil, "-C", dir, "where")
		require.NoError(t, err, "bd -C %s where: %s", dir, where)
		require.Contains(t, where, "prefix: "+want)
	}
}

// A clone whose tracked .beads has config but no database is the one shape
// discovery from <dir> already named correctly, and init then ran its git and
// agent setup in the caller's directory: the caller's repository got the
// clone's core.hooksPath and the agent files. They belong to the clone.
func TestEmbeddedInitChangeDirClonedWorkspaceScaffoldsTarget(t *testing.T) {
	f := newChangeDirInitFixture(t)
	clone := filepath.Join(filepath.Dir(f.ws), "clone")
	require.NoError(t, os.MkdirAll(filepath.Join(clone, ".beads"), 0o750))
	initGitRepoAt(t, clone)
	require.NoError(t, os.WriteFile(filepath.Join(clone, ".beads", "config.yaml"), []byte("issue-prefix: cl\n"), 0o600))

	out, err := f.run(t, nil, "-C", clone, "init", "--prefix", "cl", "--non-interactive", "--quiet")
	require.NoError(t, err, "bd -C clone init: %s", out)

	requireEmbeddedWorkspace(t, filepath.Join(clone, ".beads"), "cl")
	_, statErr := os.Stat(filepath.Join(clone, "AGENTS.md"))
	require.NoError(t, statErr, "agent files belong in the -C directory")
	hooksPath, err := gitCommandInDir(clone, "config", "--local", "--get", "core.hooksPath")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(clone, ".beads", "hooks"), filepath.Clean(strings.TrimSpace(hooksPath)))
	f.requireCallerUntouched(t)
}

// The caller's own workspace configuration does not reach an init through -C:
// init reads <dir>'s, as `bd init` run there does. A caller config.yaml whose
// db names the caller's database would otherwise make init find that
// database and refuse.
func TestEmbeddedInitChangeDirIgnoresCallerConfig(t *testing.T) {
	f := newChangeDirInitFixture(t)
	out, err := f.runIn(t, f.caller, nil, "init", "--prefix", "cal", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd init in caller: %s", out)
	callerConfig := filepath.Join(f.caller, ".beads", "config.yaml")
	existing, err := os.ReadFile(callerConfig)
	require.NoError(t, err)
	callerDB := filepath.Join(f.caller, ".beads", "embeddeddolt", "cal")
	require.NoError(t, os.WriteFile(callerConfig, append(existing, []byte("\ndb: "+callerDB+"\n")...), 0o600))
	fresh := filepath.Join(filepath.Dir(f.ws), "fresh")
	require.NoError(t, os.MkdirAll(fresh, 0o750))
	initGitRepoAt(t, fresh)

	out, err = f.run(t, nil, "-C", fresh, "init", "--prefix", "fresh", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd -C fresh init from a configured workspace: %s", out)
	require.NotContains(t, out, callerDB)
	requireEmbeddedWorkspace(t, filepath.Join(fresh, ".beads"), "fresh")
	requireEmbeddedWorkspace(t, filepath.Join(f.caller, ".beads"), "cal")
}

// `bd -C . init` is `bd init`.
func TestEmbeddedInitChangeDirDot(t *testing.T) {
	f := newChangeDirInitFixture(t)

	out, err := f.runIn(t, f.inner, nil, "-C", ".", "init", "--prefix", "inner", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd -C . init in inner: %s", out)
	requireEmbeddedWorkspace(t, filepath.Join(f.inner, ".beads"), "inner")
}

// A relative -C resolves against the directory bd was started from.
func TestEmbeddedInitChangeDirRelativePath(t *testing.T) {
	f := newChangeDirInitFixture(t)

	out, err := f.run(t, nil, "-C", filepath.Join("..", "ws", "inner"), "init", "--prefix", "inner", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd -C ../ws/inner init: %s", out)
	requireEmbeddedWorkspace(t, filepath.Join(f.inner, ".beads"), "inner")
	f.requireCallerUntouched(t)
}

// A directory with no workspace anywhere above it can be initialized through
// -C; it is not refused with "no beads project found".
func TestEmbeddedInitChangeDirFreshRepo(t *testing.T) {
	f := newChangeDirInitFixture(t)
	fresh := filepath.Join(filepath.Dir(f.ws), "fresh")
	require.NoError(t, os.MkdirAll(fresh, 0o750))
	initGitRepoAt(t, fresh)

	out, err := f.run(t, nil, "-C", fresh, "init", "--prefix", "fresh", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd -C fresh init: %s", out)
	requireEmbeddedWorkspace(t, filepath.Join(fresh, ".beads"), "fresh")
	f.requireCallerUntouched(t)
}

// --init-if-missing creates the -C directory's workspace instead of treating
// the ancestor's as "already initialized", and it skips a -C directory that
// really is initialized.
func TestEmbeddedInitChangeDirInitIfMissing(t *testing.T) {
	f := newChangeDirInitFixture(t)

	out, err := f.run(t, nil, "-C", f.inner, "init", "--init-if-missing", "--prefix", "inner", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "bd -C inner init --init-if-missing: %s", out)
	requireEmbeddedWorkspace(t, filepath.Join(f.inner, ".beads"), "inner")

	out, err = f.run(t, nil, "-C", f.inner, "init", "--init-if-missing", "--prefix", "inner", "--non-interactive", "--skip-agents")
	require.NoError(t, err, "second bd -C inner init --init-if-missing: %s", out)
	require.Contains(t, out, "already initialized")
	f.requireCallerUntouched(t)
}

// A plain init through -C still refuses a directory that holds a workspace,
// and names that directory's database, not the caller's or an ancestor's.
func TestEmbeddedInitChangeDirRefusesInitializedTarget(t *testing.T) {
	f := newChangeDirInitFixture(t)

	out, err := f.run(t, nil, "-C", f.ws, "init", "--prefix", "ws", "--non-interactive", "--skip-agents")
	require.Error(t, err, "bd -C ws init over an initialized workspace must refuse: %s", out)
	require.Contains(t, out, filepath.Join(f.ws, ".beads", "embeddeddolt", "ws"))
	f.requireCallerUntouched(t)
}

// An explicit BEADS_DIR is init's target under -C, as it is in place; -C
// still sets the working directory, so the git setup is the -C directory's.
func TestEmbeddedInitChangeDirHonorsBeadsDir(t *testing.T) {
	f := newChangeDirInitFixture(t)
	storeParent := filepath.Join(filepath.Dir(f.ws), "store")
	require.NoError(t, os.MkdirAll(storeParent, 0o750))
	store := filepath.Join(storeParent, ".beads")

	out, err := f.run(t, []string{"BEADS_DIR=" + store}, "-C", f.inner, "init", "--prefix", "st", "--non-interactive", "--skip-agents", "--quiet")
	require.NoError(t, err, "BEADS_DIR=store bd -C inner init: %s", out)

	requireEmbeddedWorkspace(t, store, "st")
	_, statErr := os.Stat(filepath.Join(f.inner, ".beads"))
	require.True(t, os.IsNotExist(statErr), "init wrote inner/.beads although BEADS_DIR named %s", store)
	hooksPath, err := gitCommandInDir(f.inner, "config", "--local", "--get", "core.hooksPath")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(store, "hooks"), filepath.Clean(strings.TrimSpace(hooksPath)))
	f.requireCallerUntouched(t)
}

// A -C directory that does not exist, or is a file, is refused before init
// does anything.
func TestEmbeddedInitChangeDirRefusesBadDirectory(t *testing.T) {
	f := newChangeDirInitFixture(t)
	file := filepath.Join(filepath.Dir(f.ws), "a-file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))

	for _, target := range []string{filepath.Join(filepath.Dir(f.ws), "missing"), file} {
		out, err := f.run(t, nil, "-C", target, "init", "--prefix", "x", "--non-interactive", "--skip-agents")
		require.Error(t, err, "bd -C %s init must refuse: %s", target, out)
		require.Contains(t, out, "cannot use -C directory")
	}
	f.requireCallerUntouched(t)
}

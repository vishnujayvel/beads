package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/config"
	"github.com/steveyegge/beads/internal/formula"
)

// formulaPathFixture is a workspace with no beads database and a pack
// directory outside it, as an orchestrator would list in BD_FORMULA_PATH.
type formulaPathFixture struct {
	workspace  string // checkout root; cwd for the test
	projectDir string // <workspace>/.beads/formulas
	packDir    string // directory named by BD_FORMULA_PATH
}

const formulaPathTOML = `formula = "%s"
description = "%s"
[[steps]]
id = "s1"
title = "Step 1"
`

func writeFormulaPathFile(t *testing.T, dir, file, name, description string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := strings.Replace(strings.Replace(formulaPathTOML, "%s", name, 1), "%s", description, 1)
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newFormulaPathFixture(t *testing.T) *formulaPathFixture {
	t.Helper()
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	f := &formulaPathFixture{
		workspace: filepath.Join(root, "repo"),
		packDir:   filepath.Join(root, "city", "packs", "core", "formulas"),
	}
	f.projectDir = filepath.Join(f.workspace, ".beads", "formulas")
	home := filepath.Join(root, "home")
	for _, dir := range []string{filepath.Join(f.workspace, ".beads"), f.packDir, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("BEADS_DIR", "")
	t.Setenv("GT_ROOT", "")
	// Unset rather than empty, so a .beads/.env value can be imported.
	t.Setenv(formula.FormulaPathEnv, "")
	os.Unsetenv(formula.FormulaPathEnv)
	t.Chdir(f.workspace)
	resetGTRootDotenvCaches()
	t.Cleanup(resetGTRootDotenvCaches)
	return f
}

// TestFormulaPathPackFormulaResolves covers #8704: a pack formula stored as
// <name>.toml in a BD_FORMULA_PATH directory is listed, shown and cooked by
// name (the path bd mol pour and bd mol wisp take), with no links in .beads.
func TestFormulaPathPackFormulaResolves(t *testing.T) {
	f := newFormulaPathFixture(t)
	writeFormulaPathFile(t, f.packDir, "ship"+formula.FormulaExtTOML, "ship", "infixed")
	plain := writeFormulaPathFile(t, f.packDir, "ship.toml", "ship", "plain")

	if _, err := resolveAndCookFormulaWithVars("ship", nil, nil); err == nil {
		t.Fatal("cooked ship with BD_FORMULA_PATH unset; want not found")
	}

	t.Setenv(formula.FormulaPathEnv, f.packDir)

	found, err := scanFormulaDir(f.packDir)
	if err != nil {
		t.Fatalf("scanFormulaDir: %v", err)
	}
	if len(found) != 1 || found[0].Source != plain {
		var sources []string
		for _, ff := range found {
			sources = append(sources, ff.Source)
		}
		t.Fatalf("scanFormulaDir sources = %v, want only %s", sources, plain)
	}

	shown, err := formula.NewParser().LoadByName("ship")
	if err != nil {
		t.Fatalf("LoadByName(ship): %v", err)
	}
	if shown.Source != plain {
		t.Errorf("formula show source = %s, want %s", shown.Source, plain)
	}

	sub, err := resolveAndCookFormulaWithVars("ship", nil, nil)
	if err != nil {
		t.Fatalf("resolveAndCookFormulaWithVars(ship): %v", err)
	}
	if sub == nil || len(sub.Issues) == 0 {
		t.Fatalf("cooked subgraph = %+v, want issues", sub)
	}
}

// TestFormulaPathFromDotenv pins that BD_FORMULA_PATH recorded in the
// workspace .beads/.env is honored, as an orchestrator would write it per rig.
func TestFormulaPathFromDotenv(t *testing.T) {
	f := newFormulaPathFixture(t)
	writeFormulaPathFile(t, f.packDir, "ship.toml", "ship", "plain")
	envLine := formula.FormulaPathEnv + "=" + f.packDir + "\n"
	if err := os.WriteFile(filepath.Join(f.workspace, ".beads", ".env"), []byte(envLine), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(config.ResetForTesting)
	loadBeadsEnvFile(filepath.Join(f.workspace, ".beads"))
	if got := os.Getenv(formula.FormulaPathEnv); got != f.packDir {
		t.Fatalf("%s = %q after loading .beads/.env, want %q", formula.FormulaPathEnv, got, f.packDir)
	}

	if _, err := resolveAndCookFormulaWithVars("ship", nil, nil); err != nil {
		t.Fatalf("resolveAndCookFormulaWithVars(ship): %v", err)
	}
}

// TestFormulaPathDirsAreReadOnly pins that bd does not write or delete
// formula files in a BD_FORMULA_PATH directory it found by discovery.
func TestFormulaPathDirsAreReadOnly(t *testing.T) {
	f := newFormulaPathFixture(t)
	packJSON := writeGTRootDotenvJSONFormula(t, f.packDir, "packonly")
	packTOML := filepath.Join(f.packDir, "packonly"+formula.FormulaExtTOML)
	projectJSON := writeGTRootDotenvJSONFormula(t, f.projectDir, "local")
	t.Setenv(formula.FormulaPathEnv, f.packDir)

	setFormulaConvertFlags(t, true, true, false)
	_, stderr := captureFormulaOutput(t, convertAllFormulas)
	assertExists(t, packJSON, true)
	assertExists(t, packTOML, false)
	if want := f.packDir + " is on " + formula.FormulaPathEnv; !strings.Contains(stderr, want) {
		t.Errorf("convert --all stderr = %q, want it to contain %q", stderr, want)
	}
	assertExists(t, projectJSON, false)
	assertExists(t, filepath.Join(f.projectDir, "local"+formula.FormulaExtTOML), true)

	setFormulaConvertFlags(t, false, true, false)
	var runErr error
	_, stderr = captureFormulaOutput(t, func() { runErr = runFormulaConvert(formulaConvertCmd, []string{"packonly"}) })
	if runErr == nil {
		t.Fatal("convert by name succeeded; want refusal")
	}
	assertExists(t, packJSON, true)
	assertExists(t, packTOML, false)
	if want := "not converting " + packJSON + ": " + f.packDir + " is on " + formula.FormulaPathEnv; !strings.Contains(stderr, want) {
		t.Errorf("convert stderr = %q, want it to contain %q", stderr, want)
	}

	// An explicit path is the caller's choice.
	setFormulaConvertFlags(t, false, false, false)
	captureFormulaOutput(t, func() { runErr = runFormulaConvert(formulaConvertCmd, []string{packJSON}) })
	if runErr != nil {
		t.Fatalf("convert by path: %v", runErr)
	}
	assertExists(t, packTOML, true)
}

// TestFindWritableFormulaDirSkipsFormulaPath pins that mol distill never
// picks a BD_FORMULA_PATH directory, even when it is the first writable one.
func TestFindWritableFormulaDirSkipsFormulaPath(t *testing.T) {
	f := newFormulaPathFixture(t)
	// Block the checkout formula directory with a plain file so MkdirAll
	// fails regardless of the uid running the test.
	if err := os.WriteFile(f.projectDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(formula.FormulaPathEnv, f.packDir)

	want := filepath.Join(os.Getenv("HOME"), ".beads", "formulas", "distilled"+formula.FormulaExt)
	if got := findWritableFormulaDir("distilled"); got != want {
		t.Errorf("findWritableFormulaDir = %q, want %q", got, want)
	}
	assertExists(t, filepath.Join(f.packDir, ".write-test"), false)
}

// TestFormulaPathSameAsProjectDirStaysWritable pins that listing the project
// formula directory in BD_FORMULA_PATH does not make it read-only.
func TestFormulaPathSameAsProjectDirStaysWritable(t *testing.T) {
	f := newFormulaPathFixture(t)
	t.Setenv(formula.FormulaPathEnv, f.projectDir)
	want := filepath.Join(f.projectDir, "distilled"+formula.FormulaExt)
	if got := findWritableFormulaDir("distilled"); got != want {
		t.Errorf("findWritableFormulaDir = %q, want %q", got, want)
	}
}

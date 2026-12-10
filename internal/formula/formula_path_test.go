package formula

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// formulaPathFixture isolates HOME and cwd under a temp root with no beads
// project, so DefaultSearchPaths is [checkout, BD_FORMULA_PATH..., home].
type formulaPathFixture struct {
	root, checkoutDir, homeDir string
}

func newFormulaPathFixture(t *testing.T) formulaPathFixture {
	t.Helper()
	resetFormulaSearchTestContext(t)
	root := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	checkout := filepath.Join(root, "checkout")
	home := filepath.Join(root, "home")
	for _, dir := range []string{checkout, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Chdir(checkout)
	resetFormulaSearchCaches()
	return formulaPathFixture{
		root:        root,
		checkoutDir: filepath.Join(checkout, ".beads", "formulas"),
		homeDir:     filepath.Join(home, ".beads", "formulas"),
	}
}

func setFormulaPath(t *testing.T, dirs ...string) {
	t.Helper()
	t.Setenv(FormulaPathEnv, strings.Join(dirs, string(os.PathListSeparator)))
}

// writePlainTOMLFormula writes a TOML formula as <dir>/<file>.
func writePlainTOMLFormula(t *testing.T, dir, file, formulaName, description string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, file)
	content := "formula = \"" + formulaName + "\"\ndescription = \"" + description + "\"\n[[steps]]\nid = \"s1\"\ntitle = \"Step 1\"\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFormulaPathDirs(t *testing.T) {
	fx := newFormulaPathFixture(t)
	a := filepath.Join(fx.root, "a")
	b := filepath.Join(fx.root, "b")

	setFormulaPath(t)
	if got := FormulaPathDirs(); got != nil {
		t.Errorf("unset: FormulaPathDirs() = %v, want nil", got)
	}

	// Empty, repeated and relative entries are dropped.
	sep := string(os.PathListSeparator)
	t.Setenv(FormulaPathEnv, a+sep+sep+b+sep+a+string(filepath.Separator)+sep+"rel"+sep+filepath.Join("..", "up"))
	want := []string{a, b}
	if got := FormulaPathDirs(); !reflect.DeepEqual(got, want) {
		t.Errorf("FormulaPathDirs() = %v, want %v", got, want)
	}
}

func TestDefaultSearchPaths_FormulaPathOrder(t *testing.T) {
	fx := newFormulaPathFixture(t)
	a := filepath.Join(fx.root, "packs", "a")
	b := filepath.Join(fx.root, "packs", "b")
	city := filepath.Join(fx.root, "city")
	t.Setenv("GT_ROOT", city)

	unset := DefaultSearchPaths()

	// The checkout directory and a duplicate keep their first position; a
	// directory that is also the checkout one is not "formula-path only".
	setFormulaPath(t, b, fx.checkoutDir, a, b)
	want := []string{fx.checkoutDir, b, a, fx.homeDir, filepath.Join(city, ".beads", "formulas")}
	if got := DefaultSearchPaths(); !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultSearchPaths() = %v, want %v", got, want)
	}
	if got, want := FormulaPathOnlySearchPaths(), []string{b, a}; !reflect.DeepEqual(got, want) {
		t.Errorf("FormulaPathOnlySearchPaths() = %v, want %v", got, want)
	}

	setFormulaPath(t)
	if got := DefaultSearchPaths(); !reflect.DeepEqual(got, unset) {
		t.Errorf("empty %s: DefaultSearchPaths() = %v, want %v", FormulaPathEnv, got, unset)
	}
	if got := FormulaPathOnlySearchPaths(); got != nil {
		t.Errorf("empty %s: FormulaPathOnlySearchPaths() = %v, want nil", FormulaPathEnv, got)
	}
}

func TestLoadByName_FormulaPathPlainTOML(t *testing.T) {
	fx := newFormulaPathFixture(t)
	pack := filepath.Join(fx.root, "pack")
	plain := writePlainTOMLFormula(t, pack, "deploy.toml", "deploy", "plain")
	setFormulaPath(t, pack)

	f, err := NewParser().LoadByName("deploy")
	if err != nil {
		t.Fatalf("LoadByName(deploy): %v", err)
	}
	if f.Source != plain || f.Description != "plain" {
		t.Errorf("loaded %s (%q), want %s", f.Source, f.Description, plain)
	}
	if len(f.Steps) != 1 || f.Steps[0].ID != "s1" {
		t.Errorf("steps = %+v, want one step s1 parsed as TOML", f.Steps)
	}
}

func TestLoadByName_FormulaPathPrefersPlainTOML(t *testing.T) {
	fx := newFormulaPathFixture(t)
	pack := filepath.Join(fx.root, "pack")
	writePlainTOMLFormula(t, pack, "deploy"+FormulaExtTOML, "deploy", "infixed")
	plain := writePlainTOMLFormula(t, pack, "deploy.toml", "deploy", "plain")
	setFormulaPath(t, pack)

	f, err := NewParser().LoadByName("deploy")
	if err != nil {
		t.Fatalf("LoadByName(deploy): %v", err)
	}
	if f.Source != plain {
		t.Errorf("loaded %s, want %s", f.Source, plain)
	}
}

func TestLoadByName_PlainTOMLOnlyInFormulaPathDirs(t *testing.T) {
	fx := newFormulaPathFixture(t)
	writePlainTOMLFormula(t, fx.checkoutDir, "deploy.toml", "deploy", "plain")
	infixed := writePlainTOMLFormula(t, fx.homeDir, "deploy"+FormulaExtTOML, "deploy", "user")

	// The project directory keeps today's spellings: deploy.toml there is
	// not a formula, so the user-level one is found.
	f, err := NewParser().LoadByName("deploy")
	if err != nil {
		t.Fatalf("LoadByName(deploy): %v", err)
	}
	if f.Source != infixed {
		t.Errorf("loaded %s, want %s", f.Source, infixed)
	}
}

func TestLoadByName_FormulaPathBeforeUser(t *testing.T) {
	fx := newFormulaPathFixture(t)
	pack := filepath.Join(fx.root, "pack")
	writePlainTOMLFormula(t, fx.homeDir, "deploy"+FormulaExtTOML, "deploy", "user")
	plain := writePlainTOMLFormula(t, pack, "deploy.toml", "deploy", "pack")
	setFormulaPath(t, pack)

	f, err := NewParser().LoadByName("deploy")
	if err != nil {
		t.Fatalf("LoadByName(deploy): %v", err)
	}
	if f.Source != plain {
		t.Errorf("loaded %s, want %s", f.Source, plain)
	}
}

func TestLoadByName_FormulaPathSkipsUndeclaredPlainTOML(t *testing.T) {
	fx := newFormulaPathFixture(t)
	pack := filepath.Join(fx.root, "pack")
	writePlainTOMLFormula(t, pack, "deploy.toml", "other", "names another formula")
	infixed := writePlainTOMLFormula(t, pack, "deploy"+FormulaExtTOML, "deploy", "infixed")
	setFormulaPath(t, pack)

	f, err := NewParser().LoadByName("deploy")
	if err != nil {
		t.Fatalf("LoadByName(deploy): %v", err)
	}
	if f.Source != infixed {
		t.Errorf("loaded %s, want %s", f.Source, infixed)
	}
}

// Listing the project or checkout directory in BD_FORMULA_PATH does not
// change how that directory is searched.
func TestLoadByName_CheckoutDirOnFormulaPathKeepsRules(t *testing.T) {
	fx := newFormulaPathFixture(t)
	writePlainTOMLFormula(t, fx.checkoutDir, "deploy.toml", "deploy", "plain")
	infixed := writePlainTOMLFormula(t, fx.checkoutDir, "deploy"+FormulaExtTOML, "deploy", "infixed")
	setFormulaPath(t, fx.checkoutDir)

	f, err := NewParser().LoadByName("deploy")
	if err != nil {
		t.Fatalf("LoadByName(deploy): %v", err)
	}
	if f.Source != infixed {
		t.Errorf("loaded %s, want %s", f.Source, infixed)
	}
}

func TestFormulaFiles(t *testing.T) {
	fx := newFormulaPathFixture(t)
	pack := filepath.Join(fx.root, "pack")
	plain := writePlainTOMLFormula(t, pack, "x.toml", "x", "plain")
	writePlainTOMLFormula(t, pack, "x"+FormulaExtTOML, "x", "infixed")
	yJSON := filepath.Join(pack, "y"+FormulaExtJSON)
	if err := os.WriteFile(yJSON, []byte(`{"formula":"y"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writePlainTOMLFormula(t, pack, "z.toml", "other", "names another formula")
	if err := os.WriteFile(filepath.Join(pack, "pack.toml"), []byte("[pack]\nname = \"core\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pack, ".toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	// A project directory lists every infixed file, as without the variable,
	// and no <name>.toml.
	writePlainTOMLFormula(t, fx.checkoutDir, "x.toml", "x", "plain")
	dToml := writePlainTOMLFormula(t, fx.checkoutDir, "d"+FormulaExtTOML, "d", "toml")
	dJSON := filepath.Join(fx.checkoutDir, "d"+FormulaExtJSON)
	if err := os.WriteFile(dJSON, []byte(`{"formula":"d"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	setFormulaPath(t, pack)
	for dir, want := range map[string][]string{
		pack:           {plain, yJSON},
		fx.checkoutDir: {dJSON, dToml},
	} {
		got, err := FormulaFiles(dir)
		if err != nil {
			t.Fatalf("FormulaFiles(%s): %v", dir, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("FormulaFiles(%s) = %v, want %v", dir, got, want)
		}
	}

	// Without the variable the pack directory is an ordinary one.
	setFormulaPath(t)
	got, err := FormulaFiles(pack)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(pack, "x"+FormulaExtTOML), yJSON}; !reflect.DeepEqual(got, want) {
		t.Errorf("unset: FormulaFiles(pack) = %v, want %v", got, want)
	}
}

func TestParseFile_PlainTOMLParsesAsTOML(t *testing.T) {
	dir := t.TempDir()
	path := writePlainTOMLFormula(t, dir, "deploy.toml", "deploy", "plain")
	f, err := NewParser(dir).ParseFile(path)
	if err != nil {
		t.Fatalf("ParseFile(%s): %v", path, err)
	}
	if f.Formula != "deploy" {
		t.Errorf("Formula = %q, want deploy", f.Formula)
	}
}

package scripts_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GH#8435: release binaries reach go.mod's `toolchain` version only because
// every actions/setup-go step reads go.mod and nothing else picks the
// compiler. setup-go v7 skips go.mod's toolchain line, and installs the `go`
// line's version, when GOTOOLCHAIN=local is in its environment, and it
// exports GOTOOLCHAIN=local to every later step of its job; so a second
// setup-go in a job, or GOTOOLCHAIN=local set before the first, falls back
// to the `go` line. Any of these makes a build use a Go other than go.mod's
// toolchain while CI stays green:
//   - a setup-go `go-version` input, or a `go-version-file` other than go.mod;
//   - more than one setup-go in a job, directly or through local composite
//     actions;
//   - GOTOOLCHAIN anywhere in a workflow or local action (env, an inline
//     `GOTOOLCHAIN=... go build`, or a $GITHUB_ENV write), or in
//     .goreleaser.yml, where `gobinary` and its GoReleaser v2.5+ name
//     `tool` also swap the compiler.
//
// The Makefile exports GOTOOLCHAIN from go.mod's toolchain line, so make
// targets agree with setup-go; scripts that steps call are not scanned.

const goToolchainVar = "GOTOOLCHAIN"

// setupGoComposites maps a local action ("./.github/actions/x") to how many
// setup-go steps it runs, nested local actions included.
type setupGoComposites map[string]int

func isSetupGo(step ciWorkflowStep) bool {
	return actionFamily(step.Uses) == setupGoActionFamily
}

func localActionKey(uses string) string {
	return strings.TrimSuffix(uses, "/")
}

func (composites setupGoComposites) setupGoSteps(steps []ciWorkflowStep) int {
	count := 0
	for _, step := range steps {
		if isSetupGo(step) {
			count++
		}
		count += composites[localActionKey(step.Uses)]
	}
	return count
}

// goToolchainMentions reports each line of a workflow or action file that
// names GOTOOLCHAIN.
func goToolchainMentions(name string, data []byte) []string {
	var violations []string
	for i, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, goToolchainVar) {
			violations = append(violations, fmt.Sprintf("%s:%d: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod", name, i+1))
		}
	}
	return violations
}

func stepSetupGoViolations(where string, step ciWorkflowStep) []string {
	if !isSetupGo(step) {
		return nil
	}
	var violations []string
	if _, ok := step.With["go-version"]; ok {
		violations = append(violations, where+": setup-go sets go-version; use go-version-file: 'go.mod' alone")
	}
	if got := step.With["go-version-file"]; path.Clean(got) != "go.mod" {
		violations = append(violations, fmt.Sprintf("%s: setup-go go-version-file = %q, want go.mod", where, got))
	}
	return violations
}

func stepsSetupGoViolations(where string, steps []ciWorkflowStep) []string {
	var violations []string
	for i, step := range steps {
		violations = append(violations, stepSetupGoViolations(fmt.Sprintf("%s step %d (%q)", where, i+1, step.Name), step)...)
	}
	return violations
}

// setupGoToolchainViolations returns one message per breach of the rules
// above in the workflow file named name.
func setupGoToolchainViolations(name string, data []byte, composites setupGoComposites) ([]string, error) {
	var workflow ciWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	violations := goToolchainMentions(name, data)
	jobNames := make([]string, 0, len(workflow.Jobs))
	for jobName := range workflow.Jobs {
		jobNames = append(jobNames, jobName)
	}
	sort.Strings(jobNames)
	for _, jobName := range jobNames {
		job := workflow.Jobs[jobName]
		where := fmt.Sprintf("%s job %q", name, jobName)
		violations = append(violations, stepsSetupGoViolations(where, job.Steps)...)
		if n := composites.setupGoSteps(job.Steps); n > 1 {
			violations = append(violations, fmt.Sprintf("%s: runs actions/setup-go %d times; the second one starts under the first one's GOTOOLCHAIN=local and reads go.mod's go line", where, n))
		}
	}
	return violations, nil
}

// readSetupGoComposites parses every local composite action under
// root/.github/actions, returning its setup-go counts and the rule breaches
// in its files.
func readSetupGoComposites(root string) (setupGoComposites, []string, error) {
	paths, err := localActionFiles(root)
	if err != nil {
		return nil, nil, err
	}
	steps := map[string][]ciWorkflowStep{}
	var violations []string
	for _, file := range paths {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, nil, err
		}
		var action ciCompositeAction
		if err := yaml.Unmarshal(data, &action); err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", file, err)
		}
		rel, err := filepath.Rel(root, filepath.Dir(file))
		if err != nil {
			return nil, nil, err
		}
		key := "./" + filepath.ToSlash(rel)
		steps[key] = action.Runs.Steps
		violations = append(violations, goToolchainMentions(key, data)...)
		violations = append(violations, stepsSetupGoViolations(key, action.Runs.Steps)...)
	}
	composites := setupGoComposites{}
	for key := range steps {
		composites[key] = countCompositeSetupGo(key, steps, map[string]bool{})
	}
	return composites, violations, nil
}

// localActionFiles lists every action.yml or action.yaml under
// root/.github/actions, nested directories included, in lexical order.
func localActionFiles(root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(filepath.Join(root, ".github", "actions"), func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && (d.Name() == "action.yml" || d.Name() == "action.yaml") {
			paths = append(paths, file)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return paths, err
}

func countCompositeSetupGo(key string, steps map[string][]ciWorkflowStep, visiting map[string]bool) int {
	if visiting[key] {
		return 0
	}
	visiting[key] = true
	defer delete(visiting, key)
	count := 0
	for _, step := range steps[key] {
		if isSetupGo(step) {
			count++
		}
		if nested := localActionKey(step.Uses); steps[nested] != nil {
			count += countCompositeSetupGo(nested, steps, visiting)
		}
	}
	return count
}

func TestSetupGoStepsReadGoModToolchain(t *testing.T) {
	root := sourceRepoRoot(t)
	composites, violations, err := readSetupGoComposites(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range violations {
		t.Error(violation)
	}
	for _, name := range mustReadWorkflowDir(t) {
		data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		violations, err := setupGoToolchainViolations(name, data, composites)
		if err != nil {
			t.Error(err)
			continue
		}
		for _, violation := range violations {
			t.Error(violation)
		}
	}

	release := readCIWorkflow(t, "release.yml")
	for _, jobName := range []string{"goreleaser", "goreleaser-macos"} {
		if n := composites.setupGoSteps(release.job(t, jobName).Steps); n != 1 {
			t.Errorf("release.yml job %q runs actions/setup-go %d times, want exactly 1", jobName, n)
		}
	}
}

func TestGoreleaserConfigLeavesGoToolchainAlone(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(sourceRepoRoot(t), ".goreleaser.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, goToolchainVar) || strings.Contains(line, "gobinary") || goreleaserToolKey.MatchString(line) {
			t.Errorf(".goreleaser.yml:%d names GOTOOLCHAIN, gobinary or a build tool (comments count too); release builds must use the go setup-go installed from go.mod", i+1)
		}
	}
}

// goreleaserToolKey matches a `tool:` key, GoReleaser v2.5+'s name for
// builds[].gobinary.
var goreleaserToolKey = regexp.MustCompile(`^\s*(-\s*)?tool\s*:`)

const setupGoFixtureUses = "uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0"

func TestSetupGoToolchainViolations(t *testing.T) {
	const twice = `w.yml job "build": runs actions/setup-go 2 times; the second one starts under the first one's GOTOOLCHAIN=local and reads go.mod's go line`
	composites := setupGoComposites{"./.github/actions/with-go": 1, "./.github/actions/no-go": 0}
	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{
			name: "go.mod only",
			yaml: `
jobs:
  build:
    steps:
      - name: Set up Go
        ` + setupGoFixtureUses + `
        with:
          go-version-file: 'go.mod'
          cache: false
      - run: go build ./...
`,
		},
		{
			name: "dot-slash go.mod is the same file",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: ./go.mod
`,
		},
		{
			name: "no setup-go at all",
			yaml: `
jobs:
  lint:
    steps:
      - run: echo hi
`,
		},
		{
			name: "go-version input",
			yaml: `
jobs:
  build:
    steps:
      - name: Set up Go
        ` + setupGoFixtureUses + `
        with:
          go-version: '1.27.3'
`,
			want: []string{
				`w.yml job "build" step 1 ("Set up Go"): setup-go sets go-version; use go-version-file: 'go.mod' alone`,
				`w.yml job "build" step 1 ("Set up Go"): setup-go go-version-file = "", want go.mod`,
			},
		},
		{
			name: "go-version beside go-version-file",
			yaml: `
jobs:
  build:
    steps:
      - name: Set up Go
        ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
          go-version: ${{ matrix.go }}
`,
			want: []string{`w.yml job "build" step 1 ("Set up Go"): setup-go sets go-version; use go-version-file: 'go.mod' alone`},
		},
		{
			name: "other version file",
			yaml: `
jobs:
  build:
    steps:
      - name: Set up Go
        ` + setupGoFixtureUses + `
        with:
          go-version-file: tools/go.mod
`,
			want: []string{`w.yml job "build" step 1 ("Set up Go"): setup-go go-version-file = "tools/go.mod", want go.mod`},
		},
		{
			name: "GOTOOLCHAIN in workflow, job and step env",
			yaml: `env:
  GOTOOLCHAIN: local
jobs:
  build:
    env:
      GOTOOLCHAIN: local
    steps:
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
        env:
          GOTOOLCHAIN: go1.27.3
`,
			want: []string{
				"w.yml:2: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod",
				"w.yml:6: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod",
				"w.yml:12: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod",
			},
		},
		{
			name: "inline GOTOOLCHAIN in a run step",
			yaml: `jobs:
  build:
    steps:
      - run: GOTOOLCHAIN=go1.27.3 go build ./cmd/bd
`,
			want: []string{"w.yml:4: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod"},
		},
		{
			name: "GOTOOLCHAIN written to GITHUB_ENV through a heredoc",
			yaml: `jobs:
  build:
    steps:
      - run: |
          cat >> "$GITHUB_ENV" <<EOF
          GOTOOLCHAIN=local
          EOF
`,
			want: []string{"w.yml:6: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod"},
		},
		{
			name: "two setup-go steps in one job",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
  other:
    steps:
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
`,
			want: []string{twice},
		},
		{
			name: "setup-go plus a composite that runs setup-go",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/with-go
      - uses: ./.github/actions/no-go
`,
			want: []string{twice},
		},
		{
			name: "composite without setup-go",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGoFixtureUses + `
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/no-go/
`,
		},
		{
			name: "unpinned setup-go tag is still checked",
			yaml: `
jobs:
  build:
    steps:
      - uses: actions/setup-go@v5
        with:
          go-version: stable
`,
			want: []string{
				`w.yml job "build" step 1 (""): setup-go sets go-version; use go-version-file: 'go.mod' alone`,
				`w.yml job "build" step 1 (""): setup-go go-version-file = "", want go.mod`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := setupGoToolchainViolations("w.yml", []byte(tt.yaml), composites)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("violations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

func TestReadSetupGoCompositesChecksActions(t *testing.T) {
	root := t.TempDir()
	writeAction := func(name, body string) {
		t.Helper()
		dir := filepath.Join(root, ".github", "actions", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "action.yml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeAction("kit/leaf", `runs:
  using: composite
  steps:
    - name: Set up Go
      `+setupGoFixtureUses+`
      with:
        go-version: '1.27.3'
`)
	writeAction("outer", `runs:
  using: composite
  steps:
    - uses: ./.github/actions/kit/leaf
    - shell: bash
      run: echo "GOTOOLCHAIN=local" >> "$GITHUB_ENV"
`)
	writeAction("loop-a", `runs:
  using: composite
  steps:
    - uses: ./.github/actions/loop-b
`)
	writeAction("loop-b", `runs:
  using: composite
  steps:
    - uses: ./.github/actions/loop-a
`)

	composites, violations, err := readSetupGoComposites(root)
	if err != nil {
		t.Fatal(err)
	}
	wantCounts := setupGoComposites{
		"./.github/actions/kit/leaf": 1,
		"./.github/actions/outer":    1,
		"./.github/actions/loop-a":   0,
		"./.github/actions/loop-b":   0,
	}
	if fmt.Sprint(composites) != fmt.Sprint(wantCounts) {
		t.Errorf("setup-go counts = %v, want %v", composites, wantCounts)
	}
	wantViolations := []string{
		`./.github/actions/kit/leaf step 1 ("Set up Go"): setup-go sets go-version; use go-version-file: 'go.mod' alone`,
		`./.github/actions/kit/leaf step 1 ("Set up Go"): setup-go go-version-file = "", want go.mod`,
		"./.github/actions/outer:6: names GOTOOLCHAIN (comments count too); leave the toolchain to setup-go's go-version-file: go.mod",
	}
	if strings.Join(violations, "\n") != strings.Join(wantViolations, "\n") {
		t.Errorf("violations:\n%s\nwant:\n%s", strings.Join(violations, "\n"), strings.Join(wantViolations, "\n"))
	}

	got, err := setupGoToolchainViolations("w.yml", []byte(`
jobs:
  build:
    steps:
      - `+setupGoFixtureUses+`
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/outer
`), composites)
	if err != nil {
		t.Fatal(err)
	}
	want := `w.yml job "build": runs actions/setup-go 2 times; the second one starts under the first one's GOTOOLCHAIN=local and reads go.mod's go line`
	if strings.Join(got, "\n") != want {
		t.Errorf("violations:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}

func TestGoreleaserToolKeyMatchesOnlyTheKey(t *testing.T) {
	for line, want := range map[string]bool{
		"    tool: go1.27.3":   true,
		"  - tool: go1.27.3":   true,
		"tool:":                true,
		"    tools: []":        false,
		"    toolchain: x":     false,
		"    # the go tool: x": false,
		"    gotool: x":        false,
	} {
		if got := goreleaserToolKey.MatchString(line); got != want {
			t.Errorf("goreleaserToolKey.MatchString(%q) = %v, want %v", line, got, want)
		}
	}
}

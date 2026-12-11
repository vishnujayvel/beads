package scripts_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GH#8435: release binaries reach go.mod's `toolchain` version only because
// every actions/setup-go step reads go.mod. setup-go v7 honors the toolchain
// line only when GOTOOLCHAIN is not `local` in its own environment, and it
// exports GOTOOLCHAIN=local to every later step of its job. So any of these
// makes setup-go fall back to the `go` line, and CI stays green:
//   - a `go-version` input, or a `go-version-file` other than go.mod;
//   - GOTOOLCHAIN in workflow, job or step env, or written to $GITHUB_ENV;
//   - a second setup-go in a job, directly or through a local composite
//     action (it starts under the first one's GOTOOLCHAIN=local);
//   - GOTOOLCHAIN in .goreleaser.yml, which would pick the compiler for the
//     release builds themselves.

const setupGoUsesPrefix = "actions/setup-go@"

var githubEnvGoToolchainWrite = regexp.MustCompile(`GOTOOLCHAIN[^\n]*GITHUB_ENV`)

// setupGoComposites maps a local action path ("./.github/actions/x") to how
// many setup-go steps it runs.
type setupGoComposites map[string]int

func (composites setupGoComposites) setupGoSteps(step ciWorkflowStep) int {
	if strings.HasPrefix(step.Uses, setupGoUsesPrefix) {
		return 1
	}
	return composites[strings.TrimSuffix(step.Uses, "/")]
}

// setupGoToolchainViolations returns one message per breach of the rules
// above in the workflow file named name.
func setupGoToolchainViolations(name string, data []byte, composites setupGoComposites) ([]string, error) {
	var workflow ciWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	var violations []string
	if _, ok := workflow.Env["GOTOOLCHAIN"]; ok {
		violations = append(violations, fmt.Sprintf("%s: workflow env sets GOTOOLCHAIN", name))
	}
	jobNames := make([]string, 0, len(workflow.Jobs))
	for jobName := range workflow.Jobs {
		jobNames = append(jobNames, jobName)
	}
	sort.Strings(jobNames)
	for _, jobName := range jobNames {
		violations = append(violations, jobSetupGoViolations(name, jobName, workflow.Jobs[jobName], composites)...)
	}
	return violations, nil
}

func jobSetupGoViolations(file, jobName string, job ciWorkflowJob, composites setupGoComposites) []string {
	where := fmt.Sprintf("%s job %q", file, jobName)
	var violations []string
	if _, ok := job.Env["GOTOOLCHAIN"]; ok {
		violations = append(violations, where+": job env sets GOTOOLCHAIN")
	}
	setupGos := 0
	for i, step := range job.Steps {
		stepWhere := fmt.Sprintf("%s step %d (%q)", where, i+1, step.Name)
		setupGos += composites.setupGoSteps(step)
		violations = append(violations, stepSetupGoViolations(stepWhere, step)...)
	}
	if setupGos > 1 {
		violations = append(violations, fmt.Sprintf("%s: runs actions/setup-go %d times; the second one starts under the first one's GOTOOLCHAIN=local and reads go.mod's go line", where, setupGos))
	}
	return violations
}

func stepSetupGoViolations(where string, step ciWorkflowStep) []string {
	var violations []string
	if _, ok := step.Env["GOTOOLCHAIN"]; ok {
		violations = append(violations, where+": step env sets GOTOOLCHAIN")
	}
	if githubEnvGoToolchainWrite.MatchString(step.Run) {
		violations = append(violations, where+": writes GOTOOLCHAIN to $GITHUB_ENV")
	}
	if !strings.HasPrefix(step.Uses, setupGoUsesPrefix) {
		return violations
	}
	if _, ok := step.With["go-version"]; ok {
		violations = append(violations, where+": setup-go sets go-version; use go-version-file: 'go.mod' alone")
	}
	if got := step.With["go-version-file"]; got != "go.mod" {
		violations = append(violations, fmt.Sprintf("%s: setup-go go-version-file = %q, want go.mod", where, got))
	}
	return violations
}

// readSetupGoComposites counts the setup-go steps of each local composite
// action under .github/actions.
func readSetupGoComposites(t *testing.T, root string) setupGoComposites {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, ".github", "actions", "*", "action.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	composites := setupGoComposites{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var action ciCompositeAction
		if err := yaml.Unmarshal(data, &action); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		count := 0
		for _, step := range action.Runs.Steps {
			if strings.HasPrefix(step.Uses, setupGoUsesPrefix) {
				count++
			}
		}
		composites["./.github/actions/"+filepath.Base(filepath.Dir(path))] = count
	}
	return composites
}

func TestSetupGoStepsReadGoModToolchain(t *testing.T) {
	root := sourceRepoRoot(t)
	composites := readSetupGoComposites(t, root)
	workflowDir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatal(err)
	}
	setupGoSteps := 0
	for _, entry := range entries {
		ext := filepath.Ext(entry.Name())
		if entry.IsDir() || (ext != ".yml" && ext != ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(workflowDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		setupGoSteps += strings.Count(string(data), "uses: "+setupGoUsesPrefix)
		violations, err := setupGoToolchainViolations(entry.Name(), data, composites)
		if err != nil {
			t.Error(err)
			continue
		}
		for _, violation := range violations {
			t.Error(violation)
		}
	}
	if setupGoSteps == 0 {
		t.Fatal("no workflow uses actions/setup-go; update this test")
	}
}

func TestGoreleaserConfigLeavesGoToolchainAlone(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(sourceRepoRoot(t), ".goreleaser.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "GOTOOLCHAIN") {
		t.Error(".goreleaser.yml mentions GOTOOLCHAIN; release builds must use the toolchain setup-go installed from go.mod")
	}
}

func TestSetupGoToolchainViolations(t *testing.T) {
	const setupGo = "uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0"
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
        ` + setupGo + `
        with:
          go-version-file: 'go.mod'
          cache: false
      - run: GOTOOLCHAIN=local go build ./...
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
        ` + setupGo + `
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
        ` + setupGo + `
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
        ` + setupGo + `
        with:
          go-version-file: tools/go.mod
`,
			want: []string{`w.yml job "build" step 1 ("Set up Go"): setup-go go-version-file = "tools/go.mod", want go.mod`},
		},
		{
			name: "GOTOOLCHAIN in workflow, job and step env",
			yaml: `
env:
  GOTOOLCHAIN: local
jobs:
  build:
    env:
      GOTOOLCHAIN: local
    steps:
      - name: Set up Go
        ` + setupGo + `
        with:
          go-version-file: go.mod
        env:
          GOTOOLCHAIN: go1.27.3
`,
			want: []string{
				"w.yml: workflow env sets GOTOOLCHAIN",
				`w.yml job "build": job env sets GOTOOLCHAIN`,
				`w.yml job "build" step 1 ("Set up Go"): step env sets GOTOOLCHAIN`,
			},
		},
		{
			name: "GOTOOLCHAIN in a job without setup-go",
			yaml: `
jobs:
  docs:
    env:
      GOTOOLCHAIN: local
    steps:
      - run: echo hi
`,
			want: []string{`w.yml job "docs": job env sets GOTOOLCHAIN`},
		},
		{
			name: "GOTOOLCHAIN written to GITHUB_ENV",
			yaml: `
jobs:
  build:
    steps:
      - name: Pin toolchain
        run: |
          echo "GOTOOLCHAIN=local" >> "$GITHUB_ENV"
      - name: Set up Go
        ` + setupGo + `
        with:
          go-version-file: go.mod
`,
			want: []string{`w.yml job "build" step 1 ("Pin toolchain"): writes GOTOOLCHAIN to $GITHUB_ENV`},
		},
		{
			name: "two setup-go steps in one job",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGo + `
        with:
          go-version-file: go.mod
      - ` + setupGo + `
        with:
          go-version-file: go.mod
  other:
    steps:
      - ` + setupGo + `
        with:
          go-version-file: go.mod
`,
			want: []string{`w.yml job "build": runs actions/setup-go 2 times; the second one starts under the first one's GOTOOLCHAIN=local and reads go.mod's go line`},
		},
		{
			name: "setup-go plus a composite that runs setup-go",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGo + `
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/with-go
      - uses: ./.github/actions/no-go
`,
			want: []string{`w.yml job "build": runs actions/setup-go 2 times; the second one starts under the first one's GOTOOLCHAIN=local and reads go.mod's go line`},
		},
		{
			name: "composite without setup-go",
			yaml: `
jobs:
  build:
    steps:
      - ` + setupGo + `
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

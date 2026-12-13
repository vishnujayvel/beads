//go:build cgo

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/formula"
)

// GH#7080: the unknown-var check against protos that went through the real
// persist-then-load route (cookFormula, then loadTemplateSubgraph).
func TestPourVarsAgainstPersistedProtos(t *testing.T) {
	setQuietForTest(t, false)
	ctx := context.Background()
	store := newTestStore(t, filepath.Join(t.TempDir(), "test.db"))

	persist := func(t *testing.T, protoID, src string) *TemplateSubgraph {
		t.Helper()
		f, err := formula.NewParser().ParseTOML([]byte(src))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if _, err := cookFormula(ctx, store, f, protoID); err != nil {
			t.Fatalf("cookFormula(%s): %v", protoID, err)
		}
		sg, err := loadTemplateSubgraph(ctx, store, protoID)
		if err != nil {
			t.Fatalf("loadTemplateSubgraph(%s): %v", protoID, err)
		}
		if sg.DeclaredVarsKnown {
			t.Fatalf("loadTemplateSubgraph(%s).DeclaredVarsKnown = true; a loaded proto cannot know its formula's [vars]", protoID)
		}
		return sg
	}
	cook := func(t *testing.T, src string) *TemplateSubgraph {
		t.Helper()
		f, err := formula.NewParser().ParseTOML([]byte(src))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		sg, err := cookFormulaToSubgraphWithVars(f, f.Formula, f.Vars)
		if err != nil {
			t.Fatalf("cookFormulaToSubgraphWithVars: %v", err)
		}
		return sg
	}

	spike := persist(t, "test-spike", `formula = "spike"
version = 1
type = "workflow"

[vars.has_spike]

[[steps]]
id = "s1"
title = "Spike step"
condition = "{{has_spike}} == true"
`)
	deploy := persist(t, "test-deploy", `formula = "deploy"
version = 1
type = "workflow"

[vars.cluster]
required = true

[[steps]]
id = "d1"
title = "Deploy to {{cluster}}"
`)
	root2 := cook(t, `formula = "root2"
version = 1
type = "workflow"

[vars.owner]
default = "nobody"

[[steps]]
id = "w"
title = "Work for {{owner}}"
`)

	check := func(subgraph *TemplateSubgraph, attached []*TemplateSubgraph, vars map[string]string) (string, error) {
		var err error
		_, stderr := captureStdio(t, func() {
			vars = applyVariableDefaults(vars, subgraph)
			err = checkPourVars(subgraph, attached, vars)
			if err == nil {
				persistedRootUnusedVars(subgraph, attached, vars).print()
			}
		})
		return stderr, err
	}

	t.Run("persisted root warns about a typo", func(t *testing.T) {
		stderr, err := check(spike, nil, map[string]string{"has_spke": "true"})
		if err != nil {
			t.Fatalf("checkPourVars() = %v, want nil (a persisted root stays lenient)", err)
		}
		if !strings.Contains(stderr, "have no effect: has_spke") {
			t.Errorf("stderr = %q, want a warning naming has_spke", stderr)
		}
	})

	t.Run("persisted root is silent when its placeholder is used", func(t *testing.T) {
		stderr, err := check(deploy, nil, map[string]string{"cluster": "prod"})
		if err != nil || strings.Contains(stderr, "no effect") {
			t.Fatalf("checkPourVars() = %v, stderr %q; want nil and no warning", err, stderr)
		}
	})

	t.Run("persisted attachment does not stand the check down", func(t *testing.T) {
		_, err := check(root2, []*TemplateSubgraph{spike}, map[string]string{"ownr": "x"})
		if err == nil || !strings.Contains(err.Error(), "unknown variables: ownr") {
			t.Fatalf("checkPourVars() = %v, want the unknown-variable refusal for ownr", err)
		}
	})

	// has_spike was used only by a step condition, which the persist resolved,
	// so it has no effect on the attachment and is refused like a typo. The
	// same name against the persisted root only warns.
	t.Run("a declared var the persisted attachment no longer uses is refused", func(t *testing.T) {
		_, err := check(root2, []*TemplateSubgraph{spike}, map[string]string{"has_spike": "true"})
		if err == nil || !strings.Contains(err.Error(), "unknown variables: has_spike") {
			t.Fatalf("checkPourVars() = %v, want the unknown-variable refusal for has_spike", err)
		}
		stderr, err := check(spike, nil, map[string]string{"has_spike": "true"})
		if err != nil || !strings.Contains(stderr, "have no effect: has_spike") {
			t.Fatalf("persisted root: checkPourVars() = %v, stderr %q; want nil and a warning", err, stderr)
		}
	})

	// The policy follows the root, not "any participant was cooked": every
	// --attach proto is loaded from the database today, but a cooked one
	// must not turn a persisted root strict.
	t.Run("a cooked attachment keeps a persisted root lenient", func(t *testing.T) {
		stderr, err := check(spike, []*TemplateSubgraph{root2}, map[string]string{"has_spke": "true"})
		if err != nil {
			t.Fatalf("checkPourVars() = %v, want nil (the root is persisted)", err)
		}
		if !strings.Contains(stderr, "have no effect: has_spke") {
			t.Errorf("stderr = %q, want a warning naming has_spke", stderr)
		}
	})

	t.Run("a name the persisted attachment uses is accepted", func(t *testing.T) {
		stderr, err := check(root2, []*TemplateSubgraph{deploy}, map[string]string{"cluster": "prod"})
		if err != nil || strings.Contains(stderr, "no effect") {
			t.Fatalf("checkPourVars() = %v, stderr %q; want nil and no warning", err, stderr)
		}
	})
}

//go:build cgo

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/storage/dolt"
	"github.com/steveyegge/beads/internal/types"
)

func pourParentIssue(t *testing.T, ctx context.Context, s *dolt.DoltStore, issue *types.Issue) *types.Issue {
	t.Helper()
	issue.Status = types.StatusOpen
	issue.Priority = 2
	if issue.IssueType == "" {
		issue.IssueType = types.TypeTask
	}
	issue.CreatedAt = time.Now()
	if err := s.CreateIssue(ctx, issue, "test"); err != nil {
		t.Fatalf("create %q: %v", issue.Title, err)
	}
	return issue
}

func pourParentEdge(t *testing.T, ctx context.Context, s *dolt.DoltStore, child, parent string) {
	t.Helper()
	dep := &types.Dependency{IssueID: child, DependsOnID: parent, Type: types.DepParentChild}
	if err := s.AddDependency(ctx, dep, "test"); err != nil {
		t.Fatalf("parent-child %s -> %s: %v", child, parent, err)
	}
}

func TestResolvePourParent(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, filepath.Join(t.TempDir(), ".beads", "beads.db"))

	bug := pourParentIssue(t, ctx, s, &types.Issue{Title: "A bug", IssueType: types.TypeBug})
	wisp := pourParentIssue(t, ctx, s, &types.Issue{Title: "A wisp", Ephemeral: true})

	proto := pourParentIssue(t, ctx, s, &types.Issue{Title: "Proto", IssueType: types.TypeEpic, Labels: []string{MoleculeLabel}})
	step := pourParentIssue(t, ctx, s, &types.Issue{Title: "Unlabeled step"})
	pourParentEdge(t, ctx, s, step.ID, proto.ID)
	deep := pourParentIssue(t, ctx, s, &types.Issue{Title: "Step of a step"})
	pourParentEdge(t, ctx, s, deep.ID, step.ID)
	dotted := pourParentIssue(t, ctx, s, &types.Issue{ID: proto.ID + ".9", Title: "Dotted child, no edge"})
	template := pourParentIssue(t, ctx, s, &types.Issue{Title: "Template without label", IsTemplate: true})

	t.Run("unset", func(t *testing.T) {
		got, err := resolvePourParent(ctx, s, "")
		if err != nil || got != "" {
			t.Fatalf("resolvePourParent(\"\") = %q, %v; want \"\", nil", got, err)
		}
	})

	t.Run("plain_issue", func(t *testing.T) {
		got, err := resolvePourParent(ctx, s, bug.ID)
		if err != nil || got != bug.ID {
			t.Fatalf("resolvePourParent(%s) = %q, %v; want %q, nil", bug.ID, got, err, bug.ID)
		}
	})

	refusals := []struct {
		name, arg, want string
	}{
		{"missing", "test-doesnotexist", "resolving parent test-doesnotexist"},
		{"abbreviated", bug.ID[:len(bug.ID)-1], "resolving parent"},
		{"wisp", wisp.ID, "is a wisp"},
		{"proto_root", proto.ID, "part of proto " + proto.ID},
		{"unlabeled_step", step.ID, "part of proto " + proto.ID},
		{"deep_descendant", deep.ID, "part of proto " + proto.ID},
		{"dotted_child", dotted.ID, "part of proto " + proto.ID},
		{"template_flag_only", template.ID, "part of proto " + template.ID},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePourParent(ctx, s, tc.arg)
			if err == nil {
				t.Fatalf("resolvePourParent(%s) = %q, want a refusal", tc.arg, got)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestPourCloneOptionsParentEdge checks the direct route end to end below the
// CLI: the poured root carries a parent-child edge to the parent, and only the
// root does.
func TestPourCloneOptionsParentEdge(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, filepath.Join(t.TempDir(), ".beads", "beads.db"))
	bug := pourParentIssue(t, ctx, s, &types.Issue{Title: "A bug", IssueType: types.TypeBug})

	root := &types.Issue{ID: "fix-run", Title: "fix-run", IssueType: types.TypeEpic, IsTemplate: true}
	repro := &types.Issue{ID: "fix-run.repro", Title: "Reproduce", IssueType: types.TypeTask, IsTemplate: true}
	subgraph := &TemplateSubgraph{
		Root:         root,
		Issues:       []*types.Issue{root, repro},
		Dependencies: []*types.Dependency{{IssueID: repro.ID, DependsOnID: root.ID, Type: types.DepParentChild}},
		IssueMap:     map[string]*types.Issue{root.ID: root, repro.ID: repro},
	}

	result, err := spawnMoleculeWithOptions(ctx, s, subgraph, pourCloneOptions(nil, "", bug.ID))
	if err != nil {
		t.Fatalf("spawn with parent: %v", err)
	}

	children, err := s.GetDependents(ctx, bug.ID)
	if err != nil {
		t.Fatalf("dependents of %s: %v", bug.ID, err)
	}
	if len(children) != 1 || children[0].ID != result.NewEpicID {
		t.Fatalf("dependents of %s = %d issues, want only the poured root %s", bug.ID, len(children), result.NewEpicID)
	}
	deps, err := s.GetDependencyRecords(ctx, result.NewEpicID)
	if err != nil {
		t.Fatalf("deps of root: %v", err)
	}
	if len(deps) != 1 || deps[0].DependsOnID != bug.ID || deps[0].Type != types.DepParentChild {
		t.Fatalf("root deps = %+v, want one parent-child edge to %s", deps, bug.ID)
	}
}

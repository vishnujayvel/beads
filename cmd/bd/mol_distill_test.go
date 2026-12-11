package main

import (
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// TestApplyReplacementsWordBoundary verifies that distill's variable
// substitution uses word boundaries to avoid corrupting unrelated text
// that contains the replacement value as a substring.
//
// Regression for: bd mol distill substituting "4" (from --var new_routes=4)
// previously turned "return 404" into "return {{new_routes}}0{{new_routes}}"
// because strings.ReplaceAll has no notion of token boundaries.
func TestApplyReplacementsWordBoundary(t *testing.T) {
	tests := []struct {
		name         string
		issueTitle   string
		replacements map[string]string // map[VALUE]VARNAME — matches subgraphToFormula's caller convention
		want         string
	}{
		{
			name:         "digit_substring_404_not_corrupted",
			issueTitle:   "return 404",
			replacements: map[string]string{"4": "new_routes"},
			want:         "return 404",
		},
		{
			name:         "date_component_not_corrupted",
			issueTitle:   "2026-04-08",
			replacements: map[string]string{"4": "new_routes"},
			want:         "2026-04-08",
		},
		{
			name:         "word_substring_cached_not_corrupted",
			issueTitle:   "cached content",
			replacements: map[string]string{"cache": "domain_name"},
			want:         "cached content",
		},
		{
			name:         "clean_whole_word_still_replaces",
			issueTitle:   "the cache domain",
			replacements: map[string]string{"cache": "domain_name"},
			want:         "the {{domain_name}} domain",
		},
		{
			name:         "clean_whole_number_still_replaces",
			issueTitle:   "process 4 items",
			replacements: map[string]string{"4": "new_routes"},
			want:         "process {{new_routes}} items",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			subgraph := &TemplateSubgraph{
				Root: &types.Issue{ID: "root", Title: "Root"},
				Issues: []*types.Issue{
					{ID: "root", Title: "Root"},
					{ID: "step", Title: tt.issueTitle},
				},
			}
			result := subgraphToFormula(subgraph, "test-formula", tt.replacements)
			if result == nil {
				t.Fatal("subgraphToFormula returned nil")
			}
			if len(result.Steps) != 1 {
				t.Fatalf("expected 1 step, got %d", len(result.Steps))
			}
			if got := result.Steps[0].Title; got != tt.want {
				t.Errorf("Steps[0].Title = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestDistillRootTitleAndDescription checks which root fields distill writes:
// only those pour would otherwise fill differently from the epic.
func TestDistillRootTitleAndDescription(t *testing.T) {
	tests := []struct {
		name         string
		rootTitle    string
		rootDesc     string
		replacements map[string]string
		wantTitle    string
		wantDesc     string
	}{
		{
			name:      "title_differs_from_formula_name",
			rootTitle: "Release v1.2",
			rootDesc:  "Ship it",
			wantTitle: "Release v1.2",
		},
		{
			name:      "title_equals_formula_name",
			rootTitle: "release-flow",
			rootDesc:  "Ship it",
		},
		{
			name:      "empty_title",
			rootTitle: "",
		},
		{
			name:         "var_only_in_root_title",
			rootTitle:    "003-checkout (speckit)",
			replacements: map[string]string{"003-checkout": "feature"},
			wantTitle:    "{{feature}} (speckit)",
		},
		{
			name:         "title_var_covers_whole_title",
			rootTitle:    "Fix login",
			replacements: map[string]string{"Fix login": "title"},
		},
		{
			name:         "title_var_covers_part_of_title",
			rootTitle:    "Fix login now",
			replacements: map[string]string{"Fix login": "title"},
			wantTitle:    "{{title}} now",
		},
		{
			name:         "desc_var_covers_part_of_description",
			rootTitle:    "release-flow",
			rootDesc:     "Notes: tag v2",
			replacements: map[string]string{"v2": "desc"},
			wantDesc:     "Notes: tag {{desc}}",
		},
		{
			name:         "desc_var_covers_whole_description",
			rootTitle:    "release-flow",
			rootDesc:     "tag v2",
			replacements: map[string]string{"tag v2": "desc"},
		},
		{
			name:         "title_var_not_in_title_keeps_title_var",
			rootTitle:    "Release v1.2",
			replacements: map[string]string{"login": "title"},
		},
		{
			name:         "desc_var_not_in_description_keeps_desc_var",
			rootTitle:    "release-flow",
			rootDesc:     "Ship it",
			replacements: map[string]string{"login": "desc"},
		},
		{
			name:         "desc_var_with_empty_description",
			rootTitle:    "release-flow",
			replacements: map[string]string{"x": "desc"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := &types.Issue{ID: "root", Title: tt.rootTitle, Description: tt.rootDesc}
			subgraph := &TemplateSubgraph{Root: root, Issues: []*types.Issue{root}}
			f := subgraphToFormula(subgraph, "release-flow", tt.replacements)
			if f.RootTitle != tt.wantTitle {
				t.Errorf("RootTitle = %q, want %q", f.RootTitle, tt.wantTitle)
			}
			if f.RootDescription != tt.wantDesc {
				t.Errorf("RootDescription = %q, want %q", f.RootDescription, tt.wantDesc)
			}
		})
	}
}

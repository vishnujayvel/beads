package main

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/types"
	"github.com/steveyegge/beads/internal/workapi"
	"github.com/steveyegge/beads/issueops"
)

// hiddenIDsFakeReader answers List from a fixed row set: the default request
// hides closed and pinned rows, an AllFlag request does not, and IDFilter
// keeps the named ids. It records every List request it served.
type hiddenIDsFakeReader struct {
	rows  []*types.Issue
	err   error
	calls []issueops.ListRequest
}

func (f *hiddenIDsFakeReader) Ready(context.Context, issueops.ReadyRequest) (issueops.IssuePage, error) {
	return issueops.IssuePage{}, errors.New("unused")
}

func (f *hiddenIDsFakeReader) Get(context.Context, issueops.GetRequest) (*issueops.IssueDetails, error) {
	return nil, errors.New("unused")
}

func (f *hiddenIDsFakeReader) List(_ context.Context, req issueops.ListRequest) (issueops.IssuePage, error) {
	f.calls = append(f.calls, req)
	if f.err != nil {
		return issueops.IssuePage{}, f.err
	}
	named := map[string]bool{}
	for _, id := range strings.Split(req.IDFilter, ",") {
		named[strings.ToLower(strings.TrimSpace(id))] = true
	}
	page := issueops.IssuePage{Items: []*types.IssueWithCounts{}}
	for _, row := range f.rows {
		if !named[strings.ToLower(row.ID)] {
			continue
		}
		if !req.AllFlag && (row.Status == types.StatusClosed || row.Status == types.StatusPinned || row.Pinned) {
			continue
		}
		page.Items = append(page.Items, &types.IssueWithCounts{Issue: row})
	}
	return page, nil
}

func hiddenIDsFixture() *hiddenIDsFakeReader {
	return &hiddenIDsFakeReader{rows: []*types.Issue{
		{ID: "bd-open", Status: types.StatusOpen},
		{ID: "bd-closed", Status: types.StatusClosed},
		{ID: "bd-pinned", Status: types.StatusOpen, Pinned: true},
	}}
}

func hiddenIDs(rows []*types.IssueWithCounts) []string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	return ids
}

// TestListIDsHiddenByDefaultStatusNamesTheClosedID pins GH#7286 finding 1:
// a closed id and an unknown id both list as empty, and only the closed one
// (and the pinned one, also hidden by default) is reported.
func TestListIDsHiddenByDefaultStatusNamesTheClosedID(t *testing.T) {
	rd := hiddenIDsFixture()
	limit := 50
	req := issueops.ListRequest{
		IDFilter:        "bd-open, bd-closed,bd-nope,bd-pinned",
		Limit:           &limit,
		IncludeComments: true,
		// Filters the probe must keep, or it would name rows they exclude.
		IssueType:     "task",
		ParentID:      "bd-epic",
		LabelsAny:     []string{"backend"},
		ExcludeStatus: []string{"blocked"},
		NoPinnedFlag:  true,
		SortBy:        "priority",
		MaxRows:       100,
	}
	page, err := rd.List(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	hidden := listIDsHiddenByDefaultStatus(context.Background(), rd, req, page)
	if got := strings.Join(hiddenIDs(hidden), ","); got != "bd-closed,bd-pinned" {
		t.Fatalf("hidden = %q, want bd-closed,bd-pinned", got)
	}

	want := req
	want.AllFlag = true
	want.IDFilter = "bd-closed,bd-nope,bd-pinned"
	unlimited := 0
	want.Limit = &unlimited
	want.SkipCounts = true
	want.IncludeComments = false
	if probe := rd.calls[len(rd.calls)-1]; !reflect.DeepEqual(probe, want) {
		t.Errorf("probe request differs from the listing's beyond the five probe fields:\n got %+v\nwant %+v", probe, want)
	}
}

// TestListDefaultStatusExclusionAppliesAgreesWithBuildListFilter keeps the
// guard in step with the arm of workapi.BuildListFilter that adds the default
// exclusions: the hint may only speak when that arm ran.
func TestListDefaultStatusExclusionAppliesAgreesWithBuildListFilter(t *testing.T) {
	cases := map[string]issueops.ListRequest{
		"default":      {},
		"status open":  {Status: "open"},
		"status all":   {Status: "all"},
		"status multi": {Status: "open,closed"},
		"all":          {AllFlag: true},
		"pinned":       {PinnedFlag: true},
		"no-pinned":    {NoPinnedFlag: true},
		"exclude":      {ExcludeStatus: []string{"blocked"}},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			req.IDFilter = "bd-1"
			filter, err := workapi.BuildListFilter(req, workapi.ListConfig{})
			if err != nil {
				t.Fatal(err)
			}
			builderExcludes := slices.Contains(filter.ExcludeStatus, types.StatusClosed)
			if got := listDefaultStatusExclusionApplies(req); got != builderExcludes {
				t.Errorf("listDefaultStatusExclusionApplies = %v, BuildListFilter excludes closed = %v", got, builderExcludes)
			}
		})
	}
}

// TestListIDsHiddenByDefaultStatusStaysQuiet covers every request whose page
// could miss a named id for a reason other than the default exclusions, and
// the requests with nothing to report. None may probe or report.
func TestListIDsHiddenByDefaultStatusStaysQuiet(t *testing.T) {
	ts := time.Now()
	prio := 1
	cases := map[string]issueops.ListRequest{
		"no --id":         {},
		"--status":        {IDFilter: "bd-closed", Status: "open"},
		"--all":           {IDFilter: "bd-closed", AllFlag: true},
		"--ready":         {IDFilter: "bd-closed", ReadyFlag: true},
		"--pinned":        {IDFilter: "bd-closed", PinnedFlag: true},
		"--offset":        {IDFilter: "bd-closed", Offset: 1},
		"after id":        {IDFilter: "bd-closed", AfterID: "bd-a"},
		"after created":   {IDFilter: "bd-closed", AfterCreatedAt: &ts},
		"after priority":  {IDFilter: "bd-closed", AfterPriority: &prio},
		"only unknown id": {IDFilter: "bd-nope"},
		"all shown":       {IDFilter: "bd-open"},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			rd := hiddenIDsFixture()
			page, _ := rd.List(context.Background(), req)
			before := len(rd.calls)
			if hidden := listIDsHiddenByDefaultStatus(context.Background(), rd, req, page); len(hidden) != 0 {
				t.Fatalf("hidden = %v, want none", hiddenIDs(hidden))
			}
			if name != "only unknown id" && len(rd.calls) != before {
				t.Errorf("probed %d times, want no probe", len(rd.calls)-before)
			}
		})
	}

	t.Run("truncated page", func(t *testing.T) {
		rd := hiddenIDsFixture()
		page := issueops.IssuePage{Items: []*types.IssueWithCounts{}, HasMore: true}
		if hidden := listIDsHiddenByDefaultStatus(context.Background(), rd, issueops.ListRequest{IDFilter: "bd-closed"}, page); len(hidden) != 0 {
			t.Fatalf("hidden = %v, want none on a truncated page", hiddenIDs(hidden))
		}
		if len(rd.calls) != 0 {
			t.Errorf("probed a truncated page")
		}
	})
}

// TestListIDsHiddenByDefaultStatusIgnoresARowAlreadyShown: the shown set, not
// the missing-id list, decides, so a probe that finds a listed row again (here
// through a case-insensitive fake) never reports it.
func TestListIDsHiddenByDefaultStatusIgnoresARowAlreadyShown(t *testing.T) {
	rd := hiddenIDsFixture()
	req := issueops.ListRequest{IDFilter: "BD-OPEN"}
	page, _ := rd.List(context.Background(), req)
	if len(page.Items) != 1 {
		t.Fatalf("fixture page = %d rows, want 1", len(page.Items))
	}
	if hidden := listIDsHiddenByDefaultStatus(context.Background(), rd, req, page); len(hidden) != 0 {
		t.Fatalf("hidden = %v, want none", hiddenIDs(hidden))
	}
}

// TestListIDsHiddenByDefaultStatusSwallowsAProbeFailure: the probe is a
// courtesy, so its failure answers no hint rather than failing the listing.
func TestListIDsHiddenByDefaultStatusSwallowsAProbeFailure(t *testing.T) {
	rd := hiddenIDsFixture()
	req := issueops.ListRequest{IDFilter: "bd-closed"}
	page, _ := rd.List(context.Background(), req)
	rd.err = errors.New("boom")
	if hidden := listIDsHiddenByDefaultStatus(context.Background(), rd, req, page); hidden != nil {
		t.Fatalf("hidden = %v, want nil after a failed probe", hiddenIDs(hidden))
	}
}

func TestListHiddenIDsHintText(t *testing.T) {
	one := []*types.IssueWithCounts{{Issue: &types.Issue{ID: "bd-1", Status: types.StatusClosed}}}
	if got, want := listHiddenIDsHintText(one), "bd-1 (closed) matches --id but is hidden by the default status and pinned filters. Use --all to include it."; got != want {
		t.Errorf("one:\n got %q\nwant %q", got, want)
	}
	two := append(one, &types.IssueWithCounts{Issue: &types.Issue{ID: "bd-2", Status: types.StatusOpen, Pinned: true}})
	if got, want := listHiddenIDsHintText(two), "2 issues match --id but are hidden by the default status and pinned filters: bd-1 (closed), bd-2 (open, pinned). Use --all to include them."; got != want {
		t.Errorf("two:\n got %q\nwant %q", got, want)
	}
}

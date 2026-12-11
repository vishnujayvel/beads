//go:build cgo

package main

import (
	"os"
	"slices"
	"testing"
)

// TestEmbeddedUpdateStatusPinnedReachesThePinnedFilters pins that a bead pinned
// with `bd update --status pinned` is what `bd list --pinned`, `bd list
// --no-pinned` and the `pinned=` query predicate call pinned, and that moving it
// out of status pinned unpins it for them again (GH#5884). Those filters read
// the pinned flag, and the status transition keeps the flag in step.
func TestEmbeddedUpdateStatusPinnedReachesThePinnedFilters(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt integration tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)
	dir, _, _ := bdInit(t, bd, "--prefix", "pn")

	plain := bdCreateSilent(t, bd, dir, "plain open bead")
	bead := bdCreateSilent(t, bd, dir, "pinned by status")
	wisp := bdCreateSilent(t, bd, dir, "pinned wisp", "--ephemeral")

	listIDs := func(args ...string) []string {
		t.Helper()
		ids := listIssueIDs(bdListJSON(t, bd, dir, args...))
		slices.Sort(ids)
		return ids
	}
	queryIDs := func(q string) []string {
		t.Helper()
		var ids []string
		for _, r := range bdQueryJSON(t, bd, dir, q) {
			ids = append(ids, r["id"].(string))
		}
		slices.Sort(ids)
		return ids
	}
	sorted := func(ids ...string) []string {
		slices.Sort(ids)
		return ids
	}
	type check struct {
		name string
		got  func() []string
		want []string
	}
	run := func(t *testing.T, checks []check) {
		t.Helper()
		for _, c := range checks {
			if got := c.got(); !slices.Equal(got, c.want) {
				t.Errorf("%s: got %v, want %v", c.name, got, c.want)
			}
		}
	}

	bdUpdate(t, bd, dir, bead, "--status", "pinned")
	bdUpdate(t, bd, dir, wisp, "--status", "pinned")
	t.Run("pinned by status", func(t *testing.T) {
		run(t, []check{
			{"list --pinned", func() []string { return listIDs("--pinned") }, []string{bead}},
			{"list --pinned --include-ephemeral", func() []string { return listIDs("--pinned", "--include-ephemeral") }, sorted(bead, wisp)},
			{"list --all --no-pinned", func() []string { return listIDs("--all", "--no-pinned") }, []string{plain}},
			// bd query reads the wisp plane too.
			{"query pinned=true", func() []string { return queryIDs("pinned=true") }, sorted(bead, wisp)},
			{"query pinned=false", func() []string { return queryIDs("pinned=false") }, []string{plain}},
			// An OR query runs the in-memory predicate instead of the SQL filter.
			{"query pinned=true OR title=zzz", func() []string { return queryIDs("pinned=true OR title=zzz") }, sorted(bead, wisp)},
			{"list (default)", func() []string { return listIDs() }, []string{plain}},
			{"list --status pinned", func() []string { return listIDs("--status", "pinned") }, []string{bead}},
		})
	})

	bdUpdate(t, bd, dir, bead, "--status", "open")
	t.Run("unpinned by status", func(t *testing.T) {
		run(t, []check{
			{"list --pinned", func() []string { return listIDs("--pinned") }, nil},
			{"list --all --no-pinned", func() []string { return listIDs("--all", "--no-pinned") }, sorted(plain, bead)},
			{"query pinned=true", func() []string { return queryIDs("pinned=true") }, []string{wisp}},
			{"list (default)", func() []string { return listIDs() }, sorted(plain, bead)},
		})
	})
}

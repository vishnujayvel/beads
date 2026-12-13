//go:build cgo

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// TestProxiedServerPrefixlessIDMutations guards GH#8692 for update, tag,
// unclaim, heartbeat, dep (relate and unrelate too), delete and link on a
// proxied server: each takes the prefixless form of an id, as its direct
// route does, and acts on the canonical id.
func TestProxiedServerPrefixlessIDMutations(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newSharedProxiedProject(t, bd, "pfr")
	bare := func(id string) string {
		t.Helper()
		b := strings.TrimPrefix(id, "pfr-")
		if b == id {
			t.Fatalf("id %q does not carry the pfr- prefix", id)
		}
		return b
	}
	run := func(t *testing.T, args ...string) string {
		t.Helper()
		stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, args...)
		if err != nil {
			t.Fatalf("bd %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout, stderr)
		}
		return stdout
	}
	create := func(title string, extra ...string) (*types.Issue, string) {
		issue := bdProxiedCreate(t, bd, p.dir, append([]string{title, "--type", "task"}, extra...)...)
		return issue, bare(issue.ID)
	}
	// edgesOf is the raw stored edge records of id (the batch shape, which
	// typing the id twice selects), so a test can tell the canonical target
	// from one stored as typed.
	edgesOf := func(t *testing.T, id string) string {
		t.Helper()
		return run(t, "dep", "list", id, id, "--json")
	}

	t.Run("update", func(t *testing.T) {
		issue, hash := create("Update me")
		if out := run(t, "update", hash, "--title", "Updated"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd update %s should name %s:\n%s", hash, issue.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Title != "Updated" {
			t.Errorf("title = %q, want Updated", got.Title)
		}
		if msg := readDoltLogTopMessage(t, openProxiedDB(t, p)); msg != "bd: update "+issue.ID {
			t.Errorf("dolt commit message = %q, want %q", msg, "bd: update "+issue.ID)
		}
	})

	t.Run("update_wisp", func(t *testing.T) {
		wisp, hash := create("Update wisp", "--ephemeral")
		run(t, "update", hash, "--priority", "0")
		if got := bdProxiedShow(t, bd, p.dir, wisp.ID); got.Priority != 0 {
			t.Errorf("wisp priority = %d, want 0", got.Priority)
		}
	})

	t.Run("update_if_revision", func(t *testing.T) {
		issue, hash := create("Guarded update")
		rev := currentRevisionOfProxied(t, bd, p.dir, issue.ID)
		run(t, "update", hash, "--if-revision", strconv.FormatInt(rev, 10), "--title", "Guarded")
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Title != "Guarded" {
			t.Errorf("title after guarded update = %q, want Guarded", got.Title)
		}
	})

	t.Run("update_json_names_canonical_id", func(t *testing.T) {
		issue, hash := create("Update me as JSON")
		if out := run(t, "update", hash, "--priority", "1", "--json"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd update %s --json should carry id %s:\n%s", hash, issue.ID, out)
		}
	})

	t.Run("tag", func(t *testing.T) {
		issue, hash := create("Tag me")
		if out := run(t, "tag", hash, "prefixless"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd tag %s should name %s:\n%s", hash, issue.ID, out)
		}
		if out := run(t, "tag", hash, "second", "--json"); !strings.Contains(out, `"`+issue.ID+`"`) {
			t.Errorf("bd tag %s --json should carry id %s:\n%s", hash, issue.ID, out)
		}
		got := bdProxiedShow(t, bd, p.dir, issue.ID)
		if !slices.Contains(got.Labels, "prefixless") {
			t.Errorf("labels = %v, want prefixless", got.Labels)
		}
	})

	t.Run("claim_heartbeat_unclaim", func(t *testing.T) {
		issue, hash := create("Lease me")
		run(t, "--actor", "worker-8", "update", hash, "--claim")
		if out := run(t, "--actor", "worker-8", "heartbeat", hash); !strings.Contains(out, issue.ID) {
			t.Errorf("bd heartbeat %s should name %s:\n%s", hash, issue.ID, out)
		}
		if out := run(t, "--actor", "worker-8", "unclaim", hash); !strings.Contains(out, "Unclaimed "+issue.ID) {
			t.Errorf("bd unclaim %s should report %s:\n%s", hash, issue.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Assignee != "" || got.Status != types.StatusOpen {
			t.Errorf("after unclaim: assignee %q, status %s; want unassigned and open", got.Assignee, got.Status)
		}
	})

	t.Run("dep_add_list_remove", func(t *testing.T) {
		from, fromHash := create("Dep source")
		to, toHash := create("Dep target")
		if out := run(t, "dep", "add", fromHash, toHash, "--json"); !strings.Contains(out, `"`+from.ID+`"`) || !strings.Contains(out, `"`+to.ID+`"`) {
			t.Errorf("bd dep add %s %s --json should name %s and %s:\n%s", fromHash, toHash, from.ID, to.ID, out)
		}
		edges := edgesOf(t, from.ID)
		if !strings.Contains(edges, `"`+to.ID+`"`) || strings.Contains(edges, `"`+toHash+`"`) {
			t.Fatalf("the stored edge should name %s, not %s:\n%s", to.ID, toHash, edges)
		}
		if out := run(t, "dep", "list", fromHash); !strings.Contains(out, to.ID) {
			t.Errorf("bd dep list %s should list %s:\n%s", fromHash, to.ID, out)
		}
		if out := run(t, "dep", "remove", fromHash, toHash); !strings.Contains(out, "Removed dependency") {
			t.Errorf("bd dep remove %s %s should remove the edge:\n%s", fromHash, toHash, out)
		}
		if edges := edgesOf(t, from.ID); strings.Contains(edges, to.ID) {
			t.Errorf("edge %s -> %s survived dep remove:\n%s", from.ID, to.ID, edges)
		}
	})

	t.Run("link", func(t *testing.T) {
		from, fromHash := create("Link source")
		to, toHash := create("Link target")
		if out := run(t, "link", fromHash, toHash); !strings.Contains(out, from.ID) || !strings.Contains(out, to.ID) {
			t.Errorf("bd link %s %s should name %s and %s:\n%s", fromHash, toHash, from.ID, to.ID, out)
		}
		edges := edgesOf(t, from.ID)
		if !strings.Contains(edges, `"`+to.ID+`"`) || strings.Contains(edges, `"`+toHash+`"`) {
			t.Fatalf("the stored edge should name %s, not %s:\n%s", to.ID, toHash, edges)
		}
	})

	t.Run("link_refuses_a_prefixless_target_that_names_nothing", func(t *testing.T) {
		from, fromHash := create("Link source, missing target")
		_, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "link", fromHash, "zzzz998")
		if err == nil || !strings.Contains(stderr, "no issue found matching") {
			t.Errorf("bd link %s zzzz998: err = %v, want a refusal\nstderr:\n%s", fromHash, err, stderr)
		}
		if edges := edgesOf(t, from.ID); strings.Contains(edges, "zzzz998") {
			t.Errorf("a missing prefixless link target was stored:\n%s", edges)
		}
	})

	t.Run("relate_and_unrelate", func(t *testing.T) {
		a, aHash := create("Relate a")
		b, bHash := create("Relate b")
		if out := run(t, "dep", "relate", aHash, bHash); !strings.Contains(out, a.ID) || !strings.Contains(out, b.ID) {
			t.Errorf("bd dep relate %s %s should name %s and %s:\n%s", aHash, bHash, a.ID, b.ID, out)
		}
		if edges := edgesOf(t, a.ID); !strings.Contains(edges, `"`+b.ID+`"`) || strings.Contains(edges, `"`+bHash+`"`) {
			t.Fatalf("the relates-to edge should name %s, not %s:\n%s", b.ID, bHash, edges)
		}
		run(t, "dep", "unrelate", aHash, bHash)
		if edges := edgesOf(t, a.ID); strings.Contains(edges, b.ID) {
			t.Errorf("relates-to %s -> %s survived unrelate:\n%s", a.ID, b.ID, edges)
		}
	})

	t.Run("dep_blocks", func(t *testing.T) {
		blocker, blockerHash := create("Blocker")
		blocked, blockedHash := create("Blocked")
		if out := run(t, "dep", blockerHash, "--blocks", blockedHash, "--json"); !strings.Contains(out, `"`+blocker.ID+`"`) || !strings.Contains(out, `"`+blocked.ID+`"`) {
			t.Errorf("bd dep %s --blocks %s --json should name %s and %s:\n%s", blockerHash, blockedHash, blocker.ID, blocked.ID, out)
		}
		if edges := edgesOf(t, blocked.ID); !strings.Contains(edges, `"`+blocker.ID+`"`) {
			t.Errorf("bd dep %s --blocks %s should store %s -> %s:\n%s", blockerHash, blockedHash, blocked.ID, blocker.ID, edges)
		}
	})

	t.Run("dep_add_file", func(t *testing.T) {
		from, fromHash := create("Bulk source")
		to, toHash := create("Bulk target")
		file := filepath.Join(t.TempDir(), "deps.jsonl")
		line := `{"issue_id":"` + fromHash + `","depends_on_id":"` + toHash + `","type":"blocks"}` + "\n"
		if err := os.WriteFile(file, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, "dep", "add", "--file", file)
		if edges := edgesOf(t, from.ID); !strings.Contains(edges, `"`+to.ID+`"`) {
			t.Errorf("bd dep add --file should store %s -> %s:\n%s", from.ID, to.ID, edges)
		}
	})

	t.Run("dep_remove_prefers_stored_target", func(t *testing.T) {
		// GH#5005: a target the source's edges store as typed is removed as
		// typed, never resolved to the qualified edge beside it.
		from, fromHash := create("Legacy source")
		to, toHash := create("Legacy target")
		run(t, "dep", "add", from.ID, to.ID)
		if _, err := openProxiedDB(t, p).ExecContext(t.Context(),
			"INSERT INTO dependencies (id, issue_id, depends_on_external, type, created_at, created_by, metadata) VALUES (UUID(), ?, ?, 'blocks', NOW(), 'tester', '{}')",
			from.ID, toHash); err != nil {
			t.Fatalf("seed the bare-id edge: %v", err)
		}
		run(t, "dep", "remove", fromHash, toHash)
		edges := edgesOf(t, from.ID)
		if strings.Contains(edges, `"`+toHash+`"`) || !strings.Contains(edges, `"`+to.ID+`"`) {
			t.Errorf("bd dep remove %s %s should take the bare row and keep %s:\n%s", fromHash, toHash, to.ID, edges)
		}
	})

	t.Run("dep_cross_prefix_target_is_stored_as_typed", func(t *testing.T) {
		from, fromHash := create("Cross-prefix source")
		_, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "dep", "add", fromHash, "xy-zzz9")
		if err != nil || !strings.Contains(stderr, "xy-zzz9") {
			t.Fatalf("bd dep add %s xy-zzz9: err = %v, want a stored edge and an unverified-target warning\nstderr:\n%s", fromHash, err, stderr)
		}
		if edges := edgesOf(t, from.ID); !strings.Contains(edges, `"xy-zzz9"`) {
			t.Errorf("the cross-prefix edge should be stored as typed:\n%s", edges)
		}
	})

	t.Run("dep_refuses_stale_id_that_begins_another", func(t *testing.T) {
		from, _ := create("Stale-id source")
		live := bdProxiedCreate(t, bd, p.dir, "Live", "--type", "task", "--id", "pfr-stal3x")
		run(t, "dep", "add", from.ID, live.ID)
		for _, args := range [][]string{
			{"dep", "add", from.ID, "pfr-stal3"},
			{"dep", "remove", from.ID, "pfr-stal3"},
		} {
			if _, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, args...); err == nil {
				t.Errorf("bd %s should refuse an id that only begins %s\nstderr:\n%s", strings.Join(args, " "), live.ID, stderr)
			}
		}
		if edges := edgesOf(t, from.ID); !strings.Contains(edges, `"`+live.ID+`"`) || strings.Contains(edges, `"pfr-stal3"`) {
			t.Errorf("a stale-id dep write changed the edges of %s:\n%s", from.ID, edges)
		}
	})

	t.Run("delete", func(t *testing.T) {
		issue, hash := create("Delete me")
		bystander, _ := create("Keep me")
		if out := run(t, "delete", hash, issue.ID, "--force", "--json"); !strings.Contains(out, `"`+issue.ID+`"`) || !strings.Contains(out, `"deleted_count": 1`) {
			t.Errorf("bd delete %s %s --force --json should delete %s once:\n%s", hash, issue.ID, issue.ID, out)
		}
		if _, _, err := bdProxiedRunBuffers(t, bd, p.dir, "show", issue.ID); err == nil {
			t.Errorf("%s still exists after bd delete %s --force", issue.ID, hash)
		}
		if got := bdProxiedShow(t, bd, p.dir, bystander.ID); got.ID != bystander.ID {
			t.Errorf("bystander %s changed: %+v", bystander.ID, got)
		}
	})

	t.Run("delete_hash_beats_longer_sibling", func(t *testing.T) {
		short := bdProxiedCreate(t, bd, p.dir, "Short", "--type", "task", "--id", "pfr-sib1")
		long := bdProxiedCreate(t, bd, p.dir, "Long", "--type", "task", "--id", "pfr-sib12")
		if out := run(t, "delete", "sib1", "--force", "--json"); !strings.Contains(out, `"deleted_count": 1`) || !strings.Contains(out, `"`+short.ID+`"`) {
			t.Errorf("bd delete sib1 --force --json should delete %s alone:\n%s", short.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, long.ID); got.ID != long.ID {
			t.Errorf("bd delete sib1 removed %s", long.ID)
		}
	})

	t.Run("delete_from_file", func(t *testing.T) {
		issue, hash := create("Delete me from a file")
		file := filepath.Join(t.TempDir(), "ids.txt")
		if err := os.WriteFile(file, []byte(hash+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, "delete", "--from-file", file, "--force")
		if _, _, err := bdProxiedRunBuffers(t, bd, p.dir, "show", issue.ID); err == nil {
			t.Errorf("%s survived bd delete --from-file", issue.ID)
		}
	})

	t.Run("delete_preview_names_canonical_id", func(t *testing.T) {
		issue, hash := create("Preview my delete")
		if out := run(t, "delete", hash); !strings.Contains(out, issue.ID) {
			t.Errorf("bd delete %s (preview) should name %s:\n%s", hash, issue.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.ID != issue.ID {
			t.Errorf("a preview deleted %s", issue.ID)
		}
	})

	t.Run("missing_ids_still_report_not_found", func(t *testing.T) {
		for _, args := range [][]string{
			{"update", "zzzz999", "--title", "x"},
			{"tag", "zzzz999", "x"},
			{"heartbeat", "zzzz999"},
			{"unclaim", "zzzz999"},
			{"delete", "zzzz999", "--force"},
		} {
			_, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, args...)
			if err == nil || !strings.Contains(stderr, "zzzz999") || !strings.Contains(strings.ToLower(stderr), "not found") {
				t.Errorf("bd %s: err = %v, want a not-found failure\nstderr:\n%s", strings.Join(args, " "), err, stderr)
			}
		}
		// A prefixless target that names nothing is refused, as on the
		// direct route, never stored as an unverified external edge.
		from, fromHash := create("Missing-target source")
		for _, args := range [][]string{
			{"dep", "add", fromHash, "zzzz999"},
			{"dep", "zzzz999", "--blocks", fromHash},
		} {
			_, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, args...)
			if err == nil || !strings.Contains(stderr, "no issue found") {
				t.Errorf("bd %s: err = %v, want the no-issue-found refusal\nstderr:\n%s", strings.Join(args, " "), err, stderr)
			}
		}
		if edges := edgesOf(t, from.ID); strings.Contains(edges, "zzzz999") {
			t.Errorf("a missing prefixless target was stored:\n%s", edges)
		}
	})
}

// TestProxiedServerAmbiguousPartialIDMutations pins the refusal half for
// the same routes: an id two issues share changes neither, delete and the dep
// writers refuse any abbreviation (one id's or two's) under the exact rule, and
// no dep edge is stored for a refused endpoint.
func TestProxiedServerAmbiguousPartialIDMutations(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newSharedProxiedProject(t, bd, "amr")
	one := bdProxiedCreate(t, bd, p.dir, "Twin one", "--type", "task", "--id", "amr-qq1")
	two := bdProxiedCreate(t, bd, p.dir, "Twin two", "--type", "task", "--id", "amr-qq2")
	other := bdProxiedCreate(t, bd, p.dir, "Other", "--type", "task", "--id", "amr-oth1")
	const abbrev = "valid abbreviation, but exact-match resolution is required"

	rev := strconv.FormatInt(currentRevisionOfProxied(t, bd, p.dir, one.ID), 10)
	bulk := filepath.Join(t.TempDir(), "deps.jsonl")
	if err := os.WriteFile(bulk, []byte(`{"issue_id":"`+other.ID+`","depends_on_id":"qq"}`+"\n"+`{"issue_id":"qq","depends_on_id":"`+other.ID+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"update":             {args: []string{"update", "qq", "--title", "x"}, want: "ambiguous"},
		"update_if_revision": {args: []string{"update", "qq", "--if-revision", rev, "--title", "x"}, want: "precondition failed"},
		"update_claim":       {args: []string{"update", "qq", "--claim"}, want: "ambiguous"},
		"tag":                {args: []string{"tag", "qq", "x"}, want: "ambiguous"},
		"heartbeat":          {args: []string{"heartbeat", "qq"}, want: "ambiguous"},
		"unclaim":            {args: []string{"unclaim", "qq"}, want: "ambiguous"},
		"dep_add_source":     {args: []string{"dep", "add", "qq", other.ID}, want: abbrev},
		"dep_add_target":     {args: []string{"dep", "add", other.ID, "qq"}, want: abbrev},
		"dep_blocks":         {args: []string{"dep", "qq", "--blocks", other.ID}, want: abbrev},
		"dep_add_file_line1": {args: []string{"dep", "add", "--file", bulk}, want: "line 1: resolving dependency ID qq"},
		"dep_add_file_line2": {args: []string{"dep", "add", "--file", bulk}, want: "line 2: resolving issue ID qq"},
		"dep_remove":         {args: []string{"dep", "remove", other.ID, "qq"}, want: abbrev},
		"dep_remove_source":  {args: []string{"dep", "remove", "qq", other.ID}, want: abbrev},
		"dep_list":           {args: []string{"dep", "list", "qq"}, want: "ambiguous"},
		"delete":             {args: []string{"delete", "qq", "--force"}, want: "bd delete needs the full issue id"},
		"delete_if_revision": {args: []string{"delete", "qq", "--force", "--if-revision", rev}, want: "precondition failed"},
		"delete_batch":       {args: []string{"delete", other.ID, "qq", "--force"}, want: "bd delete needs the full issue id"},
		"link_source":        {args: []string{"link", "qq", other.ID}, want: "ambiguous"},
		"link_target":        {args: []string{"link", other.ID, "qq"}, want: "ambiguous"},
		"relate":             {args: []string{"dep", "relate", "qq", other.ID}, want: "ambiguous"},
		"unrelate":           {args: []string{"dep", "unrelate", other.ID, "qq"}, want: "ambiguous"},
	} {
		t.Run(name+"_refuses", func(t *testing.T) {
			stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, tc.args...)
			if err == nil || !strings.Contains(stderr, tc.want) {
				t.Errorf("bd %s: err = %v, want a refusal containing %q\nstdout:\n%s\nstderr:\n%s", strings.Join(tc.args, " "), err, tc.want, stdout, stderr)
			}
		})
	}

	t.Run("dep_list_batch_skips_ambiguous", func(t *testing.T) {
		stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "dep", "list", "qq", other.ID, "--json")
		if err != nil || !strings.Contains(stderr, "warning: resolving qq") {
			t.Errorf("bd dep list qq %s: err = %v, want a skip warning for qq\nstdout:\n%s\nstderr:\n%s", other.ID, err, stdout, stderr)
		}
		// The batch's record shape, as the typed count chose it: an empty
		// list of edge records, not the single-anchor neighbor list.
		if strings.TrimSpace(stdout) != "[]" {
			t.Errorf("bd dep list qq %s --json = %q, want the empty record list", other.ID, stdout)
		}
	})

	t.Run("update_batch_reports_ambiguous_and_updates_the_rest", func(t *testing.T) {
		stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "update", "qq", "oth1", "--title", "Other updated")
		if err == nil || !strings.Contains(stderr, "ambiguous") {
			t.Errorf("bd update qq oth1: err = %v, want a non-zero exit naming the ambiguous id\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		if got := bdProxiedShow(t, bd, p.dir, other.ID); got.Title != "Other updated" {
			t.Errorf("%s title = %q, want the batch's other id updated", other.ID, got.Title)
		}
	})

	t.Run("delete_refuses_abbreviation", func(t *testing.T) {
		single := bdProxiedCreate(t, bd, p.dir, "Single", "--type", "task", "--id", "amr-zz77")
		stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "delete", "zz7", "--force")
		if err == nil || !strings.Contains(stderr, "bd delete needs the full issue id") {
			t.Errorf("bd delete zz7 --force: err = %v, want the abbreviation refusal\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		if got := bdProxiedShow(t, bd, p.dir, single.ID); got.ID != single.ID {
			t.Errorf("bd delete zz7 removed %s", single.ID)
		}
	})

	// A hash two prefixes share is ambiguous under the exact rule too, which
	// the qq twins (an abbreviation) cannot show.
	t.Run("shared_hash_refused_under_exact_rule", func(t *testing.T) {
		xs := bdProxiedCreate(t, bd, p.dir, "Shared hash x", "--type", "task", "--id", "amrx-sh7", "--force")
		ys := bdProxiedCreate(t, bd, p.dir, "Shared hash y", "--type", "task", "--id", "amry-sh7", "--force")
		xrev := strconv.FormatInt(currentRevisionOfProxied(t, bd, p.dir, xs.ID), 10)
		for _, tc := range []struct {
			args []string
			want string
		}{
			{args: []string{"delete", "sh7", "--force"}, want: "ambiguous"},
			{args: []string{"delete", "sh7", "--force", "--if-revision", xrev}, want: "precondition failed"},
			{args: []string{"dep", "add", other.ID, "sh7"}, want: "ambiguous"},
			{args: []string{"dep", "add", "sh7", other.ID}, want: "ambiguous"},
			{args: []string{"dep", "remove", other.ID, "sh7"}, want: "ambiguous"},
		} {
			stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, tc.args...)
			if err == nil || !strings.Contains(stderr, tc.want) {
				t.Errorf("bd %s: err = %v, want a refusal containing %q\nstdout:\n%s\nstderr:\n%s", strings.Join(tc.args, " "), err, tc.want, stdout, stderr)
			}
		}
		for _, id := range []string{xs.ID, ys.ID} {
			if got := bdProxiedShow(t, bd, p.dir, id); got.ID != id {
				t.Errorf("%s was removed", id)
			}
		}
	})

	t.Run("nothing_changed", func(t *testing.T) {
		titles := map[string]string{one.ID: "Twin", two.ID: "Twin", other.ID: "Other"}
		for id, title := range titles {
			got := bdProxiedShow(t, bd, p.dir, id)
			if got.Status != types.StatusOpen || got.Assignee != "" || len(got.Labels) != 0 || got.Priority == 0 || !strings.HasPrefix(got.Title, title) {
				t.Errorf("%s changed: status %s, assignee %q, labels %v, priority %d, title %q", id, got.Status, got.Assignee, got.Labels, got.Priority, got.Title)
			}
		}
		edges, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "dep", "list", one.ID, two.ID, other.ID, "--json")
		if err != nil {
			t.Fatalf("bd dep list: %v\n%s", err, stderr)
		}
		if strings.Contains(edges, "depends_on_id") {
			t.Errorf("an ambiguous dep write stored an edge:\n%s", edges)
		}
	})
}

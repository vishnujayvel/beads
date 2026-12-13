//go:build cgo

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// TestProxiedServerPrefixlessIDWrites guards the write half of GH#8692: on a
// proxied server the prefixless form of an id names the same issue or wisp for
// close, reopen, assign, edit, priority, note, comments, defer, undefer and
// human respond/dismiss, as it does on the direct route.
func TestProxiedServerPrefixlessIDWrites(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newSharedProxiedProject(t, bd, "pfw")
	bare := func(id string) string {
		t.Helper()
		b := strings.TrimPrefix(id, "pfw-")
		if b == id {
			t.Fatalf("id %q does not carry the pfw- prefix", id)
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

	t.Run("close_and_reopen", func(t *testing.T) {
		issue, hash := create("Close me")
		if out := run(t, "close", hash, "--reason", "done"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd close %s should name %s:\n%s", hash, issue.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Status != types.StatusClosed {
			t.Fatalf("status after close = %s, want closed", got.Status)
		}
		if out := run(t, "reopen", hash); !strings.Contains(out, "Reopened "+issue.ID) {
			t.Errorf("bd reopen %s should report %s:\n%s", hash, issue.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Status != types.StatusOpen {
			t.Errorf("status after reopen = %s, want open", got.Status)
		}
	})

	t.Run("close_wisp", func(t *testing.T) {
		wisp, hash := create("Close wisp", "--ephemeral")
		run(t, "close", hash, "--reason", "done")
		if got := bdProxiedShow(t, bd, p.dir, wisp.ID); got.Status != types.StatusClosed {
			t.Errorf("wisp status after close = %s, want closed", got.Status)
		}
	})

	t.Run("close_if_revision", func(t *testing.T) {
		issue, hash := create("Guarded close")
		rev := currentRevisionOfProxied(t, bd, p.dir, issue.ID)
		run(t, "close", hash, "--if-revision", strconv.FormatInt(rev, 10), "--reason", "done")
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Status != types.StatusClosed {
			t.Errorf("status after guarded close = %s, want closed", got.Status)
		}
	})

	t.Run("assign", func(t *testing.T) {
		issue, hash := create("Assign me")
		if out := run(t, "assign", hash, "alice"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd assign %s should name %s:\n%s", hash, issue.ID, out)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Assignee != "alice" {
			t.Errorf("assignee = %q, want alice", got.Assignee)
		}
	})

	t.Run("priority_and_note", func(t *testing.T) {
		issue, hash := create("Tune me")
		if out := run(t, "priority", hash, "0"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd priority %s should name %s:\n%s", hash, issue.ID, out)
		}
		if out := run(t, "note", hash, "a prefixless note"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd note %s should name %s:\n%s", hash, issue.ID, out)
		}
		if msg := readDoltLogTopMessage(t, openProxiedDB(t, p)); msg != "bd: note "+issue.ID {
			t.Errorf("dolt commit message = %q, want %q", msg, "bd: note "+issue.ID)
		}
		got := bdProxiedShow(t, bd, p.dir, issue.ID)
		if got.Priority != 0 || !strings.Contains(got.Notes, "a prefixless note") {
			t.Errorf("after priority/note: priority = %d, notes = %q", got.Priority, got.Notes)
		}
	})

	t.Run("assign_json_names_canonical_id", func(t *testing.T) {
		issue, hash := create("Assign me as JSON")
		out := run(t, "assign", hash, "bob", "--json")
		if !strings.Contains(out, `"id": "`+issue.ID+`"`) && !strings.Contains(out, `"id":"`+issue.ID+`"`) {
			t.Errorf("bd assign %s --json should carry id %s:\n%s", hash, issue.ID, out)
		}
	})

	t.Run("edit", func(t *testing.T) {
		issue, hash := create("Edit me")
		script := filepath.Join(t.TempDir(), "editor.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf 'Edited title' > \"$1\"\n"), 0o755); err != nil { //nolint:gosec // test editor script must be executable
			t.Fatal(err)
		}
		stdout, stderr, err := bdProxiedRunBuffersWithEnv(t, bd, p.dir, []string{"EDITOR=" + script, "VISUAL="}, "edit", hash, "--title")
		if err != nil {
			t.Fatalf("bd edit %s --title: %v\nstdout:\n%s\nstderr:\n%s", hash, err, stdout, stderr)
		}
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Title != "Edited title" {
			t.Errorf("title after edit = %q, want %q", got.Title, "Edited title")
		}
	})

	t.Run("comments", func(t *testing.T) {
		issue, hash := create("Comment on me")
		if out := run(t, "comments", "add", hash, "first"); !strings.Contains(out, issue.ID) {
			t.Errorf("bd comments add %s should name %s:\n%s", hash, issue.ID, out)
		}
		run(t, "comment", hash, "second")
		out := run(t, "comments", hash)
		if !strings.Contains(out, "Comments on "+issue.ID) || !strings.Contains(out, "first") || !strings.Contains(out, "second") {
			t.Errorf("bd comments %s should list both comments on %s:\n%s", hash, issue.ID, out)
		}
	})

	t.Run("defer_and_undefer", func(t *testing.T) {
		issue, hash := create("Defer me")
		run(t, "defer", hash)
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Status != types.StatusDeferred {
			t.Fatalf("status after defer = %s, want deferred", got.Status)
		}
		run(t, "undefer", hash)
		if got := bdProxiedShow(t, bd, p.dir, issue.ID); got.Status != types.StatusOpen {
			t.Errorf("status after undefer = %s, want open", got.Status)
		}
	})

	t.Run("human_respond_and_dismiss", func(t *testing.T) {
		asked, askedHash := create("Ask a human", "--labels", "human")
		if out := run(t, "human", "respond", askedHash, "yes"); !strings.Contains(out, asked.ID) {
			t.Errorf("bd human respond %s should name %s:\n%s", askedHash, asked.ID, out)
		}
		dismissed, dismissedHash := create("Never mind", "--labels", "human")
		run(t, "human", "dismiss", dismissedHash)
		for _, id := range []string{asked.ID, dismissed.ID} {
			if got := bdProxiedShow(t, bd, p.dir, id); got.Status != types.StatusClosed {
				t.Errorf("%s status = %s, want closed", id, got.Status)
			}
		}
	})

	t.Run("missing_id_still_reports_not_found", func(t *testing.T) {
		_, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "close", "zzzz999")
		if err == nil || !strings.Contains(stderr, "zzzz999 not found") {
			t.Errorf("bd close zzzz999: err = %v, want a not-found failure\nstderr:\n%s", err, stderr)
		}
	})
}

// TestProxiedServerAmbiguousPartialIDWrites pins the refusal half of the rule
// for writes: an abbreviation of two ids changes neither, and a comment write
// refuses an abbreviation of one id, as the direct route's exact rule does.
func TestProxiedServerAmbiguousPartialIDWrites(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newSharedProxiedProject(t, bd, "amw")
	one := bdProxiedCreate(t, bd, p.dir, "Twin one", "--type", "task", "--id", "amw-qq1")
	two := bdProxiedCreate(t, bd, p.dir, "Twin two", "--type", "task", "--id", "amw-qq2")

	rev := strconv.FormatInt(currentRevisionOfProxied(t, bd, p.dir, one.ID), 10)
	// want is the refusal each command prints. Under --if-revision an
	// ambiguous id is the guard's "target gone" outcome, as on the direct
	// route (reportIfRevisionTargetGone).
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"close":              {args: []string{"close", "qq", "--reason", "x"}, want: "ambiguous"},
		"close_if_revision":  {args: []string{"close", "qq", "--if-revision", rev, "--reason", "x"}, want: "precondition failed"},
		"assign":             {args: []string{"assign", "qq", "alice"}, want: "ambiguous"},
		"assign_if_revision": {args: []string{"assign", "qq", "alice", "--if-revision", rev}, want: "precondition failed"},
		"priority":           {args: []string{"priority", "qq", "0"}, want: "ambiguous"},
		"note":               {args: []string{"note", "qq", "x"}, want: "ambiguous"},
		"edit":               {args: []string{"edit", "qq", "--title"}, want: "ambiguous"},
		"defer":              {args: []string{"defer", "qq"}, want: "ambiguous"},
		"undefer":            {args: []string{"undefer", "qq"}, want: "ambiguous"},
		"comments":           {args: []string{"comments", "qq"}, want: "ambiguous"},
		"human_respond":      {args: []string{"human", "respond", "qq", "x"}, want: "ambiguous"},
	} {
		t.Run(name+"_refuses", func(t *testing.T) {
			stdout, stderr, err := bdProxiedRunBuffersWithEnv(t, bd, p.dir, []string{"EDITOR=true", "VISUAL="}, tc.args...)
			if err == nil || !strings.Contains(stderr, tc.want) {
				t.Errorf("bd %s: err = %v, want a refusal containing %q\nstdout:\n%s\nstderr:\n%s", strings.Join(tc.args, " "), err, tc.want, stdout, stderr)
			}
		})
	}

	t.Run("nothing_changed", func(t *testing.T) {
		for _, id := range []string{one.ID, two.ID} {
			got := bdProxiedShow(t, bd, p.dir, id)
			if got.Status != types.StatusOpen || got.Assignee != "" || got.Priority == 0 {
				t.Errorf("%s changed: status %s, assignee %q, priority %d", id, got.Status, got.Assignee, got.Priority)
			}
		}
	})

	// As on the direct route (utils.ResolvePartialIDs), one ambiguous argument
	// aborts the whole defer before anything is written.
	t.Run("defer_with_an_ambiguous_id_writes_nothing", func(t *testing.T) {
		bystander := bdProxiedCreate(t, bd, p.dir, "Bystander", "--type", "task", "--id", "amw-by1")
		_, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "defer", bystander.ID, "qq")
		if err == nil || !strings.Contains(stderr, "ambiguous") {
			t.Errorf("bd defer %s qq: err = %v, want the ambiguous refusal\nstderr:\n%s", bystander.ID, err, stderr)
		}
		if got := bdProxiedShow(t, bd, p.dir, bystander.ID); got.Status != types.StatusOpen {
			t.Errorf("%s status = %s, want open (nothing deferred)", bystander.ID, got.Status)
		}
	})

	t.Run("reopen_refuses", func(t *testing.T) {
		bdProxiedRunBuffers(t, bd, p.dir, "close", one.ID, two.ID, "--reason", "x") //nolint:errcheck // setup; checked below
		stdout, stderr, _ := bdProxiedRunBuffers(t, bd, p.dir, "reopen", "qq")
		if !strings.Contains(stdout+stderr, "ambiguous") {
			t.Errorf("bd reopen qq should refuse an ambiguous id\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
		}
		if got := bdProxiedShow(t, bd, p.dir, one.ID); got.Status != types.StatusClosed {
			t.Errorf("%s status = %s, want closed", one.ID, got.Status)
		}
	})

	t.Run("comment_refuses_abbreviation", func(t *testing.T) {
		single := bdProxiedCreate(t, bd, p.dir, "Single", "--type", "task", "--id", "amw-zz77")
		stdout, stderr, err := bdProxiedRunBuffers(t, bd, p.dir, "comment", "zz7", "should not land")
		if err == nil || !strings.Contains(stderr, "id abbreviations are not accepted on comment writes") {
			t.Errorf("bd comment zz7: err = %v, want the abbreviation refusal\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		_, stderr, err = bdProxiedRunBuffers(t, bd, p.dir, "comments", "add", "zz7", "should not land")
		if err == nil || !strings.Contains(stderr, "id abbreviations are not accepted on comment writes") {
			t.Errorf("bd comments add zz7: err = %v, want the abbreviation refusal\nstderr:\n%s", err, stderr)
		}
		listed, _, _ := bdProxiedRunBuffers(t, bd, p.dir, "comments", single.ID)
		if strings.Contains(listed, "should not land") {
			t.Errorf("an abbreviated comment write landed on %s:\n%s", single.ID, listed)
		}
		added, _, err := bdProxiedRunBuffers(t, bd, p.dir, "comments", "add", "zz77", "lands")
		if err != nil || !strings.Contains(added, single.ID) {
			t.Errorf("bd comments add zz77 (the prefixless full id) should land on %s: err = %v\n%s", single.ID, err, added)
		}
	})
}

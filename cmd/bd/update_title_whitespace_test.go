//go:build cgo

package main

import (
	"os"
	"strings"
	"testing"
)

// paddedTitles are titles whose leading or trailing whitespace is part of
// the value: create stores each byte-for-byte, so update must too (#6074).
var paddedTitles = []string{"  pad me  ", "\tTabbed\t", "line\n", "\u00a0nbsp\u00a0"}

// TestEmbeddedUpdateTitleKeepsWhitespace is the end-to-end check of #6074 on
// the direct route: `bd update --title` stores the title exactly as
// `bd create --title` does, and still refuses a whitespace-only title.
func TestEmbeddedUpdateTitleKeepsWhitespace(t *testing.T) {
	if os.Getenv("BEADS_TEST_EMBEDDED_DOLT") != "1" {
		t.Skip("set BEADS_TEST_EMBEDDED_DOLT=1 to run embedded dolt integration tests")
	}
	t.Parallel()

	bd := buildEmbeddedBD(t)
	dir, _, _ := bdInit(t, bd, "--prefix", "utw")

	t.Run("update_matches_create", func(t *testing.T) {
		for _, title := range paddedTitles {
			created := bdCreate(t, bd, dir, "--title", title, "--type", "task")
			if created.Title != title {
				t.Fatalf("create --title %q stored %q; the create baseline changed", title, created.Title)
			}
			other := bdCreate(t, bd, dir, "--title", "Plain", "--type", "task")
			updated := parseIssueJSON(t, []byte(bdUpdate(t, bd, dir, other.ID, "--title", title, "--json")))
			if updated.Title != title {
				t.Errorf("update --title %q: JSON title = %q, want verbatim", title, updated.Title)
			}
			if got := bdShow(t, bd, dir, other.ID).Title; got != title {
				t.Errorf("update --title %q: stored title = %q, want verbatim (create stored %q)", title, got, created.Title)
			}
		}
	})

	t.Run("blank_title_refused", func(t *testing.T) {
		issue := bdCreate(t, bd, dir, "--title", "Keep me", "--type", "task")
		for _, title := range []string{" ", "\t", "\u00a0"} {
			out := bdUpdateFail(t, bd, dir, issue.ID, "--title", title)
			if !strings.Contains(out, "title cannot be empty") {
				t.Errorf("update --title %q: want the empty-title refusal, got:\n%s", title, out)
			}
		}
		if got := bdShow(t, bd, dir, issue.ID).Title; got != "Keep me" {
			t.Errorf("refused blank titles changed the title to %q", got)
		}
	})
}

// TestProxiedServerUpdateTitleKeepsWhitespace is the end-to-end check of
// #6074 on the proxied-server route, whose gather is unit-tested in
// TestGatherUpdateInputKeepsTitleWhitespace.
func TestProxiedServerUpdateTitleKeepsWhitespace(t *testing.T) {
	requireSharedProxiedServer(t)
	t.Parallel()
	bd := buildEmbeddedBD(t)
	p := newSharedProxiedProject(t, bd, "ptw")

	const title = "  pad me  "
	if created := bdProxiedCreate(t, bd, p.dir, "--title", title); created.Title != title {
		t.Fatalf("proxied create --title %q stored %q; the create baseline changed", title, created.Title)
	}
	other := bdProxiedCreate(t, bd, p.dir, "--title", "Plain")
	if updated := bdProxiedUpdateOne(t, bd, p.dir, other.ID, "--title", title); updated.Title != title {
		t.Errorf("proxied update --title %q: JSON title = %q, want verbatim", title, updated.Title)
	}
	if got := bdProxiedShow(t, bd, p.dir, other.ID).Title; got != title {
		t.Errorf("proxied update --title %q: stored title = %q, want verbatim", title, got)
	}

	issue := bdProxiedCreate(t, bd, p.dir, "--title", "Keep me")
	if out := bdProxiedUpdateFail(t, bd, p.dir, issue.ID, "--title", " "); !strings.Contains(out, "title cannot be empty") {
		t.Errorf("proxied update --title %q: want the empty-title refusal, got:\n%s", " ", out)
	}
	if got := bdProxiedShow(t, bd, p.dir, issue.ID).Title; got != "Keep me" {
		t.Errorf("refused blank titles changed the proxied title to %q", got)
	}
}

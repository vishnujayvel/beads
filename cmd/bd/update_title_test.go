package main

import (
	"context"
	"testing"

	"github.com/spf13/cobra"
)

// TestGatherUpdateInputKeepsTitleWhitespace pins #6074 at the update gather:
// --title is stored as given, as create stores it, and only a
// whitespace-only title is refused.
func TestGatherUpdateInputKeepsTitleWhitespace(t *testing.T) {
	gather := func(t *testing.T, title string) (*updateInput, error) {
		t.Helper()
		cmd := &cobra.Command{Use: "update"}
		cmd.Flags().String("title", "", "New title")
		if err := cmd.ParseFlags([]string{"--title", title}); err != nil {
			t.Fatalf("parse update flags: %v", err)
		}
		return gatherUpdateInput(context.Background(), cmd)
	}

	for _, title := range []string{"  pad me  ", "\tTabbed\t", "trailing ", " leading", "line\n", "\u00a0nbsp\u00a0", "plain"} {
		in, err := gather(t, title)
		if err != nil {
			t.Errorf("--title %q: unexpected error %v", title, err)
			continue
		}
		if got := in.fields["title"]; got != title {
			t.Errorf("--title %q: gathered %q, want verbatim", title, got)
		}
	}

	for _, title := range []string{"", " ", "\t", "\n", " \t\r\n ", "\u00a0"} {
		in, err := gather(t, title)
		if err == nil {
			t.Errorf("--title %q: want the blank-title refusal, gathered %v", title, in.fields["title"])
		}
	}
}

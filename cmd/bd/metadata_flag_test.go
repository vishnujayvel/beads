package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/steveyegge/beads/internal/debug"
)

// GH#6035: --metadata only checked json.Valid, so `bd create --metadata
// '"oops"'` stored a bare JSON string as the metadata, while `bd update`
// with the same value failed late in the storage merge. Both commands now
// require a top-level JSON object up front.
const metadataObjectErr = "invalid --metadata: must be a JSON object"

var nonObjectMetadata = []struct {
	value string
	kind  string
}{
	{`"oops"`, "a JSON string"},
	{`[1,2]`, "a JSON array"},
	{`42`, "a JSON number"},
	{`true`, "a JSON boolean"},
	{`null`, "JSON null"},
}

func TestReadMetadataFlagRequiresObjectGH6035(t *testing.T) {
	for _, tt := range nonObjectMetadata {
		t.Run(tt.value, func(t *testing.T) {
			_, err := readMetadataFlag(tt.value)
			if err == nil {
				t.Fatalf("readMetadataFlag(%s) accepted a non-object", tt.value)
			}
			if !strings.Contains(err.Error(), metadataObjectErr) || !strings.Contains(err.Error(), tt.kind) {
				t.Fatalf("readMetadataFlag(%s) error = %q, want %q naming %q", tt.value, err, metadataObjectErr, tt.kind)
			}
		})
	}

	// Objects pass through verbatim, including a string value that happens
	// to look like JSON: values inside the object are opaque.
	for _, value := range []string{`{}`, `{"a":1}`, ` {"mykey":"{\"inner\":\"v\"}"} `} {
		got, err := readMetadataFlag(value)
		if err != nil {
			t.Fatalf("readMetadataFlag(%s): %v", value, err)
		}
		if string(got) != value {
			t.Fatalf("readMetadataFlag(%s) = %s, want it unchanged", value, got)
		}
	}

	if _, err := readMetadataFlag(`{"a":`); err == nil || !strings.Contains(err.Error(), "invalid JSON in --metadata") {
		t.Fatalf("malformed JSON error = %v, want the invalid-JSON message", err)
	}

	dir := t.TempDir()
	objPath := filepath.Join(dir, "obj.json")
	strPath := filepath.Join(dir, "str.json")
	if err := os.WriteFile(objPath, []byte(`{"from":"file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strPath, []byte(`"oops"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readMetadataFlag("@" + objPath); err != nil || string(got) != `{"from":"file"}` {
		t.Fatalf("@file object = %s, %v", got, err)
	}
	if _, err := readMetadataFlag("@" + strPath); err == nil || !strings.Contains(err.Error(), metadataObjectErr) {
		t.Fatalf("@file string error = %v, want %q", err, metadataObjectErr)
	}
}

func TestGatherCreateInputRejectsNonObjectMetadataGH6035(t *testing.T) {
	for _, tt := range nonObjectMetadata {
		t.Run(tt.value, func(t *testing.T) {
			cmd := newCreateFlagsCommand(t, "--title", "Title", "--metadata", tt.value)
			var err error
			stderr := captureStderr(t, func() {
				_, err = gatherCreateInput(cmd, nil)
			})
			if err == nil {
				t.Fatalf("gatherCreateInput accepted --metadata %s", tt.value)
			}
			if !strings.Contains(stderr, metadataObjectErr) {
				t.Fatalf("stderr = %q, want %q", stderr, metadataObjectErr)
			}
		})
	}

	cmd := newCreateFlagsCommand(t, "--title", "Title", "--metadata", `{"a":1}`)
	in, err := gatherCreateInput(cmd, nil)
	if err != nil {
		t.Fatalf("gatherCreateInput with an object: %v", err)
	}
	if string(in.metadata) != `{"a":1}` || !in.metadataSet {
		t.Fatalf("metadata = %q, set = %t", in.metadata, in.metadataSet)
	}
}

func TestGatherUpdateInputRejectsNonObjectMetadataGH6035(t *testing.T) {
	newCmd := func(value string) *cobra.Command {
		cmd := &cobra.Command{Use: "update"}
		cmd.Flags().String("metadata", "", "Set custom metadata")
		if err := cmd.ParseFlags([]string{"--metadata", value}); err != nil {
			t.Fatalf("parse update flags: %v", err)
		}
		return cmd
	}

	for _, tt := range nonObjectMetadata {
		t.Run(tt.value, func(t *testing.T) {
			var err error
			stderr := captureStderr(t, func() {
				_, err = gatherUpdateInput(context.Background(), newCmd(tt.value))
			})
			if err == nil {
				t.Fatalf("gatherUpdateInput accepted --metadata %s", tt.value)
			}
			if !strings.Contains(stderr, metadataObjectErr) {
				t.Fatalf("stderr = %q, want %q", stderr, metadataObjectErr)
			}
		})
	}

	in, err := gatherUpdateInput(context.Background(), newCmd(`{"a":1}`))
	if err != nil {
		t.Fatalf("gatherUpdateInput with an object: %v", err)
	}
	if string(in.mergeMetadataIn) != `{"a":1}` {
		t.Fatalf("mergeMetadataIn = %q", in.mergeMetadataIn)
	}
}

// GH#8641: a filing tool that pre-stringifies a list stores
// {"files":"[\"docs/\"]"}, and nothing said so. The value is still stored as
// given; bd warns on stderr and names the unquoted form.
func TestReadMetadataFlagWarnsOnStringifiedContainerGH8641(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		wantWarn []string
	}{
		{"stringified array", `{"files":"[\"docs/\"]"}`, []string{`--metadata "files"`, "JSON array is stored as a string", `{"files": [...]}`}},
		{"stringified object", `{"cfg":"{\"a\":1}"}`, []string{`--metadata "cfg"`, "JSON object is stored as a string", `{"cfg": {...}}`}},
		{"key spelled as JSON", `{"é'k":"[1]"}`, []string{`{"é'k": [...]}`}},
		{"stringified empty array", `{"files":"[]"}`, []string{`"files"`, "JSON array"}},
		{"surrounding whitespace", `{"files":" [1] "}`, []string{`"files"`, "JSON array"}},
		{"real array", `{"files":["docs/"]}`, nil},
		{"real object", `{"cfg":{"a":1}}`, nil},
		{"bracketed prose", `{"note":"[WIP] still drafting"}`, nil},
		{"brace prose", `{"note":"{draft}"}`, nil},
		{"stringified scalar", `{"n":"42"}`, nil},
		{"empty string", `{"s":""}`, nil},
		{"nested values are not inspected", `{"a":{"b":"[1]"}}`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []byte
			var err error
			stderr := captureStderr(t, func() {
				got, err = readMetadataFlag(tt.value)
			})
			if err != nil {
				t.Fatalf("readMetadataFlag(%s): %v", tt.value, err)
			}
			if string(got) != tt.value {
				t.Fatalf("readMetadataFlag(%s) = %s, want it stored unchanged", tt.value, got)
			}
			if tt.wantWarn == nil {
				if stderr != "" {
					t.Fatalf("unexpected warning for %s: %q", tt.value, stderr)
				}
				return
			}
			for _, want := range tt.wantWarn {
				if !strings.Contains(stderr, want) {
					t.Fatalf("warning for %s = %q, want it to contain %q", tt.value, stderr, want)
				}
			}
		})
	}
}

func TestReadMetadataFlagWarnsOncePerKeyInKeyOrderGH8641(t *testing.T) {
	stderr := captureStderr(t, func() {
		if _, err := readMetadataFlag(`{"zeta":"[1]","alpha":"{}","ok":"text"}`); err != nil {
			t.Fatalf("readMetadataFlag: %v", err)
		}
	})
	alpha, zeta := strings.Index(stderr, `"alpha"`), strings.Index(stderr, `"zeta"`)
	if alpha < 0 || zeta < 0 || alpha > zeta {
		t.Fatalf("want one warning each for alpha then zeta, got %q", stderr)
	}
	if strings.Contains(stderr, `"ok"`) {
		t.Fatalf("a plain string must not be named, got %q", stderr)
	}
	if n := strings.Count(stderr, "is stored as a string"); n != 2 {
		t.Fatalf("want 2 warnings, got %d: %q", n, stderr)
	}
}

// --set-metadata types a value by its spelling and keeps anything that is not
// null, a boolean or a number as a string, so files=["a"] stores text.
func TestWarnStringifiedSetMetadataGH8641(t *testing.T) {
	tests := []struct {
		name     string
		flags    []string
		wantWarn []string
	}{
		{"array value", []string{`files=["a","b"]`}, []string{`--set-metadata "files"`, "JSON array is stored as a string", `--metadata '{"files": [...]}'`}},
		{"object value", []string{`cfg={"a":1}`}, []string{`--set-metadata "cfg"`, "JSON object is stored as a string", `--metadata '{"cfg": {...}}'`}},
		{"plain value", []string{"team=platform"}, nil},
		{"bracketed prose", []string{"title=[WIP] notes"}, nil},
		{"number value", []string{"n=42"}, nil},
		{"malformed pair left to the parser", []string{"novalue"}, nil},
		{"no flags", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stderr := captureStderr(t, func() {
				warnStringifiedSetMetadata(tt.flags)
			})
			if tt.wantWarn == nil {
				if stderr != "" {
					t.Fatalf("unexpected warning for %v: %q", tt.flags, stderr)
				}
				return
			}
			for _, want := range tt.wantWarn {
				if !strings.Contains(stderr, want) {
					t.Fatalf("warning for %v = %q, want it to contain %q", tt.flags, stderr, want)
				}
			}
		})
	}
}

func TestGatherInputsWarnOnStringifiedMetadataGH8641(t *testing.T) {
	createCmd := newCreateFlagsCommand(t, "--title", "Title", "--metadata", `{"files":"[\"docs/\"]"}`)
	var in createInput
	var err error
	stderr := captureStderr(t, func() {
		in, err = gatherCreateInput(createCmd, nil)
	})
	if err != nil {
		t.Fatalf("gatherCreateInput: %v", err)
	}
	if string(in.metadata) != `{"files":"[\"docs/\"]"}` {
		t.Fatalf("create metadata = %s, want it stored unchanged", in.metadata)
	}
	if !strings.Contains(stderr, `--metadata "files"`) {
		t.Fatalf("create stderr = %q, want the stringified-array warning", stderr)
	}

	updateCmd := &cobra.Command{Use: "update"}
	updateCmd.Flags().String("metadata", "", "Set custom metadata")
	updateCmd.Flags().StringArray("set-metadata", nil, "Set metadata key=value")
	updateCmd.Flags().StringArray("unset-metadata", nil, "Unset metadata key")
	if err := updateCmd.ParseFlags([]string{"--set-metadata", `files=["a"]`}); err != nil {
		t.Fatalf("parse update flags: %v", err)
	}
	var upd *updateInput
	stderr = captureStderr(t, func() {
		upd, err = gatherUpdateInput(context.Background(), updateCmd)
	})
	if err != nil {
		t.Fatalf("gatherUpdateInput: %v", err)
	}
	if len(upd.setMetadata) != 1 || upd.setMetadata[0] != `files=["a"]` {
		t.Fatalf("setMetadata = %v, want the flag passed through", upd.setMetadata)
	}
	if !strings.Contains(stderr, `--set-metadata "files"`) {
		t.Fatalf("update stderr = %q, want the --set-metadata warning", stderr)
	}
}

func TestReadMetadataFlagWarnsForFileInputGH8641(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meta.json")
	if err := os.WriteFile(path, []byte(`{"files":"[\"docs/\"]"}`), 0o600); err != nil {
		t.Fatalf("write metadata file: %v", err)
	}
	stderr := captureStderr(t, func() {
		if _, err := readMetadataFlag("@" + path); err != nil {
			t.Fatalf("readMetadataFlag(@file): %v", err)
		}
	})
	if !strings.Contains(stderr, `--metadata "files"`) {
		t.Fatalf("stderr = %q, want the stringified-array warning for @file input", stderr)
	}
}

func TestStringifiedMetadataWarningsRespectQuietGH8641(t *testing.T) {
	debug.SetQuiet(true)
	t.Cleanup(func() { debug.SetQuiet(false) })
	stderr := captureStderr(t, func() {
		if _, err := readMetadataFlag(`{"files":"[1]"}`); err != nil {
			t.Fatalf("readMetadataFlag: %v", err)
		}
		warnStringifiedSetMetadata([]string{`files=["a"]`})
	})
	if stderr != "" {
		t.Fatalf("--quiet should silence the warnings, got %q", stderr)
	}
}

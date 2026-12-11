//go:build unix

package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/steveyegge/beads/internal/types"
)

// recordHookSpans installs a span recorder as the global tracer provider (the
// hook runner uses otel.Tracer) for the test's lifetime.
func recordHookSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})
	return recorder
}

// spanText is every attribute value, event attribute value and the status
// description of span, for a leak check.
func spanText(span sdktrace.ReadOnlySpan) string {
	var b strings.Builder
	for _, kv := range span.Attributes() {
		b.WriteString(string(kv.Key) + "=" + kv.Value.Emit() + "\n")
	}
	for _, event := range span.Events() {
		for _, kv := range event.Attributes {
			b.WriteString(event.Name + "." + string(kv.Key) + "=" + kv.Value.Emit() + "\n")
		}
	}
	b.WriteString("status=" + span.Status().Description + "\n")
	return b.String()
}

func spanAttr(span sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range span.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.Emit()
		}
	}
	return "<absent>"
}

// TestHookSpanCarriesNoPathOrErrorText pins #8509 for hooks: hook.exec names
// the hook, not its absolute path (usually under $HOME, so it can carry the OS
// user name), and a failed hook records its error class, not the error text
// (an exec error quotes the path).
func TestHookSpanCarriesNoPathOrErrorText(t *testing.T) {
	const marker = "zq8509userdir"
	cases := []struct {
		name      string
		script    string
		timeout   time.Duration
		wantClass string
		wantExit  string
	}{
		{"exits non-zero", "#!/bin/sh\necho " + marker + " >&2\nexit 3\n", 10 * time.Second, "*os/exec.ExitError", "3"},
		{"times out", "#!/bin/sh\nsleep 30\n", 200 * time.Millisecond, "deadline_exceeded", "<absent>"},
		{"cannot start", "#!/nonexistent-interpreter-8509\n", 10 * time.Second, "not_exist", "<absent>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := recordHookSpans(t)
			hooksDir := filepath.Join(t.TempDir(), marker, "hooks")
			if err := os.MkdirAll(hooksDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hooksDir, HookOnCreate), []byte(tc.script), 0o755); err != nil { // #nosec G306 -- test hook must be executable
				t.Fatal(err)
			}
			runner := &Runner{hooksDir: hooksDir, timeout: tc.timeout}
			issueID := "bd-8509-" + strings.ReplaceAll(tc.name, " ", "-")
			if err := runner.RunSync(EventCreate, &types.Issue{ID: issueID}); err == nil {
				t.Fatal("RunSync returned nil, want the hook's failure")
			}

			// Only this run's span: an async hook another test left running
			// may end on the same global provider.
			var mine []sdktrace.ReadOnlySpan
			for _, span := range recorder.Ended() {
				if spanAttr(span, "bd.issue_id") == issueID {
					mine = append(mine, span)
				}
			}
			if len(mine) != 1 {
				t.Fatalf("ended %d hook.exec spans for %s, want 1", len(mine), issueID)
			}
			span := mine[0]
			if text := spanText(span); strings.Contains(text, marker) || strings.Contains(text, hooksDir) {
				t.Errorf("hook.exec exported the hook's path or output:\n%s", text)
			}
			if got := spanAttr(span, "hook.name"); got != HookOnCreate {
				t.Errorf("hook.name = %q, want %q", got, HookOnCreate)
			}
			if got := spanAttr(span, "hook.path"); got != "<absent>" {
				t.Errorf("hook.path = %q, want it absent", got)
			}
			if span.Status().Code != codes.Error || span.Status().Description != tc.wantClass {
				t.Errorf("status = %v %q, want Error %q", span.Status().Code, span.Status().Description, tc.wantClass)
			}
			if got := spanAttr(span, "error.type"); got != tc.wantClass {
				t.Errorf("error.type = %q, want %q", got, tc.wantClass)
			}
			if got := spanAttr(span, "process.exit.code"); got != tc.wantExit {
				t.Errorf("process.exit.code = %q, want %q", got, tc.wantExit)
			}
		})
	}
}

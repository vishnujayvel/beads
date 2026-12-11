package hooks

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/steveyegge/beads/internal/telemetry/spanerr"
	"github.com/steveyegge/beads/internal/types"
)

// startHookSpan starts the root hook.exec span. Hooks are fire-and-forget, so
// the span has no parent. It names the hook (on_create), never its path: the
// hooks directory is usually under $HOME, so the absolute path can carry the OS
// user name (#8509).
func startHookSpan(ctx context.Context, hookPath, event string, issue *types.Issue) (context.Context, trace.Span) {
	return otel.Tracer("github.com/steveyegge/beads/hooks").Start(ctx, "hook.exec",
		trace.WithAttributes(
			attribute.String("hook.event", event),
			attribute.String("hook.name", filepath.Base(hookPath)),
			attribute.String("bd.issue_id", issue.ID),
		),
	)
}

// endHookSpan records err's class, never its text (an exec error quotes the
// hook's path), plus process.exit.code for a hook that exited non-zero, and
// ends the span.
func endHookSpan(span trace.Span, err error) {
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.Is(err, errHookExecutionUnsupported):
		spanerr.RecordClass(span, "unsupported")
	case errors.As(err, &exitErr):
		span.SetAttributes(attribute.Int("process.exit.code", exitErr.ExitCode()))
		spanerr.Record(span, err)
	default:
		spanerr.Record(span, err)
	}
	span.End()
}

// addHookOutputEvents records that a hook wrote to stdout or stderr as span
// events carrying the byte count only, each added only when its stream is
// non-empty. The text itself is not recorded: a hook receives the issue as JSON
// on stdin and commonly echoes or logs it, so its output is issue content
// (#8505).
func addHookOutputEvents(span trace.Span, stdout, stderr *bytes.Buffer) {
	if n := stdout.Len(); n > 0 {
		span.AddEvent("hook.stdout", trace.WithAttributes(attribute.Int("bytes", n)))
	}
	if n := stderr.Len(); n > 0 {
		span.AddEvent("hook.stderr", trace.WithAttributes(attribute.Int("bytes", n)))
	}
}

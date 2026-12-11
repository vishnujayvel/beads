// Package spanerr records a failure on an OpenTelemetry span by its class,
// never by its message.
//
// An error message can quote the input that failed: a rejected bd batch line,
// a SQL value, a hook's absolute path inside an exec error, a tracker or model
// API reply. Spans are exported, so a failed span carries the error's class
// (error.type, the exception event's exception.type and the status
// description) and nothing from its text. The message still reaches the user
// on stderr, which is not exported.
//
// The package imports only stdlib, OpenTelemetry and beadserrors so that any
// package that starts spans can use it, including ones internal/telemetry
// itself imports (internal/hooks).
package spanerr

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/steveyegge/beads/beadserrors"
)

// sentinels maps the shared error vocabulary to its class. Checked in order,
// so a wrapped context error outranks a not-found it may sit beside.
var sentinels = []struct {
	err   error
	class string
}{
	{context.Canceled, "canceled"},
	{context.DeadlineExceeded, "deadline_exceeded"},
	{beadserrors.ErrValidation, "validation"},
	{beadserrors.ErrNotFound, "not_found"},
	{beadserrors.ErrNotInitialized, "not_initialized"},
}

// Class names err without quoting it: a known sentinel's name, "unsupported"
// for a *beadserrors.ErrUnsupported, otherwise the Go type of the innermost
// error in its chain (for example *exec.ExitError or *mysql.MySQLError).
// It returns "" for a nil error.
func Class(err error) string {
	if err == nil {
		return ""
	}
	for _, s := range sentinels {
		if errors.Is(err, s.err) {
			return s.class
		}
	}
	var unsupported *beadserrors.ErrUnsupported
	if errors.As(err, &unsupported) {
		return "unsupported"
	}
	return fmt.Sprintf("%T", root(err))
}

// root follows err's wrap chain to its innermost error, taking the first
// branch of a joined error.
func root(err error) error {
	for {
		switch w := err.(type) {
		case interface{ Unwrap() error }:
			next := w.Unwrap()
			if next == nil {
				return err
			}
			err = next
		case interface{ Unwrap() []error }:
			errs := w.Unwrap()
			if len(errs) == 0 || errs[0] == nil {
				return err
			}
			err = errs[0]
		default:
			return err
		}
	}
}

// Record marks span failed with err's class. It does nothing for a nil error.
func Record(span trace.Span, err error) {
	if err == nil {
		return
	}
	RecordClass(span, Class(err))
}

// RecordClass marks span failed with class, for a caller that knows a better
// class than Class would derive. class must not carry user input.
func RecordClass(span trace.Span, class string) {
	span.SetAttributes(attribute.String("error.type", class))
	span.AddEvent("exception", trace.WithAttributes(attribute.String("exception.type", class)))
	span.SetStatus(codes.Error, class)
}

// Event records err's class as an exception event without failing span, for
// an error the operation survives. It does nothing for a nil error.
func Event(span trace.Span, err error) {
	if err == nil {
		return
	}
	span.AddEvent("exception", trace.WithAttributes(attribute.String("exception.type", Class(err))))
}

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
// depends on (internal/hooks, internal/storage).
package spanerr

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"reflect"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/steveyegge/beads/beadserrors"
)

// Sentinel names an error value whose text is fixed, so its class may be its
// name.
type Sentinel struct {
	Err   error
	Class string
}

// sentinels is the shared error vocabulary. Checked in order, so a wrapped
// context error outranks a not-found it may sit beside.
var sentinels = []Sentinel{
	{context.Canceled, "canceled"},
	{context.DeadlineExceeded, "deadline_exceeded"},
	{beadserrors.ErrValidation, "validation"},
	{beadserrors.ErrNotFound, "not_found"},
	{beadserrors.ErrNotInitialized, "not_initialized"},
	{fs.ErrNotExist, "not_exist"},
	{fs.ErrPermission, "permission_denied"},
	{fs.ErrExist, "exist"},
}

// Class names err without quoting it. It is the class of the first matching
// entry of extra, else of the shared vocabulary (canceled, deadline_exceeded,
// validation, not_found, not_initialized, not_exist, permission_denied,
// exist), else "unsupported" for a *beadserrors.ErrUnsupported, else the
// package-qualified Go type of the innermost error in its chain (for example
// *os/exec.ExitError). It returns "" for a nil error.
func Class(err error, extra ...Sentinel) string {
	if err == nil {
		return ""
	}
	for _, s := range extra {
		if errors.Is(err, s.Err) {
			return s.Class
		}
	}
	for _, s := range sentinels {
		if errors.Is(err, s.Err) {
			return s.Class
		}
	}
	var unsupported *beadserrors.ErrUnsupported
	if errors.As(err, &unsupported) {
		return "unsupported"
	}
	return typeName(root(err))
}

// typeName is the package-qualified name of err's type, such as
// *os/exec.ExitError, so types of the same name in two packages stay apart.
func typeName(err error) string {
	t := reflect.TypeOf(err)
	stars := ""
	for t.Kind() == reflect.Pointer {
		stars += "*"
		t = t.Elem()
	}
	if t.Name() == "" || t.PkgPath() == "" {
		return fmt.Sprintf("%T", err)
	}
	return stars + t.PkgPath() + "." + t.Name()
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

// Record marks span failed with err's class (see Class, which extra is passed
// to). It does nothing for a nil error.
func Record(span trace.Span, err error, extra ...Sentinel) {
	if err == nil {
		return
	}
	RecordClass(span, Class(err, extra...))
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
func Event(span trace.Span, err error, extra ...Sentinel) {
	if err == nil {
		return
	}
	span.AddEvent("exception", trace.WithAttributes(attribute.String("exception.type", Class(err, extra...))))
}

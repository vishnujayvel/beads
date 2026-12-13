package spanerr

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/steveyegge/beads/beadserrors"
)

type quotingError struct{ input string }

func (e *quotingError) Error() string { return "rejected line: " + e.input }

func TestClass(t *testing.T) {
	const marker = "zq8509input"
	_, pathErr := os.Open("/nonexistent-8509/" + marker)
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"canceled", fmt.Errorf("query %s: %w", marker, context.Canceled), "canceled"},
		{"deadline", fmt.Errorf("wrap: %w", context.DeadlineExceeded), "deadline_exceeded"},
		{"context outranks not found", errors.Join(beadserrors.ErrNotFound, context.Canceled), "canceled"},
		{"validation", fmt.Errorf("title %q: %w", marker, beadserrors.ErrValidation), "validation"},
		{"not found", fmt.Errorf("issue %s: %w", marker, beadserrors.ErrNotFound), "not_found"},
		{"not initialized", beadserrors.ErrNotInitialized, "not_initialized"},
		{"unsupported", fmt.Errorf("x: %w", &beadserrors.ErrUnsupported{Op: marker, Backend: "b"}), "unsupported"},
		{"custom type at the root", fmt.Errorf("batch: %w", &quotingError{marker}), "*github.com/steveyegge/beads/internal/telemetry/spanerr.quotingError"},
		{"missing file", fmt.Errorf("open: %w", pathErr), "not_exist"},
		{"permission", fmt.Errorf("open %s: %w", marker, fs.ErrPermission), "permission_denied"},
		{"plain message", errors.New(marker), "*errors.errorString"},
		{"joined takes the first branch", errors.Join(&quotingError{marker}, errors.New(marker)), "*github.com/steveyegge/beads/internal/telemetry/spanerr.quotingError"},
		{"wrap of nil unwrap stops", fmt.Errorf("no verb %s", marker), "*errors.errorString"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Class(tc.err)
			if got != tc.want {
				t.Errorf("Class = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, marker) {
				t.Errorf("Class quoted the input: %q", got)
			}
		})
	}
}

func TestClassExtraSentinelsComeFirst(t *testing.T) {
	errClaimed := errors.New("already claimed")
	extra := []Sentinel{{Err: errClaimed, Class: "already_claimed"}}
	err := fmt.Errorf("claim zq8509: %w", errors.Join(errClaimed, beadserrors.ErrValidation))
	if got := Class(err, extra...); got != "already_claimed" {
		t.Errorf("Class with extra = %q, want already_claimed", got)
	}
	if got := Class(err); got != "validation" {
		t.Errorf("Class without extra = %q, want validation", got)
	}
	if got := Class(fmt.Errorf("x: %w", errClaimed)); got != "*errors.errorString" {
		t.Errorf("Class of an unlisted sentinel = %q, want *errors.errorString", got)
	}
}

// TestRecordCarriesTheClassOnly pins #8509: a failed span carries error.type,
// an exception event with exception.type and a status description, all the
// class, and no exception.message.
func TestRecordCarriesTheClassOnly(t *testing.T) {
	const marker = "zq8509line"
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	tracer := provider.Tracer("spanerr-test")

	_, failed := tracer.Start(context.Background(), "failed")
	Record(failed, fmt.Errorf("line 2 %q: %w", marker, beadserrors.ErrValidation))
	failed.End()
	_, ok := tracer.Start(context.Background(), "ok")
	Record(ok, nil)
	Event(ok, nil)
	ok.End()
	_, survived := tracer.Start(context.Background(), "survived")
	Event(survived, &quotingError{marker})
	survived.End()

	spans := recorder.Ended()
	if len(spans) != 3 {
		t.Fatalf("ended %d spans, want 3", len(spans))
	}
	for _, span := range spans {
		for _, kv := range span.Attributes() {
			if strings.Contains(kv.Value.Emit(), marker) {
				t.Errorf("%s: attribute %s leaked %q", span.Name(), kv.Key, kv.Value.Emit())
			}
		}
		for _, event := range span.Events() {
			for _, kv := range event.Attributes {
				if kv.Key == "exception.message" || strings.Contains(kv.Value.Emit(), marker) {
					t.Errorf("%s: event %s carries %s=%q", span.Name(), event.Name, kv.Key, kv.Value.Emit())
				}
			}
		}
		if strings.Contains(span.Status().Description, marker) {
			t.Errorf("%s: status description leaked %q", span.Name(), span.Status().Description)
		}
	}

	f := spans[0]
	if f.Status().Code != codes.Error || f.Status().Description != "validation" {
		t.Errorf("failed status = %v %q, want Error \"validation\"", f.Status().Code, f.Status().Description)
	}
	if len(f.Attributes()) != 1 || f.Attributes()[0].Key != "error.type" || f.Attributes()[0].Value.AsString() != "validation" {
		t.Errorf("failed attributes = %v, want only error.type=validation", f.Attributes())
	}
	if ev := f.Events(); len(ev) != 1 || ev[0].Name != "exception" || len(ev[0].Attributes) != 1 ||
		ev[0].Attributes[0].Key != "exception.type" || ev[0].Attributes[0].Value.AsString() != "validation" {
		t.Errorf("failed events = %v, want one exception event with exception.type=validation", ev)
	}

	o := spans[1]
	if o.Status().Code != codes.Unset || len(o.Events()) != 0 || len(o.Attributes()) != 0 {
		t.Errorf("nil error changed the span: status %v, events %v, attributes %v", o.Status(), o.Events(), o.Attributes())
	}

	s := spans[2]
	if s.Status().Code != codes.Unset || len(s.Attributes()) != 0 {
		t.Errorf("Event failed the span: status %v, attributes %v", s.Status(), s.Attributes())
	}
	if ev := s.Events(); len(ev) != 1 || ev[0].Attributes[0].Value.AsString() != "*github.com/steveyegge/beads/internal/telemetry/spanerr.quotingError" {
		t.Errorf("survived events = %v, want one exception event with the class", ev)
	}
}

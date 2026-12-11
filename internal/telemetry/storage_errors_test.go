package telemetry

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/types"
)

const refMarker = "SECRET-8509"

// refusingStore fails the way a real store does: its errors quote the input
// that failed.
type refusingStore struct {
	storage.DoltStorage
}

func (refusingStore) GetProvenanceByRef(_ context.Context, ref string) ([]types.ProvenanceEvent, error) {
	return nil, fmt.Errorf("provenance ref %q: %w", ref, storage.ErrNotFound)
}

func (refusingStore) CloseIssue(_ context.Context, id, reason, _, _ string) error {
	return fmt.Errorf("close %s (%q): %w", id, reason, storage.ErrCloseBlocked)
}

func (refusingStore) SearchIssues(_ context.Context, query string, _ types.IssueFilter) ([]*types.Issue, error) {
	return nil, fmt.Errorf("search %q: bad syntax", query)
}

// TestStorageSpansCarryNoRefOrErrorText pins #8509 on the storage spans:
// GetProvenanceByRef records no part of the ref it was given, and a failed
// call records its error class, never the error text that quotes the input.
func TestStorageSpansCarryNoRefOrErrorText(t *testing.T) {
	clearTelemetryEnv(t)
	t.Setenv("BD_OTEL_STDOUT", "true")
	wrapped := WrapStorage(refusingStore{}).(*InstrumentedStorage)
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	wrapped.tracer = provider.Tracer(storageScopeName)

	ctx := context.Background()
	if _, err := wrapped.GetProvenanceByRef(ctx, "https://github.com/o/r/pull/1#"+refMarker); err == nil {
		t.Fatal("GetProvenanceByRef returned nil, want the store's refusal")
	}
	if _, err := wrapped.SearchIssues(ctx, refMarker+" query", types.IssueFilter{}); err == nil || !strings.Contains(err.Error(), refMarker) {
		t.Fatalf("SearchIssues error = %v, want the store's error unchanged for the caller", err)
	}

	if err := wrapped.CloseIssue(ctx, "bd-1", refMarker+" reason", "alice", "s1"); err == nil {
		t.Fatal("CloseIssue returned nil, want the store's refusal")
	}

	wantClass := map[string]string{
		"storage.CloseIssue":         "close_blocked",
		"storage.GetProvenanceByRef": "not_found",
		"storage.SearchIssues":       "*errors.errorString",
	}
	spans := recorder.Ended()
	if len(spans) != len(wantClass) {
		t.Fatalf("ended %d spans, want %d", len(spans), len(wantClass))
	}
	for _, span := range spans {
		for _, kv := range span.Attributes() {
			if strings.Contains(kv.Value.Emit(), refMarker) || kv.Key == "bd.prov.ref" {
				t.Errorf("LEAK: %s attribute %s = %q", span.Name(), kv.Key, kv.Value.Emit())
			}
		}
		for _, event := range span.Events() {
			for _, kv := range event.Attributes {
				if strings.Contains(kv.Value.Emit(), refMarker) || kv.Key == "exception.message" {
					t.Errorf("LEAK: %s event %s attribute %s = %q", span.Name(), event.Name, kv.Key, kv.Value.Emit())
				}
			}
		}
		want := wantClass[span.Name()]
		if span.Status().Code != codes.Error || span.Status().Description != want {
			t.Errorf("%s status = %v %q, want Error %q", span.Name(), span.Status().Code, span.Status().Description, want)
		}
	}
}

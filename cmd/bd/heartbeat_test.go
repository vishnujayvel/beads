package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/storage/uow"
)

// failingUOWProvider is a proxied provider whose unit of work never opens.
type failingUOWProvider struct {
	uow.UnitOfWorkProvider
}

func (failingUOWProvider) NewUOW(context.Context) (uow.UnitOfWork, error) {
	return nil, errors.New("server unreachable")
}

func (failingUOWProvider) Close(context.Context) error { return nil }

// TestHeartbeatBatchReportsWorkspaceFailurePerID pins that a failure common
// to every ID on the proxied route (a unit of work that cannot open) still
// gives each requested ID its own --json entry, in order, with exit 1.
//
// Cannot be parallel: mutates the proxiedServerMode, uowProvider and
// jsonOutput globals.
func TestHeartbeatBatchReportsWorkspaceFailurePerID(t *testing.T) {
	oldMode, oldProvider, oldJSON := proxiedServerMode, uowProvider, jsonOutput
	t.Cleanup(func() { proxiedServerMode, uowProvider, jsonOutput = oldMode, oldProvider, oldJSON })
	proxiedServerMode, uowProvider, jsonOutput = true, failingUOWProvider{}, true

	ids := []string{"hb-a", "hb-b", "hb-c"}
	var runErr error
	stdioMutex.Lock()
	stdout, stderr := captureStdio(t, func() {
		runErr = runHeartbeatBatch(context.Background(), 0, ids)
	})
	stdioMutex.Unlock()

	var exitErr *exitError
	if !errors.As(runErr, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("runHeartbeatBatch error = %v, want exit 1", runErr)
	}
	var entries []heartbeatBatchEntry
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &entries); err != nil {
		t.Fatalf("parse batch --json: %v\n%s", err, stdout)
	}
	if len(entries) != len(ids) {
		t.Fatalf("got %d entries, want %d:\n%s", len(entries), len(ids), stdout)
	}
	for i, id := range ids {
		e := entries[i]
		if e.ID != id || e.Status != "error" || e.Owner != "" || !strings.Contains(e.Error, "open unit of work: server unreachable") {
			t.Errorf("entry %d = %+v, want an open-unit-of-work error for %s", i, e, id)
		}
	}
	if n := strings.Count(stderr, "Error: open unit of work"); n != len(ids) {
		t.Errorf("stderr has %d error lines, want %d:\n%s", n, len(ids), stderr)
	}
}

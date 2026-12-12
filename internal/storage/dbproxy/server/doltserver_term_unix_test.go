//go:build unix

package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/storage/dbproxy/pidfile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GH#6721: stopping the backend sends the dolt sql-server SIGTERM, so it can
// shut down cleanly, instead of SIGKILL. Both stops share the same teardown.
func TestDoltServer_StopSendsSIGTERM(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop func(*DoltServer, context.Context) error
	}{
		{"Stop", (*DoltServer).Stop},
		{"StopWithoutGC", (*DoltServer).StopWithoutGC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "term")
			t.Setenv("BEADS_TEST_FAKE_DOLT_TERM_MARKER", marker)
			s, rootDir := newFakeDoltServer(t, "termready", freeTestPort(t))
			ctx := context.Background()
			require.NoError(t, s.Start(ctx))

			stopCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			require.NoError(t, tc.stop(s, stopCtx))

			got, err := os.ReadFile(marker)
			require.NoError(t, err, "the dolt sql-server never got SIGTERM")
			assert.Equal(t, "term", string(got))
			assert.NoFileExists(t, pidfile.Path(rootDir, PIDFileName))
		})
	}
}

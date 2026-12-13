//go:build cgo

package doctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/beads"
	"github.com/steveyegge/beads/internal/configfile"
	"github.com/steveyegge/beads/internal/storage/dolt"
)

func TestCheckRepoFingerprint_UsesTargetRepoOutsideCWD(t *testing.T) {
	port := doctorTestServerPort()
	if port == 0 {
		t.Skip("Dolt test server not available")
	}

	outerRepo := t.TempDir()
	targetRepo := t.TempDir()

	setupGitRepoInDir(t, outerRepo)
	setupGitRepoInDir(t, targetRepo)

	targetRepoID, err := beads.ComputeRepoIDForPath(targetRepo)
	if err != nil {
		t.Fatalf("ComputeRepoIDForPath(targetRepo) failed: %v", err)
	}

	dbName := fmt.Sprintf("doctest_fingerprint_%d", time.Now().UnixNano())
	t.Cleanup(func() { dropDoctorTestDatabase(dbName, port) })
	beadsDir := filepath.Join(targetRepo, ".beads")
	cfg := &configfile.Config{
		Database:     "dolt",
		Backend:      configfile.BackendDolt,
		DoltDatabase: dbName,
	}
	if err := cfg.Save(beadsDir); err != nil {
		t.Fatalf("failed to save config: %v", err)
	}
	// CheckRepoFingerprint reports "no database" without the local dolt dir.
	if err := os.MkdirAll(filepath.Join(beadsDir, "dolt"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	store, err := dolt.New(ctx, &dolt.Config{
		Path:            t.TempDir(),
		ServerHost:      "127.0.0.1",
		ServerPort:      port,
		Database:        dbName,
		CreateIfMissing: true,
	})
	if err != nil {
		t.Fatalf("create %s: %v", dbName, err)
	}
	err = store.SetMetadata(ctx, "repo_id", targetRepoID)
	_ = store.Close()
	if err != nil {
		t.Fatalf("failed to set repo_id metadata: %v", err)
	}

	runInDir(t, outerRepo, func() {
		check := CheckRepoFingerprint(targetRepo)

		if check.Status != StatusOK {
			t.Fatalf("Status = %q, want %q (message=%q detail=%q)", check.Status, StatusOK, check.Message, check.Detail)
		}
		if check.Message != "Verified ("+targetRepoID[:8]+")" {
			t.Fatalf("Message = %q, want %q", check.Message, "Verified ("+targetRepoID[:8]+")")
		}
	})
}

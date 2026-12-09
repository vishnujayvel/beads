package schema

import (
	"strings"
	"testing"
)

// TestLatestVersionIncludesMigration0075 pins the main slot the journal
// attribution column claims, directly above the id tombstones' (0074).
func TestLatestVersionIncludesMigration0075(t *testing.T) {
	const want = 75
	if got := LatestVersion(); got != want {
		t.Fatalf("LatestVersion() = %d, want %d (events journal attribution)", got, want)
	}
}

// TestLatestIgnoredVersionIncludesMigration0032 pins the ignored twin's slot,
// directly above the pre-upgrade events restore (ignored 0031).
func TestLatestIgnoredVersionIncludesMigration0032(t *testing.T) {
	const want = 32
	if got := LatestIgnoredVersion(); got != want {
		t.Fatalf("LatestIgnoredVersion() = %d, want %d (events journal attribution twin)", got, want)
	}
}

// TestMigration0075TwinsAddTheSameColumn checks the frozen bytes: both doors
// add the same nullable JSON column, so a fresh clone and an upgraded
// workspace converge on one journal shape.
func TestMigration0075TwinsAddTheSameColumn(t *testing.T) {
	const ddl = "ALTER TABLE bd_events_journal ADD COLUMN write_context LONGTEXT NULL"
	for _, f := range []struct {
		src  migrationSource
		name string
	}{
		{mainSource, "0075_add_events_journal_attribution.up.sql"},
		{ignoredSource, "0032_add_events_journal_attribution.up.sql"},
	} {
		data, err := f.src.files.ReadFile(f.src.dir + "/" + f.name)
		if err != nil {
			t.Fatalf("read %s: %v", f.name, err)
		}
		if !strings.Contains(string(data), ddl) {
			t.Errorf("%s does not add %q", f.name, ddl)
		}
	}
}

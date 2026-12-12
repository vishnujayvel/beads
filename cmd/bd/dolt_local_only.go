package main

import "github.com/steveyegge/beads/internal/config"

// isDoltLocalOnly reports whether this project has remote sync disabled via
// the dolt.local-only config key. When true, bd dolt push, pull, and
// remote add are no-ops or errors (be-3v2ou), and the JSONL import/export
// "no Dolt remote configured" warning is not printed (GH#5097).
func isDoltLocalOnly() bool {
	return config.GetBool("dolt.local-only")
}

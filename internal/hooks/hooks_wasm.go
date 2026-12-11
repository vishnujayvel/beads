//go:build js && wasm

package hooks

import (
	"context"

	"github.com/steveyegge/beads/internal/types"
)

func (*Runner) runHook(hookPath, event string, issue *types.Issue) (retErr error) {
	_, span := startHookSpan(context.Background(), hookPath, event, issue)
	defer func() { endHookSpan(span, retErr) }()

	return errHookExecutionUnsupported
}

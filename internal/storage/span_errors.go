package storage

import "github.com/steveyegge/beads/internal/telemetry/spanerr"

// SpanErrorClasses names the storage refusals for spanerr: their texts are
// fixed, so a failed storage span can say which refusal it was without quoting
// the input that drew it.
var SpanErrorClasses = []spanerr.Sentinel{
	{Err: ErrAlreadyClaimed, Class: "already_claimed"},
	{Err: ErrNotClaimable, Class: "not_claimable"},
	{Err: ErrAssigneeMismatch, Class: "assignee_mismatch"},
	{Err: ErrPrefixMismatch, Class: "prefix_mismatch"},
	{Err: ErrCloseBlocked, Class: "close_blocked"},
	{Err: ErrClaimBlocked, Class: "claim_blocked"},
	{Err: ErrCloseOpenChildren, Class: "close_open_children"},
	{Err: ErrAlreadyExists, Class: "already_exists"},
	{Err: ErrIdempotencyExpired, Class: "idempotency_expired"},
	{Err: ErrAlreadyIdentified, Class: "already_identified"},
	{Err: ErrVersionMismatch, Class: "version_mismatch"},
	{Err: ErrStatusMismatch, Class: "status_mismatch"},
	{Err: ErrNotesOverwrite, Class: "notes_overwrite"},
	{Err: ErrNotOwner, Class: "not_owner"},
	{Err: ErrCommitIndeterminate, Class: "commit_indeterminate"},
}

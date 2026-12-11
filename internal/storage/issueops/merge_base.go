package issueops

import (
	"context"
	"database/sql"
	"fmt"
)

// MergeBaseInTx returns the commit hash of the best common ancestor of refA
// and refB via Dolt's DOLT_MERGE_BASE(). Refs with no shared history fail
// with Dolt's "no common ancestor" error.
func MergeBaseInTx(ctx context.Context, tx DBTX, refA, refB string) (string, error) {
	if err := ValidateRef(refA); err != nil {
		return "", fmt.Errorf("invalid ref %q: %w", refA, err)
	}
	if err := ValidateRef(refB); err != nil {
		return "", fmt.Errorf("invalid ref %q: %w", refB, err)
	}
	var base sql.NullString
	if err := tx.QueryRowContext(ctx, "SELECT DOLT_MERGE_BASE(?, ?)", refA, refB).Scan(&base); err != nil {
		return "", fmt.Errorf("merge base of %s and %s: %w", refA, refB, err)
	}
	if !base.Valid || base.String == "" {
		return "", fmt.Errorf("merge base of %s and %s: no commit returned", refA, refB)
	}
	return base.String, nil
}

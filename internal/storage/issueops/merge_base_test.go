package issueops

import (
	"strings"
	"testing"
)

// TestMergeBaseInTxRejectsInvalidRefs checks the refs are validated before
// any query runs, so the nil DBTX is never touched.
func TestMergeBaseInTxRejectsInvalidRefs(t *testing.T) {
	cases := []struct{ a, b string }{
		{"", "main"},
		{"main", ""},
		{"main'; DROP TABLE issues; --", "main"},
		{"main", "HEAD@{1}"},
	}
	for _, c := range cases {
		_, err := MergeBaseInTx(t.Context(), nil, c.a, c.b)
		if err == nil || !strings.Contains(err.Error(), "invalid ref") {
			t.Errorf("MergeBaseInTx(%q, %q) = %v, want an invalid ref error", c.a, c.b, err)
		}
	}
}

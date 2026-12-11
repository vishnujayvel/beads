package issueops

import (
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// TestManagePinnedFlagFollowsTheStatus pins that a status transition moves the
// pinned flag with it unless the caller set the flag (GH#5884).
func TestManagePinnedFlagFollowsTheStatus(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		oldPinned bool
		updates   map[string]interface{}
		want      []interface{} // args appended for "`pinned` = ?"; nil = no clause
	}{
		{"into pinned sets the flag", false, map[string]interface{}{"status": "pinned"}, []interface{}{true}},
		{"into pinned as types.Status", false, map[string]interface{}{"status": types.StatusPinned}, []interface{}{true}},
		{"out of pinned clears the flag", true, map[string]interface{}{"status": "open"}, []interface{}{false}},
		{"out of pinned to closed clears the flag", true, map[string]interface{}{"status": types.StatusClosed}, []interface{}{false}},
		{"into pinned with the flag already set writes nothing", true, map[string]interface{}{"status": "pinned"}, nil},
		{"unpinned to another status writes nothing", false, map[string]interface{}{"status": "in_progress"}, nil},
		{"no status writes nothing", true, map[string]interface{}{"title": "x"}, nil},
		{"explicit flag wins over status pinned", false, map[string]interface{}{"status": "pinned", "pinned": false}, nil},
		{"explicit flag wins over leaving pinned", true, map[string]interface{}{"status": "open", "pinned": true}, nil},
		{"unrecognized status value writes nothing", false, map[string]interface{}{"status": 7}, nil},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old := &types.Issue{Pinned: tc.oldPinned}
			clauses, args := ManagePinnedFlag(old, tc.updates, []string{"title = ?"}, []interface{}{"keep"})
			if clauses[0] != "title = ?" || args[0] != "keep" {
				t.Fatalf("existing clause disturbed: %v / %v", clauses, args)
			}
			gotClauses, gotArgs := clauses[1:], args[1:]
			if tc.want == nil {
				if len(gotClauses) != 0 || len(gotArgs) != 0 {
					t.Fatalf("got %v / %v, want no pinned clause", gotClauses, gotArgs)
				}
				return
			}
			if len(gotClauses) != 1 || gotClauses[0] != "`pinned` = ?" || len(gotArgs) != 1 || gotArgs[0] != tc.want[0] {
				t.Fatalf("got %v / %v, want [`pinned` = ?] / %v", gotClauses, gotArgs, tc.want)
			}
		})
	}
}

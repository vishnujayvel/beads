package db

import (
	"reflect"
	"testing"
)

// TestDoltVersionControlSQLRepositoryHasNoPull pins #8434 item 2: the
// repository offers no Pull, because CALL DOLT_PULL writes the stored remote
// URL, credentials included, into its merge commit (bd-e2q8zs). A pull is a
// Fetch and then a Merge of the tracking ref.
func TestDoltVersionControlSQLRepositoryHasNoPull(t *testing.T) {
	repo := reflect.TypeOf((*DoltVersionControlSQLRepository)(nil)).Elem()
	if _, ok := repo.MethodByName("Pull"); ok {
		t.Fatal("DoltVersionControlSQLRepository has a Pull method; route a pull through Fetch and Merge instead")
	}
	impl := reflect.TypeOf(NewDoltVersionControlSQLRepository(nil))
	if _, ok := impl.MethodByName("Pull"); ok {
		t.Fatal("the SQL repository implements Pull; route a pull through Fetch and Merge instead")
	}
}

package graphstore_test

import (
	"context"
	"database/sql"
	"reflect"
	"sort"
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
)

// The interface covers every call of tillr-storage.md Section 6 and no method takes a
// callback, a SQL statement or a transaction handle.
func TestStoreInterfaceIsTheSectionSixCallsAndNothingWiderThanData(t *testing.T) {
	typ := reflect.TypeOf((*graphstore.Store)(nil)).Elem()
	var names []string
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		names = append(names, m.Name)
		for j := 0; j < m.Type.NumIn(); j++ {
			in := m.Type.In(j)
			if in.Kind() == reflect.Func {
				t.Errorf("%s takes a callback: %s", m.Name, in)
			}
			if in == reflect.TypeOf((*sql.Tx)(nil)) || in == reflect.TypeOf((*sql.DB)(nil)) || in == reflect.TypeOf((*sql.Conn)(nil)) {
				t.Errorf("%s takes a database handle: %s", m.Name, in)
			}
			if in.Kind() == reflect.Interface && in != reflect.TypeOf((*context.Context)(nil)).Elem() {
				t.Errorf("%s takes an interface that could carry a handle: %s", m.Name, in)
			}
			if in.Kind() == reflect.String && m.Name != "ReadItem" {
				t.Errorf("%s takes a bare string, which could be a statement", m.Name)
			}
		}
	}
	want := []string{"Transform", "Claim", "End", "Note", "CreateItem", "ReviseItem", "ChangeQueue",
		"TransformQueue", "ClaimQueueNode", "EndQueueNode", "NoteQueueNode", "RecordFact",
		"ReadItem", "ListReadyNodes", "ReadQueue", "EventsSince", "Head", "WaitPast"}
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) { // reflect lists methods sorted
		t.Fatalf("methods = %v, want %v", names, want)
	}
}

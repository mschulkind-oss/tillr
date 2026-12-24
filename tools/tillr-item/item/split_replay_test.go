package item_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStoredSplitPartIDPrefersRecordedID(t *testing.T) {
	if got := item.StoredSplitPartID("parent", item.SplitPart{Label: "a", ItemID: "item-part-build-cache"}); got != "item-part-build-cache" {
		t.Errorf("recorded id = %q", got)
	}
	if got, want := item.StoredSplitPartID("parent", item.SplitPart{Label: "a"}), item.SplitPartID("parent", "a"); got != want {
		t.Errorf("legacy id = %q, want %q", got, want)
	}
}

// An explicit empty list is omitted when the statement is stored, so a replay of the
// same bytes must still match what was stored.
func TestSplitReplayAcceptsEmptyCriteria(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, t.TempDir()+"/state.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var parent string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title: "Parent", Words: []byte("Build A and B."), Criteria: []string{"A works; B works."},
			Ordinary: true, At: at, Destination: item.Destination{To: "last"},
		})
		parent = env.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const filed = `{"parts":[
		{"label":"a","title":"Part A","share":"Deliver A","leaves":{"b":"Deliver B"},"criteria":[],"follows":[],"required":true},
		{"label":"b","title":"Part B","share":"Deliver B","leaves":{"a":"Deliver A"},"criteria":[],"required":true}],
		"coverage":{"c5":[{"clause":"A works;","part":"a"},{"clause":"B works.","part":"b"}]},"failing":[]}`
	file := func(change func(*item.SplitStatement)) (map[string]string, error) {
		var st item.SplitStatement
		if err := json.Unmarshal([]byte(filed), &st); err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(&st)
		}
		var ids map[string]string
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			ids, err = item.FileSplit(ctx, tx, parent, st, at)
			return err
		})
		return ids, err
	}
	first, err := file(nil)
	if err != nil {
		t.Fatal(err)
	}
	if replayed, err := file(nil); err != nil || !reflect.DeepEqual(replayed, first) {
		t.Fatalf("split replay = %v, %v; want %v", replayed, err, first)
	}
	if _, err := file(func(st *item.SplitStatement) { st.Parts[0].Criteria = []string{"A is fast"} }); err == nil {
		t.Fatal("a split with different criteria was accepted as a replay")
	}

	extend := func() (map[string]string, error) {
		var ext item.SplitExtension
		if err := json.Unmarshal([]byte(`{"parts":[{"label":"c","title":"Part C","share":"Deliver C","criteria":[],"required":true}]}`), &ext); err != nil {
			t.Fatal(err)
		}
		var ids map[string]string
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			ids, err = item.ExtendSplit(ctx, tx, parent, ext, at)
			return err
		})
		return ids, err
	}
	added, err := extend()
	if err != nil {
		t.Fatal(err)
	}
	if replayed, err := extend(); err != nil || !reflect.DeepEqual(replayed, added) {
		t.Fatalf("extension replay = %v, %v; want %v", replayed, err, added)
	}
}

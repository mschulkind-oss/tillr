package store_test

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	bulkKind    = "store.narrow_test.bulk"
	startedKind = "store.narrow_test.started"
	doneKind    = "store.narrow_test.done"
	itemKind    = "store.narrow_test.item"
	hugeKind    = "store.narrow_test.huge"
	otherKindA  = "store.narrow_test.other_a"
	otherKindB  = "store.narrow_test.other_b"
)

func init() {
	for _, kind := range []string{bulkKind, startedKind, doneKind, itemKind, hugeKind, otherKindA, otherKindB} {
		if err := event.Register(kind, "store"); err != nil {
			panic(err)
		}
	}
}

func appendKinds(t *testing.T, s *store.Store, kinds ...string) {
	t.Helper()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for i, kind := range kinds {
			e := event.Event{Kind: kind, Payload: []byte(`{}`), At: time.Unix(int64(i), 0).UTC()}
			if kind == itemKind {
				id := "item-1"
				e.ObjectType, e.ObjectID = "item", &id
			}
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func selectedRead(t *testing.T, s *store.Store, since int64, sel store.EventSelection) []event.Event {
	t.Helper()
	var out []event.Event
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		out, err = r.EventsSelected(since, sel)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// The observatory's snapshot folds the same few kinds on every request over a log that is
// mostly worker records. With the narrow cache on, a repeated selected read reads from SQLite
// only the selected events committed since, answers exactly what an uncached read answers,
// and never holds or reads the unselected bulk.
func TestSelectedEventCacheReadsOnlyTheSelectedEventsCommittedSince(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.sqlite3")
	s, err := store.InitFixture(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	bulk := make([]string, 300)
	for i := range bulk {
		bulk[i] = bulkKind
	}
	appendKinds(t, s, append(bulk, startedKind, itemKind, doneKind)...)
	sel := store.EventSelection{Kinds: []string{startedKind, doneKind}, ObjectTypes: []string{"item"}}
	want := selectedRead(t, s, 0, sel) // uncached: the reference answer
	if len(want) != 3 {
		t.Fatalf("fixture: %d selected events, want 3", len(want))
	}

	t.Cleanup(store.SetSelectedEventCache(true))
	cached, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cached.Close() })
	if got := selectedRead(t, cached, 0, sel); !reflect.DeepEqual(got, want) {
		t.Fatalf("the first cached read = %v, want %v", got, want)
	}
	appendKinds(t, s, bulkKind, startedKind, bulkKind, itemKind)
	before := store.EventRowsRead()
	got := selectedRead(t, cached, 0, sel)
	if read := store.EventRowsRead() - before; read != 2 {
		t.Fatalf("the repeat read %d event rows from SQLite; want the 2 selected ones committed since", read)
	}
	if ref := selectedRead(t, s, 0, sel); !reflect.DeepEqual(got, ref) || len(got) != 5 {
		t.Fatalf("the repeat read = %d events, want the uncached answer %d (5): %v", len(got), len(ref), got)
	}
	// since still narrows a cached answer, and a whole-log read is not served from the cache.
	if got := selectedRead(t, cached, want[1].Seq, sel); len(got) != 3 || got[0].Seq <= want[1].Seq {
		t.Fatalf("the read since seq %d answered %v", want[1].Seq, got)
	}
}

func appendPayloadEvents(t *testing.T, s *store.Store, kind string, count, payloadBytes int) {
	t.Helper()
	payload := `{"d":"` + strings.Repeat("x", payloadBytes) + `"}`
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for i := 0; i < count; i++ {
			if _, err := tx.Append(event.Event{
				Kind:    kind,
				Payload: []byte(payload),
				At:      time.Unix(int64(i), 0).UTC(),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestSelectedEventCacheBoundsRetainedBytesWithLRUEviction proves the narrow cache enforces
// both its per-key cap (refusing to pin huge kinds in RAM) and its total per-store byte
// budget via LRU eviction.
func TestSelectedEventCacheBoundsRetainedBytesWithLRUEviction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bounded.sqlite3")
	s, err := store.InitFixture(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	// otherKindA and otherKindB are ~5 KiB each; hugeKind is ~15 KiB.
	appendPayloadEvents(t, s, otherKindA, 10, 400)
	appendPayloadEvents(t, s, otherKindB, 10, 400)
	appendPayloadEvents(t, s, hugeKind, 20, 600)

	t.Cleanup(store.SetSelectedEventCache(true))
	// Total budget = 8 KiB, per-key cap = 8 KiB:
	// - otherKindA (~5.5 KiB) fits alone.
	// - otherKindB (~5.5 KiB) fits alone and evicts otherKindA via LRU.
	// - hugeKind (~15 KiB) exceeds per-key cap and is streamed without being retained.
	const maxTotal = 8 << 10
	const maxKey = 8 << 10
	t.Cleanup(store.SetSelectedEventCacheBudget(maxTotal, maxKey))

	cached, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cached.Close() })

	if got := selectedRead(t, cached, 0, store.EventSelection{Kinds: []string{otherKindA}}); len(got) != 10 {
		t.Fatalf("otherKindA = %d events, want 10", len(got))
	}
	bytesA, keysA := store.SelectedEventCacheStats(path)
	if keysA != 1 || bytesA <= 0 || bytesA > maxTotal {
		t.Fatalf("after otherKindA: keys=%d bytes=%d (maxTotal=%d)", keysA, bytesA, maxTotal)
	}

	if got := selectedRead(t, cached, 0, store.EventSelection{Kinds: []string{otherKindB}}); len(got) != 10 {
		t.Fatalf("otherKindB = %d events, want 10", len(got))
	}
	bytesB, keysB := store.SelectedEventCacheStats(path)
	if keysB != 1 || bytesB > maxTotal {
		t.Fatalf("after otherKindB (LRU eviction expected): keys=%d bytes=%d (maxTotal=%d)", keysB, bytesB, maxTotal)
	}

	// Reading hugeKind returns all 20 events accurately without exceeding budget or retaining hugeKind.
	if got := selectedRead(t, cached, 0, store.EventSelection{Kinds: []string{hugeKind}}); len(got) != 20 {
		t.Fatalf("hugeKind = %d events, want 20", len(got))
	}
	bytesHuge, keysHuge := store.SelectedEventCacheStats(path)
	if keysHuge != 1 || bytesHuge != bytesB || bytesHuge > maxTotal {
		t.Fatalf("after hugeKind: keys=%d bytes=%d (want unchanged keys=1 bytes=%d <= %d)", keysHuge, bytesHuge, bytesB, maxTotal)
	}
}

// TestSelectedEventCacheColdSinceDoesNotBackfillHistory proves that incremental delta reads
// (since > 0) on an uncached or evicted key query SQLite only for seq > since and never
// backfill or retain 0..since in memory.
func TestSelectedEventCacheColdSinceDoesNotBackfillHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cold_since.sqlite3")
	s, err := store.InitFixture(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	appendPayloadEvents(t, s, startedKind, 200, 200)
	all := selectedRead(t, s, 0, store.EventSelection{Kinds: []string{startedKind}})
	if len(all) != 200 {
		t.Fatalf("fixture = %d events, want 200", len(all))
	}
	highSeq := all[len(all)-1].Seq

	t.Cleanup(store.SetSelectedEventCache(true))
	cached, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cached.Close() })

	// Steady-state since == head reads 0 event rows and retains 0 bytes.
	before := store.EventRowsRead()
	if got := selectedRead(t, cached, highSeq, store.EventSelection{Kinds: []string{startedKind}}); len(got) != 0 {
		t.Fatalf("since==head returned %d events, want 0", len(got))
	}
	if read := store.EventRowsRead() - before; read != 0 {
		t.Fatalf("since==head read %d rows, want 0", read)
	}

	// Append 2 new events and read with since == highSeq on a still-cold cache:
	// must read only the 2 delta rows and retain 0 bytes in c.narrow.
	appendPayloadEvents(t, s, startedKind, 2, 200)
	before = store.EventRowsRead()
	got := selectedRead(t, cached, highSeq, store.EventSelection{Kinds: []string{startedKind}})
	if len(got) != 2 {
		t.Fatalf("delta read returned %d events, want 2", len(got))
	}
	if read := store.EventRowsRead() - before; read != 2 {
		t.Fatalf("cold since>0 read %d rows from SQLite, want 2 (no 0..since backfill)", read)
	}
	if bytes, keys := store.SelectedEventCacheStats(path); bytes != 0 || keys != 0 {
		t.Fatalf("cold since>0 populated narrow cache: keys=%d bytes=%d, want 0/0", keys, bytes)
	}
}

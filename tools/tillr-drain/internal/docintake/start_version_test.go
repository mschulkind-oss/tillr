package docintake

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadAllItemContentVersionsCacheAndInvalidation(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatalf("InitFixture: %v", err)
	}
	defer s.Close()

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, prose, updated_at)
			VALUES ('item-a', 'Title A', 'in-queue', 'Prose A', 100),
			       ('item-b', 'Title B', 'in-queue', 'Prose B', 100)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class)
			VALUES ('item-a', 'c1', 'criterion 1', 'open', 'verification-only')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	readAll := func(rd *store.Store) map[string]string {
		t.Helper()
		var out map[string]string
		if err := rd.ReadTx(ctx, func(r *store.Reader) error {
			schema, err := ReadVersionSchema(r)
			if err != nil {
				return err
			}
			out, err = ReadAllItemContentVersions(r, schema)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. Cold read: 1 full scan, agrees with per-item ReadItemContentVersion.
	beforeScans := ContentVersionFullScans.Load()
	v1 := readAll(s)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 1 {
		t.Fatalf("cold read performed %d full scans, want 1", got)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		schema, _ := ReadVersionSchema(r)
		for _, id := range []string{"item-a", "item-b"} {
			single, err := ReadItemContentVersion(r, schema, id)
			if err != nil {
				return err
			}
			if v1[id] == "" || v1[id] != single {
				t.Fatalf("%s: bulk %q != single %q", id, v1[id], single)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Mutating the returned map must not corrupt the cached snapshot.
	v1["item-a"] = "corrupted"

	// 2. Repeated ReadTx with no DB writes: 0 full scans, exact original value.
	beforeScans = ContentVersionFullScans.Load()
	v2 := readAll(s)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 0 {
		t.Fatalf("warm unchanged read performed %d full scans, want 0", got)
	}
	if v2["item-a"] == "corrupted" || v2["item-b"] != v1["item-b"] {
		t.Fatalf("cache was corrupted or mismatched: %+v", v2)
	}

	// 3. Unrelated non-item event advances EventHeadSeq & DataVersion: still 0 full scans.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		runID := "run-1"
		_, err := tx.Append(event.Event{
			Kind:       procguard.RunScratchProcessKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    []byte(`{"run_id":"run-1","live_count":0}`),
			At:         now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeScans = ContentVersionFullScans.Load()
	v3 := readAll(s)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 0 {
		t.Fatalf("non-item event read performed %d full scans, want 0", got)
	}
	if v3["item-a"] != v2["item-a"] || v3["item-b"] != v2["item-b"] {
		t.Fatalf("versions changed unexpectedly on non-item event: %+v vs %+v", v3, v2)
	}

	// 4. Item conflict event invalidates cache and updates item-a version.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conf-1",
			ItemID:     "item-a",
			RunID:      "run-1",
			Text:       "clarify scope",
			WaitingOn:  "design",
			Status:     "raised",
		}, now.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	beforeScans = ContentVersionFullScans.Load()
	v4 := readAll(s)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 1 {
		t.Fatalf("item conflict event performed %d full scans, want 1", got)
	}
	if v4["item-a"] == v3["item-a"] {
		t.Fatalf("item-a version did not change after conflict event")
	}
	if v4["item-b"] != v3["item-b"] {
		t.Fatalf("item-b version changed unexpectedly")
	}

	// 5. Direct SQL UPDATE without appending an event (and fresh OpenRead handle) invalidates cache.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET title = 'Updated Title B' WHERE item_id = 'item-b'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rs, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	beforeScans = ContentVersionFullScans.Load()
	v5 := readAll(rs)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 1 {
		t.Fatalf("direct SQL UPDATE performed %d full scans, want 1", got)
	}
	if v5["item-b"] == v4["item-b"] {
		t.Fatalf("item-b version did not change after direct SQL UPDATE")
	}

	// 5b. Direct SQL UPDATE alongside a non-item event (EventHeadSeq advances without an item.* event)
	// must still invalidate the cache rather than serving stale item versions via Fast path 2.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]' WHERE item_id = 'item-b'`); err != nil {
			return err
		}
		runID := "run-1b"
		_, err := tx.Append(event.Event{
			Kind:       procguard.RunScratchProcessKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    []byte(`{"run_id":"run-1b","live_count":0}`),
			At:         now.Add(1500 * time.Millisecond),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeScans = ContentVersionFullScans.Load()
	v5b := readAll(rs)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 1 {
		t.Fatalf("direct SQL UPDATE + non-item event performed %d full scans, want 1", got)
	}
	if v5b["item-b"] == v5["item-b"] {
		t.Fatalf("item-b version did not change after direct SQL UPDATE + non-item event")
	}
	v5 = v5b

	// 6. Edge insert alongside a non-item event invalidates via edgeCount change.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES ('item-a', 'item-b', 'blocked_by')`); err != nil {
			return err
		}
		runID := "run-2"
		_, err := tx.Append(event.Event{
			Kind:       procguard.RunScratchProcessKind,
			ObjectType: "run",
			ObjectID:   &runID,
			Payload:    []byte(`{"run_id":"run-2","live_count":0}`),
			At:         now.Add(2 * time.Second),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	beforeScans = ContentVersionFullScans.Load()
	v6 := readAll(rs)
	if got := ContentVersionFullScans.Load() - beforeScans; got != 1 {
		t.Fatalf("item_edges insert performed %d full scans, want 1", got)
	}
	if v6["item-a"] == v5["item-a"] {
		t.Fatalf("item-a version did not change after edge insert")
	}

	// 7. Separate store path has an independent cache entry.
	otherPath := filepath.Join(t.TempDir(), "other.db")
	other, err := store.InitFixture(ctx, otherPath)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('item-other', 'Other', 'in-queue', 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	vOther := readAll(other)
	if len(vOther) != 1 || vOther["item-other"] == "" {
		t.Fatalf("other store returned unexpected versions: %+v", vOther)
	}
}

func BenchmarkReadAllItemContentVersionsCached(b *testing.B) {
	ctx := context.Background()
	storePath := filepath.Join(b.TempDir(), "bench.db")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()

	prose := strings.Repeat("Detailed design prose paragraph for content version hashing.\n", 40)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 300; i++ {
			id := fmt.Sprintf("item-%04d", i)
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, prose, updated_at) VALUES (?, ?, 'in-queue', ?, 100)`,
				id, "Title "+id, prose); err != nil {
				return err
			}
			for c := 0; c < 3; c++ {
				if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class) VALUES (?, ?, ?, 'open', 'verification-only')`,
					id, fmt.Sprintf("c%d", c), "Criterion text for "+id); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		b.Fatal(err)
	}

	// Warm cache once.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		schema, _ := ReadVersionSchema(r)
		_, err := ReadAllItemContentVersions(r, schema)
		return err
	}); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	beforeScans := ContentVersionFullScans.Load()
	for i := 0; i < b.N; i++ {
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			schema, _ := ReadVersionSchema(r)
			_, err := ReadAllItemContentVersions(r, schema)
			return err
		}); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(ContentVersionFullScans.Load()-beforeScans)/float64(b.N), "fullscans/op")
}

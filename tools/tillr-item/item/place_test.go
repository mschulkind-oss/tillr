package item_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlaceAfterRankedQueueDoesNotUseUnrankedTailAsOpenBoundary(t *testing.T) {
	s := syncStore(t)
	const ranked = 649
	const tail = 64
	before := map[string]string{}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for i := 0; i < ranked; i++ {
			id := fmt.Sprintf("item-ranked-%03d", i)
			prefix := 'a'
			n := i
			if i >= 83 {
				prefix = 'z'
				n = i - 83
			}
			rank := fmt.Sprintf("%c%05d", prefix, n)
			before[id] = rank
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,'in-queue',?,0)`, id, id, rank); err != nil {
				return err
			}
		}
		for i := 0; i < tail; i++ {
			id := fmt.Sprintf("item-roadmap-tail-%02d", i)
			before[id] = ""
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES(?,?,'in-queue','','docs/roadmap.md',0)`, id, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-alert','Alert','in-queue','',0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Place(context.Background(), tx, "item-alert", item.Destination{To: "last"}, syncAt, "tillr-alert-route", "tillr-drain")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	positions := []string{}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id FROM items WHERE state='in-queue' ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END,rank,item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			positions = append(positions, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(positions) <= ranked || positions[ranked] != "item-alert" {
		t.Fatalf("alert position in %d ranked rows = %d, want 650", ranked, indexOf(positions, "item-alert")+1)
	}
	assertRanksUnchanged(t, s, before)
}

func TestPlaceAndRoadmapSyncPreserveUnrankedTail(t *testing.T) {
	s := syncStore(t)
	before := map[string]string{
		"item-before":         "zy0bxzu2",
		"item-roadmap-tail-a": "",
		"item-roadmap-tail-z": "",
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-before','Before','in-queue','zy0bxzu2',0)`); err != nil {
			return err
		}
		for _, id := range []string{"item-roadmap-tail-a", "item-roadmap-tail-z"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES(?,?,'in-queue','','docs/roadmap.md',0)`, id, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-alert','Alert','in-queue','',0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const cutoff = "zy0bxzu2"
	beforeMembership := cutoffMembership(t, s, cutoff, before)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Place(context.Background(), tx, "item-alert", item.Destination{After: "item-before"}, syncAt, "tillr-alert-route", "tillr-drain")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRanksUnchanged(t, s, before)
	if got := cutoffMembership(t, s, cutoff, before); !equalMembership(beforeMembership, got) {
		t.Fatalf("cutoff membership changed after place: %v -> %v", beforeMembership, got)
	}

	in := item.SyncInput{
		Partial:  true,
		Roadmaps: []string{"docs/other-roadmap.md"},
		Documents: []item.SyncDocument{
			doc("docs/other-roadmap.md", "## Next\n"+fromBlock("item-sync-other", "")),
		},
		At: syncAt.Add(time.Minute),
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertRanksUnchanged(t, s, before)
	if got := cutoffMembership(t, s, cutoff, before); !equalMembership(beforeMembership, got) {
		t.Fatalf("cutoff membership changed after sync: %v -> %v", beforeMembership, got)
	}
}

func indexOf(values []string, want string) int {
	for i, value := range values {
		if value == want {
			return i
		}
	}
	return -1
}

func assertRanksUnchanged(t *testing.T, s *store.Store, want map[string]string) {
	t.Helper()
	for id, rank := range want {
		if got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, id); got != rank {
			t.Fatalf("rank for %s changed from %q to %q", id, rank, got)
		}
	}
}

func cutoffMembership(t *testing.T, s *store.Store, cutoff string, items map[string]string) map[string]bool {
	t.Helper()
	got := make(map[string]bool, len(items))
	for id := range items {
		var rank string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT rank FROM items WHERE item_id=?`, id).Scan(&rank)
		}); err != nil {
			t.Fatal(err)
		}
		got[id] = rank != "" && rank <= cutoff
	}
	return got
}

func equalMembership(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for id, member := range a {
		if b[id] != member {
			return false
		}
	}
	return true
}

func TestPlaceLastExhaustedGapPreservesRoadmapRanksAndCutoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	roadmapRanks := map[string]string{}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for i := 1; i <= 120; i++ {
			id := fmt.Sprintf("item-roadmap-%03d", i)
			rank := fmt.Sprintf("r-%05d", i*10)
			roadmapRanks[id] = rank
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES(?,?,'in-queue',?,'docs/roadmap.md',0)`, id, id, rank); err != nil {
				return err
			}
		}
		exhausted := "r-99999" + strings.Repeat("m", 64-len("r-99999"))
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-alert-old','old alert','in-queue',?,0)`, exhausted)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-alert-new','new alert','in-queue','',0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	const cutoff = "r-00800"
	countCutoff := func() int {
		var count int
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM items WHERE state='in-queue' AND roadmap_file != '' AND rank <= ?`, cutoff).Scan(&count)
		}); err != nil {
			t.Fatal(err)
		}
		return count
	}
	beforeCutoff := countCutoff()

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Place(context.Background(), tx, "item-alert-new", item.Destination{To: "last"}, time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC), "tillr-alert-route", "tillr-drain")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if after := countCutoff(); after != beforeCutoff {
		t.Fatalf("roadmap cutoff membership changed from %d to %d", beforeCutoff, after)
	}
	for id, want := range roadmapRanks {
		var got string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT rank FROM items WHERE item_id=?`, id).Scan(&got)
		}); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("roadmap rank for %s changed from %q to %q", id, want, got)
		}
	}
	var last string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM items ORDER BY CASE WHEN rank='' THEN 1 ELSE 0 END DESC,rank DESC,item_id DESC LIMIT 1`).Scan(&last)
	}); err != nil {
		t.Fatal(err)
	}
	if last != "item-alert-new" {
		t.Fatalf("last item = %q, want item-alert-new", last)
	}
}

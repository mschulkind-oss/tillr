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

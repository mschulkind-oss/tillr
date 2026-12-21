package drain

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSyncForwardsRoadmapsInOrderEveryTime(t *testing.T) {
	t.Parallel()
	for _, roadmaps := range [][]string{nil, {}, {"docs/b/roadmap.md", "docs/a/roadmap.md"}} {
		t.Run(strings.Join(roadmaps, ","), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			log := filepath.Join(dir, "args")
			child := filepath.Join(dir, "item")
			body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$SYNC_ARGS\"\nprintf '{\"kind\":\"item.sync\",\"payload\":{}}\\n'\n"
			if err := writeForkSafe(child, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			steps := &ProcessSteps{Root: dir, Store: filepath.Join(dir, "fixture.db"), ItemBin: child, SyncRoadmaps: roadmaps, ChildEnv: []string{"SYNC_ARGS=" + log}}
			for call := 0; call < 2; call++ {
				if _, err := steps.Sync(context.Background()); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				args := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
				var got []string
				for i := 0; i < len(args); i++ {
					if args[i] == "--roadmap" {
						i++
						if i == len(args) {
							t.Fatal("roadmap flag has no value")
						}
						got = append(got, args[i])
					}
				}
				if len(roadmaps) == 0 {
					if len(got) != 0 {
						t.Fatalf("empty scope forwarded flags: %v", args)
					}
				} else if !reflect.DeepEqual(got, roadmaps) {
					t.Fatalf("call %d roadmaps = %v, want %v", call, got, roadmaps)
				}
			}
		})
	}
}

// TestNarrowedSyncSettlesPlacementBesideSourceTiedWithAnUnreadItem is the rank-gap
// regression: a source and an unread in-queue item share one rank key, so no key
// lies between them. A narrowed sync (the settle path) that read the source must
// place the new companion beside it without re-keying the unread item.
func TestNarrowedSyncSettlesPlacementBesideSourceTiedWithAnUnreadItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	block := func(id, from string) string {
		attr := ""
		if from != "" {
			attr = ` from="` + from + `"`
		}
		return "### " + id + "\n\n<!-- tillr: item id=\"" + id + "\" paths=\"tools/x/\"" + attr + " -->\n- **c1:** done\n\n"
	}
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	sync := func(partial bool, docs ...item.SyncDocument) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Partial: partial, Documents: docs, At: at})
			return err
		})
	}
	if err := sync(false, item.SyncDocument{Path: "docs/plan.md", Content: []byte("# Plan\n\n" + block("item-gp1", "") + block("item-oc4", ""))}); err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET rank='r-01520' WHERE item_id IN ('item-gp1','item-oc4')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only the plan document is read; item-oc4 lives in another document.
	plan := "# Plan\n\n" + block("item-gp1", "") + block("item-gp9a", "item-gp1")
	if err := sync(true, item.SyncDocument{Path: "docs/plan.md", Content: []byte(plan)}); err != nil {
		t.Fatalf("narrowed sync refused the placement: %v", err)
	}
	ranks := map[string]string{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, rank FROM items`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, rank string
			if err := rows.Scan(&id, &rank); err != nil {
				return err
			}
			ranks[id] = rank
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if ranks["item-oc4"] != "r-01520" {
		t.Fatalf("unread item re-keyed to %q", ranks["item-oc4"])
	}
	// Within a shared rank the store orders by item id, so the companion sits beside
	// its source when its id sorts between the source and the unread item.
	var order []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id FROM items ORDER BY rank, item_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			order = append(order, id)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "item-gp1,item-gp9a,item-oc4" {
		t.Fatalf("companion not placed between its source and the unread item: order %v, ranks %v", order, ranks)
	}
}

// TestNarrowedSyncSettlesPlacementBetweenTwoUnreadTiedNeighbors is the follow-up
// rank-gap regression: the source's own block was removed from the read document
// and its next neighbor lives in another document, so both tied neighbors are
// unread. The new item takes the tie key and neither unread item is re-keyed.
func TestNarrowedSyncSettlesPlacementBetweenTwoUnreadTiedNeighbors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	block := func(id, from string) string {
		attr := ""
		if from != "" {
			attr = ` from="` + from + `"`
		}
		return "### " + id + "\n\n<!-- tillr: item id=\"" + id + "\" paths=\"tools/x/\"" + attr + " -->\n- **c1:** done\n\n"
	}
	at := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	sync := func(partial bool, docs ...item.SyncDocument) error {
		return s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Partial: partial, Documents: docs, At: at})
			return err
		})
	}
	if err := sync(false, item.SyncDocument{Path: "docs/plan.md", Content: []byte("# Plan\n\n" + block("item-gp1", ""))},
		item.SyncDocument{Path: "docs/other.md", Content: []byte("# Other\n\n" + block("item-oc4", ""))}); err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET rank='r-01520' WHERE item_id IN ('item-gp1','item-oc4')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// item-gp1 is no longer in the plan document, so the narrowed sync did not read it.
	plan := "# Plan\n\n" + block("item-gp9a", "item-gp1")
	if err := sync(true, item.SyncDocument{Path: "docs/plan.md", Content: []byte(plan)}); err != nil {
		t.Fatalf("narrowed sync refused the placement: %v", err)
	}
	ranks := map[string]string{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, rank FROM items`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, rank string
			if err := rows.Scan(&id, &rank); err != nil {
				return err
			}
			ranks[id] = rank
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if ranks["item-gp1"] != "r-01520" || ranks["item-oc4"] != "r-01520" || ranks["item-gp9a"] != "r-01520" {
		t.Fatalf("want every key r-01520, got %v", ranks)
	}
}

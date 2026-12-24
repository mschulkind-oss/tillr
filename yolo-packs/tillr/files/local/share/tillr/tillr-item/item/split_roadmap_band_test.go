package item_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// A roadmap-backed parent at r-00020 with 60 crowded non-roadmap siblings between
// r-00010 and r-00020: FileSplit files ordered parts inside that band, leaves every
// roadmap rank unchanged, and keeps the parent's dependency on its parts.
func TestFileSplitRoadmapBandCrowdedGapKeepsRanksAndOrder(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	var parentID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []string{
			`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-a','a','in-queue','r-00010','docs/tillr/roadmap.md',0)`,
			`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-b','b','in-queue','r-00020','docs/tillr/roadmap.md',0)`,
		} {
			if _, err := tx.Exec(row); err != nil {
				return err
			}
		}
		for i := 0; i < 60; i++ {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,'in-queue',?,0)`,
				fmt.Sprintf("item-filler-%02d", i), "f", fmt.Sprintf("r-0001000%02d", i)); err != nil {
				return err
			}
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words: []byte("Split me."), Title: "Split me", Destination: item.Destination{To: "last"},
			At: syncAt, By: "owner", Via: "cli",
		})
		if err != nil {
			return err
		}
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &body); err != nil {
			return err
		}
		parentID = body.ItemID
		_, err = tx.Exec(`UPDATE items SET rank='r-00020', roadmap_file='docs/tillr/roadmap.md' WHERE item_id=?`, parentID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	stmt := item.SplitStatement{
		Parts: []item.SplitPart{
			{Label: "alpha", Title: "Handle alpha", Share: "Handle the alpha case.", Leaves: map[string]string{"beta": "Handle the beta case."}, Required: boolPtr(true)},
			{Label: "beta", Title: "Handle beta", Share: "Handle the beta case.", Leaves: map[string]string{"alpha": "Handle the alpha case."}, Required: boolPtr(true)},
		},
		Coverage: map[string][]item.SplitCoverage{},
	}
	var partIDs map[string]string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		partIDs, err = item.FileSplit(ctx, tx, parentID, stmt, syncAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("FileSplit in crowded roadmap band: %v", err)
	}
	alpha := rankOf(t, s, partIDs["alpha"])
	beta := rankOf(t, s, partIDs["beta"])
	for label, rank := range map[string]string{"alpha": alpha, "beta": beta} {
		if rank <= "r-00010" || rank >= "r-00020" || len(rank) > 64 {
			t.Fatalf("part %s rank %q not inside roadmap band (r-00010, r-00020)", label, rank)
		}
	}
	if alpha >= beta {
		t.Fatalf("parts out of order: alpha %q, beta %q", alpha, beta)
	}
	if got := rankOf(t, s, parentID); got != "r-00020" {
		t.Fatalf("parent rank changed to %q", got)
	}
	assertRanksUnchanged(t, s, map[string]string{"item-roadmap-a": "r-00010", "item-roadmap-b": "r-00020"})

	// ExtendSplit into the same crowded band: the new part stays inside the band,
	// and an exact replay returns the same IDs without writing events.
	ext := item.SplitExtension{Parts: []item.SplitPart{
		{Label: "gamma", Title: "Handle gamma", Share: "Handle the gamma case.", Leaves: map[string]string{"alpha": "Handle the alpha case."}, Follows: []string{"beta"}, Required: boolPtr(true)},
	}}
	var extIDs map[string]string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		extIDs, err = item.ExtendSplit(ctx, tx, parentID, ext, syncAt.Add(2*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("ExtendSplit in crowded roadmap band: %v", err)
	}
	gamma := rankOf(t, s, extIDs["gamma"])
	if gamma <= "r-00010" || gamma >= "r-00020" || gamma <= beta {
		t.Fatalf("extension part rank %q not after beta %q inside the band", gamma, beta)
	}
	var before int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events`).Scan(&before)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		replay, err := item.ExtendSplit(ctx, tx, parentID, ext, syncAt.Add(3*time.Minute))
		if err != nil {
			return err
		}
		if replay["gamma"] != extIDs["gamma"] {
			t.Fatalf("replay id %q != %q", replay["gamma"], extIDs["gamma"])
		}
		return nil
	}); err != nil {
		t.Fatalf("ExtendSplit replay: %v", err)
	}
	var after int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events`).Scan(&after)
	}); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("ExtendSplit replay appended %d events", after-before)
	}
	assertRanksUnchanged(t, s, map[string]string{"item-roadmap-a": "r-00010", "item-roadmap-b": "r-00020"})
}

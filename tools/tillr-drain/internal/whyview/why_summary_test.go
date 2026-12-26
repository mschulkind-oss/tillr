package whyview

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhySummaryMilestoneAdmissionAndBlockedItems(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	parent := "item-milestone-parent"
	child := item.SplitPartID(parent, "required")
	prerequisite := "item-split-prerequisite"
	legacy := "item-unmilestoned-legacy"
	blockedWithoutPlan := "item-blocked-without-plan"
	m1Member := "item-milestone-one-member"
	statement, err := json.Marshal(item.SplitStatement{Parts: []item.SplitPart{{Label: "required", ItemID: child}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []struct{ id, state, milestone, rank string }{
			{parent, "in-queue", "M2", "a"},
			{child, "in-queue", "", "b"},
			{prerequisite, "in-queue", "", "c"},
			{legacy, "in-queue", "", "z"},
			{blockedWithoutPlan, "in-queue", "M1", "d"},
			{m1Member, "in-queue", "M1", "e"},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,roadmap_milestone) VALUES(?,?,?,1,?,?)`, row.id, row.id, row.state, row.rank, row.milestone); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id IN (?,?)`, prerequisite, blockedWithoutPlan); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_splits(parent_id,statement) VALUES(?,?)`, parent, statement); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by) VALUES(?,?)`, child, prerequisite)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	plan := &readiness.QueueDisposition{Complete: true, Items: map[string]readiness.QueueDispositionItem{
		parent:       {Runnable: true},
		child:        {Runnable: true},
		m1Member:     {Runnable: true},
		prerequisite: {Hold: readiness.QueueHoldSummary{Reason: "dependency"}},
		legacy:       {Hold: readiness.QueueHoldSummary{Reason: "dependency"}},
	}}
	out := WhyCachedSummary{Cutoff: &WhyCutoffSummary{Name: "M2", AdmittedOnly: true}, Disposition: &WhyDispositionSummary{}, Buckets: map[holdrules.Bucket]int{}, HoldsByReason: []WhyHoldReason{}}
	cutoff := &heavy.MilestoneCutoff{Kind: "milestone", Milestone: "M2", Target: "M2", Rank: "b"}
	if err := s.ReadTx(ctx, func(r *store.Reader) error { return out.readQueue(r, cutoff, plan) }); err != nil {
		t.Fatal(err)
	}
	if out.Cutoff == nil || out.Cutoff.PastCutoff != 1 {
		t.Fatalf("past-cutoff = %+v, want only legacy un-milestoned item held", out.Cutoff)
	}
	if out.Disposition.Total != 6 || out.Disposition.Covered != 6 {
		t.Fatalf("disposition = %+v; state-blocked admitted item must be covered", out.Disposition)
	}
	foundBlocked := false
	for _, hold := range out.HoldsByReason {
		if hold.Reason == "dependency" && hold.Count == 1 {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("expected admitted state-blocked item in holds by reason: %+v", out.HoldsByReason)
	}
	if out.Buckets[holdrules.BucketWaiting] != 1 {
		t.Fatalf("state-blocked item absent from waiting bucket: %v", out.Buckets)
	}
}

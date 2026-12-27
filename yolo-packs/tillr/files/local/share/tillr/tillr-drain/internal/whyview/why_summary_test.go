package whyview

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReadWhyCachedSummaryMatchesReadinessProjection(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i, row := range []struct{ id, rank string }{
			{"ready", "a"}, {"wait", "b"}, {"defer", "c"}, {"owner", "d"}, {"fault", "e"},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,express) VALUES(?,?, 'in-queue', ?, ?, 0)`, row.id, row.id, int64(i+1), row.rank); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES ('ordinary_lanes','4','operator','','owner'), ('express_lanes','1','operator','','owner')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,seat) VALUES
			('r1','active1','w1','pi','running',?,0,'build'),('r2','active2','w2','pi','running',?,0,'build'),
			('r3','stage','w3','pi','staged',?,0,'build')`, now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES
			('g1','idle','free','',NULL),('g2','idle','free','',NULL),('g3','idle','free','',NULL),('g4','idle','free','',NULL)`); err != nil {
			return err
		}
		seq, err := tx.Reader().EventHeadSeq()
		if err != nil {
			return err
		}
		plan := readiness.QueueDisposition{Complete: true, InputSeq: seq, ReadAtMS: now.Add(-time.Minute).UnixMilli(), Items: map[string]readiness.QueueDispositionItem{}}
		for id, reason := range map[string]string{"ready": "", "wait": "dependency", "defer": "parked", "owner": "question-open", "fault": "node-failed"} {
			action := "hold"
			if reason == "" {
				action = "dispatch"
			}
			plan.Items[id], _ = readiness.PlannerQueueDisposition(action, reason)
		}
		raw, err := json.Marshal(plan)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO queue_disposition(singleton,payload) VALUES(1,?)`, string(raw))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wantBuckets := readiness.QueueBuckets()
	for _, reason := range []string{"", "dependency", "parked", "question-open", "node-failed"} {
		bucket := holdrules.BucketReady
		if reason != "" {
			bucket = holdrules.For(reason).Bucket
		}
		readiness.AddQueueBucket(wantBuckets, bucket, 1)
	}
	var got WhyCachedSummary
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadWhyCachedSummary(r, path, now, now, nil, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantCapacity := WhyCapacity{
		Ordinary: readiness.ProjectCapacity(2, 0, 1, 4),
		Express:  readiness.ProjectCapacity(0, 0, 0, 1),
	}
	if !reflect.DeepEqual(got.Capacity, wantCapacity) {
		t.Fatalf("why capacity=%+v, readiness=%+v", got.Capacity, wantCapacity)
	}
	if !reflect.DeepEqual(got.Buckets, wantBuckets) {
		t.Fatalf("why buckets=%v, readiness=%v", got.Buckets, wantBuckets)
	}
}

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
	if err := s.ReadTx(ctx, func(r *store.Reader) error { return out.readQueue(r, cutoff, plan, time.Now()) }); err != nil {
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

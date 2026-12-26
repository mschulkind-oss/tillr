package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	runddl "github.com/mschulkind-oss/tillr-run/schema/ddl"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStatuslineProjectionShowsDisjointCapacityAndQueueBuckets(t *testing.T) {
	pool := readiness.CapacityPool{Workers: 2, Examining: 4, Reserved: 1, Occupied: 7, Limit: 10}
	seq := int64(1)
	p := statuslinePayload{
		RunningLanes: 2, TargetLanes: 10,
		QueueInputSeq:     &seq,
		OrdinaryCapacity:  pool,
		DispositionStatus: "stale",
		Queued:            8,
		QueueBuckets:      map[string]int{"ready": 2, "waiting": 1, "deferred": 0, "needs-owner": 3, "faulted": 2},
	}
	text := formatStatuslineText(p, true, "", false, testingTime())
	for _, want := range []string{"STALE queue cache", "2/10 lanes", "2 workers", "4 gating", "1 reserved", "2 ready", "1 waiting", "3 needs-owner", "2 faulted"} {
		if !strings.Contains(text, want) {
			t.Errorf("statusline %q does not contain %q", text, want)
		}
	}
	if strings.Contains(text, " held)") || strings.Contains(text, " covered:") {
		t.Fatalf("statusline contains a legacy aggregate: %q", text)
	}
}

func testingTime() time.Time { return time.Unix(0, 0).UTC() }

func TestStatuslineParityWithWhySummarySameStore(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(runddl.RunDDL); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS queue_disposition(singleton INTEGER PRIMARY KEY,payload TEXT NOT NULL)`); err != nil {
			return err
		}
		for i, row := range []struct{ id, state, rank string }{
			{"ready", "in-queue", "a"}, {"wait", "in-queue", "b"}, {"defer", "in-queue", "c"},
			{"owner", "in-queue", "d"}, {"fault", "in-queue", "e"}, {"blocked", "in-queue", "f"},
			{"past", "in-queue", "z"},
		} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at,rank,express) VALUES(?,?,?,?,?,?)`, row.id, row.id, row.state, int64(i+1), row.rank, boolInt(row.id == "ready")); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET state='blocked' WHERE item_id='blocked'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES ('release_cutoff','{"target":"f","kind":"item","rank":"f","item_id":"blocked"}','operator','','owner')`); err != nil {
			return err
		}
		for _, row := range []struct{ id, reason string }{{"wait", "dependency"}, {"defer", "parked"}, {"owner", "question-open"}, {"fault", "node-failed"}} {
			if _, err := tx.Exec(`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES(?,?, 'hold', ?,1)`, "d-"+row.id, row.id, row.reason); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,seat) VALUES
			('r1','active1','w1','pi','running',?,0,'build'),('r2','active2','w2','pi','running',?,0,'build'),
			('r3','stage','w3','pi','staged',?,0,'build')`, now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).UnixMilli(), now.Add(-time.Minute).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES
			('g1','leased','examining','',NULL),('g2','leased','examining','',NULL),('g3','leased','examining','',NULL),('g4','leased','examining','',NULL),
			('expired','leased','examining','',?)`, now.Add(-time.Hour).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES ('ordinary_lanes','4','operator','','owner'), ('express_lanes','1','operator','','owner')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Both observations consume the same persisted plan; only its cache timestamp changes.
	for _, tc := range []struct {
		name  string
		age   time.Duration
		stale bool
	}{{"fresh", time.Minute, false}, {"stale", 6 * time.Minute, true}} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				seq, err := tx.Reader().EventHeadSeq()
				if err != nil {
					return err
				}
				p := readiness.QueueDisposition{Complete: true, InputSeq: seq, ReadAtMS: now.Add(-tc.age).UnixMilli(), Items: map[string]readiness.QueueDispositionItem{}}
				for id, reason := range map[string]string{"ready": "", "wait": "dependency", "defer": "parked", "owner": "question-open", "fault": "node-failed", "past": ""} {
					action := "hold"
					if reason == "" {
						action = "dispatch"
					}
					p.Items[id], _ = readiness.PlannerQueueDisposition(action, reason)
				}
				raw, err := json.Marshal(p)
				if err != nil {
					return err
				}
				_, err = tx.Exec(`INSERT OR REPLACE INTO queue_disposition(singleton,payload) VALUES(1,?)`, string(raw))
				return err
			}); err != nil {
				t.Fatal(err)
			}

			status := statuslineBoth(t, path)
			// Use the shared projection primitives in-process: this package is confined
			// to tools/tillr-view by landlock, so invoking the drain CLI would cross its fence.
			wantOrdinary := readiness.ProjectCapacity(2, 4, 1, 4)
			wantExpress := readiness.ProjectCapacity(0, 0, 0, 1)
			wantBuckets := readiness.QueueBuckets()
			for _, reason := range []string{"", "dependency", "parked", "question-open", "node-failed"} {
				bucket := holdrules.BucketReady
				if reason != "" {
					bucket = holdrules.For(reason).Bucket
				}
				readiness.AddQueueBucket(wantBuckets, bucket, 1)
			}
			readiness.AddQueueBucket(wantBuckets, holdrules.BucketWaiting, 1) // the blocked item
			if status.OrdinaryCapacity != wantOrdinary || status.ExpressCapacity != wantExpress {
				t.Fatalf("capacity differs from shared readiness projection: statusline ordinary/express=%+v/%+v want=%+v/%+v", status.OrdinaryCapacity, status.ExpressCapacity, wantOrdinary, wantExpress)
			}
			if status.PastCutoff != readiness.PastCutoffCount(6, 5) {
				t.Fatalf("past_cutoff=%d, shared projection wants %d", status.PastCutoff, readiness.PastCutoffCount(6, 5))
			}
			for _, key := range []holdrules.Bucket{holdrules.BucketReady, holdrules.BucketWaiting, holdrules.BucketDeferred, holdrules.BucketNeedsOwner, holdrules.BucketFaulted} {
				want := wantBuckets[key]
				if status.QueueBuckets[string(key)] != want {
					t.Errorf("bucket %s differs: statusline=%d readiness=%d all-status=%v text=%q", key, status.QueueBuckets[string(key)], want, status.QueueBuckets, status.Text)
				}
			}
			if status.OrdinaryCapacity.Workers != 2 || status.OrdinaryCapacity.Examining != 4 || status.OrdinaryCapacity.Reserved != 1 || status.OrdinaryCapacity.Occupied != 7 {
				t.Fatalf("ordinary capacity = %+v", status.OrdinaryCapacity)
			}
			if status.PastCutoff != 1 {
				t.Fatalf("past cutoff = %d, want 1", status.PastCutoff)
			}
			if strings.Contains(status.Text, " held") || strings.Contains(status.Text, "covered:") {
				t.Fatalf("legacy statusline aggregate: %q", status.Text)
			}
			if tc.stale {
				var cacheStatus string
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					var err error
					cacheStatus, _, err = readiness.DispositionCacheStatus(r, now)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(status.Text, "STALE") || cacheStatus != "stale" {
					t.Fatalf("stale cache not marked: statusline=%q readiness=%q", status.Text, cacheStatus)
				}
			}
		})
	}
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

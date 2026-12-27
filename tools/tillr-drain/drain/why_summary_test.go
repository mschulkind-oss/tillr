package drain_test

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/procguard"
	"github.com/mschulkind-oss/tillr-drain/internal/whyview"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyCachedSummaryCLI(t *testing.T) {
	path := fixture(t,
		itemRecordRanked("ready", "in-queue", "a"),
		itemRecordRanked("wait-a", "in-queue", "b"),
		itemRecordRanked("wait-b", "in-queue", "c"),
		itemRecordRanked("wait-c", "in-queue", "d"),
		itemRecordRanked("wait-d", "in-queue", "e"),
		itemRecordRanked("needs-owner", "in-queue", "f"),
		itemRecordRanked("deferred", "in-queue", "g"),
		itemRecordRanked("faulted", "in-queue", "h"),
		itemRecordRanked("unknown", "in-queue", "i"),
		itemRecordRanked("past", "in-queue", "z"),
		itemRecordRanked("working", "in-queue", "aa"),
	)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	plan := readiness.QueueDisposition{InputSeq: 7, ReadAtMS: now.Add(-45 * time.Second).UnixMilli(), Complete: false, Items: map[string]readiness.QueueDispositionItem{}}
	for id, reason := range map[string]string{
		"wait-a": "blocked", "wait-b": "blocked", "wait-c": "blocked", "wait-d": "blocked",
		"needs-owner": "question-open", "deferred": "not-due", "faulted": "gate-no-verdict",
		"past": "held behind milestone cutoff i", "landed-or-removed": "words-missing",
	} {
		plan.Items[id], _ = readiness.PlannerQueueDisposition("hold", reason)
	}
	plan.Items["ready"], _ = readiness.PlannerQueueDisposition("hold", drain.ReasonAgentLimit)
	plan.Items["working"] = plan.Items["ready"] // The run started after the cached plan.
	if !plan.Items["ready"].Runnable {
		t.Fatal("fixture must have a capacity wait projected as ready")
	}
	body, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := procguard.CurrentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	ownerBody, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	seedWhyCachedSummary(t, path, func(tx *store.Tx) error {
		for _, q := range []string{
			`INSERT INTO lanes (lane_id, state, run_id) VALUES ('lane-1','leased','active-run'), ('express-1','leased','express-reservation'), ('expired','idle',NULL)`,
			`INSERT INTO drain_runtime_config (key,value_json,source,updated_at,updated_by) VALUES ('release_cutoff','{"kind":"rank","target":"i","rank":"i"}','operator','2026-11-16T12:00:00Z','test'), ('express_lanes','2','operator','2026-11-16T12:00:00Z','test')`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,seat,state,started_at,finished_at)
			VALUES ('active-run','working','lane-1','fixture','build','running',?,0)`, now.Add(-90*time.Second).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,loop_owner,lanes)
			VALUES ('live',1,1,?,?,'["lane-1","lane-2","lane-3"]')`, time.Now().Add(time.Minute).UnixMilli(), string(ownerBody)); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO queue_disposition(singleton,payload) VALUES (1,?)`, string(body))
		return err
	})

	args := []string{"why", "--summary", "--store", path, "--root", t.TempDir(), "--now", now.Format(time.RFC3339)}
	t.Run("text and fast path", func(t *testing.T) {
		drainBin(t) // Don't time the build.
		// A full why would try to load the given index and fail before it could
		// do any planning. The summary also reports a synthetic cached decision
		// that cannot be derived from the live item's state.
		start := time.Now()
		code, out := invoke(t, append(args, "--questions-index", filepath.Join(t.TempDir(), "nonexistent.json"))...)
		elapsed := time.Since(start)
		if code != 0 || elapsed >= time.Second {
			t.Fatalf("summary exit=%d elapsed=%s: %s", code, elapsed, out)
		}
		t.Logf("elapsed %s\n%s", elapsed, out)
		for _, want := range []string{
			"capacity: ordinary 1/3 active (1 workers, 0 gating), 2 free, 0 warm reserved | express 0/2 active (0 workers, 0 gating), 2 free, 1 warm reserved | loop live | active alarms:",
			"queue groups: milestone 11 | maintenance 0",
			"cutoff: i | past-cutoff: 1 | admitted items only",
			"input_seq: 7 | age: 45s | complete: false | coverage: 10/11 in-queue (all)",
			"ready=1 waiting=4 deferred=1 needs-owner=1 faulted=1",
			"4  blocked  [waiting]  wait-a, wait-b, wait-c",
			"working  build  1m30s",
		} {
			if !strings.Contains(string(out), want) {
				t.Errorf("missing %q from summary: %s", want, out)
			}
		}
		if strings.Contains(string(out), "held=") || strings.Contains(string(out), "held behind milestone cutoff") {
			t.Fatalf("unexpected output: %s", out)
		}
		code, above := invoke(t, append(args, "--above-cutoff")...)
		if code != 0 || string(above) != string(out) {
			t.Fatalf("--above-cutoff should match default summary: %d %s", code, above)
		}
	})

	t.Run("JSON with all", func(t *testing.T) {
		code, raw := invoke(t, append(args, "--all", "--json")...)
		var got whyview.WhyCachedSummary
		if err := json.Unmarshal(raw, &got); code != 0 || err != nil {
			t.Fatalf("summary JSON exit=%d err=%v: %s", code, err, raw)
		}
		if got.LoopLive == nil || !*got.LoopLive || got.Alarms == nil || got.Cutoff == nil || got.Cutoff.Name != "i" || got.Cutoff.PastCutoff != 1 || got.Cutoff.AdmittedOnly {
			t.Fatalf("bad live state: %s", raw)
		}
		if got.Disposition == nil || got.Disposition.InputSeq != 7 || got.Disposition.AgeMS == nil || *got.Disposition.AgeMS != 45000 || got.Disposition.Complete || got.Disposition.Covered != 10 || got.Disposition.Total != 11 {
			t.Fatalf("bad disposition: %s", raw)
		}
		wantBuckets := map[holdrules.Bucket]int{holdrules.BucketReady: 1, holdrules.BucketWaiting: 4, holdrules.BucketDeferred: 2, holdrules.BucketNeedsOwner: 1, holdrules.BucketFaulted: 1}
		if !reflect.DeepEqual(got.Buckets, wantBuckets) || len(got.HoldsByReason) != 5 || !reflect.DeepEqual(got.HoldsByReason[0], whyview.WhyHoldReason{
			Reason: "blocked", Bucket: holdrules.BucketWaiting, Count: 4, Examples: []string{"wait-a", "wait-b", "wait-c"},
		}) {
			t.Fatalf("bad buckets or hold reasons: %s", raw)
		}
		if len(got.Running) != 1 || got.Running[0].ItemID != "working" || got.Running[0].Seat != "build" || got.Running[0].ElapsedMS == nil || *got.Running[0].ElapsedMS != 90000 {
			t.Fatalf("bad running list: %s", raw)
		}
	})
}

func TestWhyCachedSummaryWithoutDisposition(t *testing.T) {
	for _, drop := range []bool{false, true} {
		path := fixture(t, itemRecordRanked("queued", "in-queue", "a"))
		if drop {
			seedWhyCachedSummary(t, path, func(tx *store.Tx) error {
				_, err := tx.Exec(`DROP TABLE queue_disposition`)
				return err
			})
		}
		args := []string{"why", "--summary", "--store", path, "--root", t.TempDir()}
		code, raw := invoke(t, args...)
		if code != 0 || !strings.Contains(string(raw), "LOOP STOPPED") || !strings.Contains(string(raw), "disposition: unavailable (no cached plan yet)") {
			t.Fatalf("missing snapshot (dropped=%v) exit=%d: %s", drop, code, raw)
		}
		code, raw = invoke(t, append(args, "--json")...)
		var got whyview.WhyCachedSummary
		if err := json.Unmarshal(raw, &got); code != 0 || err != nil || got.Disposition != nil || got.Buckets != nil || got.LoopLive == nil || *got.LoopLive {
			t.Fatalf("missing snapshot JSON (dropped=%v) exit=%d err=%v: %s", drop, code, err, raw)
		}
	}
}

func seedWhyCachedSummary(t *testing.T, path string, fn func(*store.Tx) error) {
	t.Helper()
	s, err := store.Open(t.Context(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(t.Context(), fn); err != nil {
		t.Fatal(err)
	}
}

func TestWhyCachedJSONFlagRules(t *testing.T) {
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"))
	root := t.TempDir()
	for _, args := range [][]string{
		{"why", "--cached", "--store", path, "--root", root},
		{"why", "--cached", "--summary", "--json", "--store", path, "--root", root},
		{"why", "--cached", "--json", "ready", "--store", path, "--root", root},
		{"why", "--recompute", "--cached", "--json", "--store", path, "--root", root},
	} {
		if code, out := invoke(t, args...); code == 0 {
			t.Fatalf("%v should be refused: %s", args, out)
		}
	}
	if code, out := invoke(t, "why", "--cached", "--json", "--store", path, "--root", root); code != 0 {
		t.Fatalf("--cached --json should succeed: %d %s", code, out)
	}
}

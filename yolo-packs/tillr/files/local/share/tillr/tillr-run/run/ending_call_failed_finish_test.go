package run_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// TestFinishRecordsEndingCallFailure counts the refused ending calls a run recorded before a
// non-paused finish: ending_call_failures holds the count over the run's full history, and
// ending_call_failed is set when that count is at least one. A paused finish carries neither.
func TestFinishRecordsEndingCallFailure(t *testing.T) {
	s, _ := leaseFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	finish := func(id, state string, refusals int) map[string]any {
		t.Helper()
		for i := 0; i < refusals; i++ {
			runID := id
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: run.EndingCallFailedKind, ObjectType: "run", ObjectID: &runID, At: now,
					Payload: []byte(`{"run_id":"` + id + `","tool":"land","error":"schema","count":1}`)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		payload := map[string]any{
			"run_id": id, "lane_id": "lane-ecf", "backend": "fixture", "state": state,
			"started_at": now.Format(time.RFC3339), "finished_at": now.Add(time.Second).Format(time.RFC3339),
			"artifact_refs": []any{}, "spend_status": "unknown",
		}
		if state == run.StateExited {
			payload["exit_code"] = 0
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: run.RecordKind, ID: "run-record-" + id,
			Producer:  record.Producer{System: record.System, Utility: run.Utility, Version: run.Version},
			CreatedAt: now, Subject: &record.Subject{Kind: "run", ID: id}, Payload: raw}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := run.Apply(ctx, tx, env); return err }); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		var got map[string]any
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var raw []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`, run.FinishKind, id).Scan(&raw); err != nil {
				return err
			}
			return json.Unmarshal(raw, &got)
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	cases := []struct {
		name      string
		state     string
		refusals  int
		wantCount int
		wantFlag  bool
	}{
		// One refused call that the worker never repeated: counted once, flag set, below the
		// watch's two-refusal minimum.
		{"one-refusal", run.StateExited, 1, 1, true},
		// Two refused calls: the watch's two-refusal minimum is met.
		{"two-refusals", run.StateExited, 2, 2, true},
		// A refused call that the worker corrected before the finish still counts; the watch
		// reads the stated ending to tell a valid retry from an unanswered refusal.
		{"refused-then-corrected", run.StateExited, 2, 2, true},
		{"no-refusal", run.StateExited, 0, 0, false},
		{"paused-after-refusal", run.StatePaused, 2, 0, false},
	}
	for _, c := range cases {
		got := finish("run-ecf-"+c.name, c.state, c.refusals)
		flag, _ := got["ending_call_failed"].(bool)
		count, _ := got["ending_call_failures"].(float64)
		if flag != c.wantFlag || int(count) != c.wantCount {
			t.Errorf("%s: ending_call_failed = %v, ending_call_failures = %v (payload %v), want %v and %d",
				c.name, flag, count, got, c.wantFlag, c.wantCount)
		}
	}
}

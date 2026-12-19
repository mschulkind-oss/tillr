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

// TestFinishRecordsEndingCallFailureWindow sets real event timestamps on the refused ending
// calls and checks that Apply records the largest number of refusals within one 24-hour span
// (ending_call_failures_24h) beside the run's total (ending_call_failures).
func TestFinishRecordsEndingCallFailureWindow(t *testing.T) {
	s, _ := leaseFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	finish := func(id string, refusalsAt []time.Time, extra map[string]any) map[string]any {
		t.Helper()
		for _, at := range refusalsAt {
			runID := id
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: run.EndingCallFailedKind, ObjectType: "run", ObjectID: &runID, At: at,
					Payload: []byte(`{"run_id":"` + id + `","tool":"land","error":"schema","count":1}`)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		payload := map[string]any{
			"run_id": id, "lane_id": "lane-ecw", "backend": "fixture", "state": run.StateExited,
			"started_at": now.Format(time.RFC3339), "finished_at": now.Add(time.Second).Format(time.RFC3339),
			"artifact_refs": []any{}, "spend_status": "unknown", "exit_code": 0,
		}
		for k, v := range extra {
			payload[k] = v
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

	submitted := map[string]any{"cause": "submitted", "source": "tool:land"}
	cases := []struct {
		name       string
		refusalsAt []time.Time
		extra      map[string]any
		wantTotal  float64
		want24h    float64
	}{
		// Two refusals ten minutes apart, three days before the run ended: within 24 hours.
		{"two-within-24h", []time.Time{now.Add(-72 * time.Hour), now.Add(-72*time.Hour + 10*time.Minute)}, nil, 2, 2},
		// Two refusals 47 hours apart with no other refusal between them: not within 24 hours.
		{"two-24h-apart", []time.Time{now.Add(-48 * time.Hour), now.Add(-time.Hour)}, nil, 2, 1},
		// One refusal: one in total and one in any window.
		{"one-refusal", []time.Time{now.Add(-time.Minute)}, nil, 1, 1},
		// Two refusals within 24 hours, then the land call succeeded before the finish.
		{"corrected-retry", []time.Time{now.Add(-2 * time.Hour), now.Add(-time.Hour)}, map[string]any{"stated_ending": submitted}, 2, 2},
	}
	for _, c := range cases {
		got := finish("run-ecw-"+c.name, c.refusalsAt, c.extra)
		total, _ := got["ending_call_failures"].(float64)
		within, _ := got["ending_call_failures_24h"].(float64)
		if total != c.wantTotal || within != c.want24h {
			t.Errorf("%s: ending_call_failures = %v, ending_call_failures_24h = %v (payload %v), want %v and %v",
				c.name, total, within, got, c.wantTotal, c.want24h)
		}
	}
}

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

// TestFinishRecordsEndingCallFailure sets ending_call_failed on a non-paused finish when the
// run recorded a refused ending call at any point before it, and leaves it off otherwise.
func TestFinishRecordsEndingCallFailure(t *testing.T) {
	s, _ := leaseFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	finish := func(id, state string, refused bool) map[string]any {
		t.Helper()
		if refused {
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
		name    string
		state   string
		refused bool
		want    bool
	}{
		// A refused land that the worker corrected before the finish still sets the flag; the
		// watch reads the stated ending to tell a valid retry from an unanswered refusal.
		{"refused-then-finished", run.StateExited, true, true},
		{"no-refusal", run.StateExited, false, false},
		{"paused-after-refusal", run.StatePaused, true, false},
	}
	for _, c := range cases {
		got := finish("run-ecf-"+c.name, c.state, c.refused)
		flag, _ := got["ending_call_failed"].(bool)
		if flag != c.want {
			t.Errorf("%s: ending_call_failed = %v (payload %v), want %v", c.name, flag, got, c.want)
		}
	}
}

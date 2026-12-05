package run_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordStoresScoutFallbackColumnAndReadsBack(t *testing.T) {
	s, _ := leaseFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	apply := func(id string, scoutFallback bool) {
		t.Helper()
		payload := map[string]any{
			"run_id": id, "lane_id": "lane-sf", "backend": "fixture", "state": run.StateExited, "exit_code": 0,
			"started_at": now.Format(time.RFC3339), "finished_at": now.Add(time.Second).Format(time.RFC3339),
			"artifact_refs": []any{}, "spend_status": "unknown",
		}
		if scoutFallback {
			payload["scout_fallback"] = true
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
	}

	apply("run-sf-true", true)
	apply("run-sf-false", false)

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var sf *int64
		if err := r.QueryRow(`SELECT scout_fallback FROM runs WHERE run_id=?`, "run-sf-true").Scan(&sf); err != nil {
			return err
		}
		if sf == nil || *sf != 1 {
			t.Fatalf("run-sf-true scout_fallback column = %v, want 1", sf)
		}
		if err := r.QueryRow(`SELECT scout_fallback FROM runs WHERE run_id=?`, "run-sf-false").Scan(&sf); err != nil {
			return err
		}
		if sf != nil {
			t.Fatalf("run-sf-false scout_fallback column = %v, want NULL", *sf)
		}

		env, ok, err := run.StatusRecord(r, "run-sf-true")
		if err != nil || !ok {
			t.Fatalf("StatusRecord(run-sf-true): ok=%v err=%v", ok, err)
		}
		var status struct {
			Run run.Record `json:"run"`
		}
		if err := json.Unmarshal(env.Payload, &status); err != nil {
			return err
		}
		if !status.Run.ScoutFallback {
			t.Fatal("StatusRecord(run-sf-true) ScoutFallback = false, want true")
		}

		env2, ok, err := run.StatusRecord(r, "run-sf-false")
		if err != nil || !ok {
			t.Fatalf("StatusRecord(run-sf-false): ok=%v err=%v", ok, err)
		}
		var status2 struct {
			Run run.Record `json:"run"`
		}
		if err := json.Unmarshal(env2.Payload, &status2); err != nil {
			return err
		}
		if status2.Run.ScoutFallback {
			t.Fatal("StatusRecord(run-sf-false) ScoutFallback = true, want false")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

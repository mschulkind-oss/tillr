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

// A run.record carrying the parent/child breakdown writes the rollup columns, keeps usage_tokens
// and usage_cost_usd as the totals, and reads back with both shares; a legacy record with no
// breakdown leaves every rollup column NULL.
func TestRecordStoresChildRollupColumnsAndReadsBreakdown(t *testing.T) {
	s, _ := leaseFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	apply := func(id string, usage map[string]any) {
		t.Helper()
		payload := map[string]any{
			"run_id": id, "lane_id": "lane-rollup", "backend": "fixture", "state": run.StateExited, "exit_code": 0,
			"started_at": now.Format(time.RFC3339), "finished_at": now.Add(time.Second).Format(time.RFC3339),
			"artifact_refs": []any{}, "spend_status": "unknown",
		}
		if usage != nil {
			payload["usage"] = usage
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
	apply("run-split", map[string]any{
		"tokens": 1000, "cost_usd": 2.0, "parent_tokens": 700, "parent_cost_usd": 1.5,
		"child_runs": 2, "child_tokens": 300, "child_cost_usd": 0.5, "parent_read_calls": 4, "parent_search_bash_calls": 7,
	})
	apply("run-calls-only", map[string]any{"parent_read_calls": 0, "parent_search_bash_calls": 0})
	apply("run-legacy", nil)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var tokens, childRuns, childTokens, reads, search *int64
		var cost, childCost *float64
		q := `SELECT usage_tokens, usage_cost_usd, child_runs, child_tokens, child_cost_usd, parent_read_calls, parent_search_bash_calls FROM runs WHERE run_id=?`
		if err := r.QueryRow(q, "run-split").Scan(&tokens, &cost, &childRuns, &childTokens, &childCost, &reads, &search); err != nil {
			return err
		}
		if *tokens != 1000 || *cost != 2.0 || *childRuns != 2 || *childTokens != 300 || *childCost != 0.5 || *reads != 4 || *search != 7 {
			t.Fatalf("split columns: %v %v %v %v %v %v %v", *tokens, *cost, *childRuns, *childTokens, *childCost, *reads, *search)
		}
		if err := r.QueryRow(q, "run-calls-only").Scan(&tokens, &cost, &childRuns, &childTokens, &childCost, &reads, &search); err != nil {
			return err
		}
		if tokens != nil || cost != nil || childRuns != nil || reads == nil || *reads != 0 || search == nil || *search != 0 {
			t.Fatal("a calls-only usage keeps spend NULL and records the zero counts as measurements")
		}
		if err := r.QueryRow(q, "run-legacy").Scan(&tokens, &cost, &childRuns, &childTokens, &childCost, &reads, &search); err != nil {
			return err
		}
		if childRuns != nil || childTokens != nil || childCost != nil || reads != nil || search != nil {
			t.Fatal("a legacy record leaves the rollup NULL")
		}
		status, found, err := run.StatusRecord(r, "run-split")
		if err != nil || !found {
			t.Fatalf("status: %v %v", found, err)
		}
		var got struct {
			Run run.Record `json:"run"`
		}
		if err := json.Unmarshal(status.Payload, &got); err != nil {
			return err
		}
		u := got.Run.Usage
		if u == nil || *u.Tokens != 1000 || *u.ParentTokens != 700 || *u.ChildTokens != 300 || *u.ChildRuns != 2 || *u.ParentReadCalls != 4 || *u.ParentSearchBashCalls != 7 {
			t.Fatalf("breakdown on the record: %+v", u)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

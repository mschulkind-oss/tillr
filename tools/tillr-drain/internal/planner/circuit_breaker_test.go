package planner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlannerCircuitBreakerEscalatesToWhaleAndResets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	dir := t.TempDir()
	adapterPath := filepath.Join(dir, "bin", "agy")
	if err := os.MkdirAll(filepath.Dir(adapterPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adapterPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	baseAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-4fail", "item-15mtok"} {
			if _, err := tx.Exec(
				`INSERT INTO items (item_id, title, state, seat, rank, intake_source, updated_at) VALUES (?, ?, 'in-queue', 'build', 'a-00010', 'request', 1)`,
				id, id,
			); err != nil {
				return err
			}
		}
		// Seed 4 refused attempts on item-4fail.
		for i := 1; i <= 4; i++ {
			rid := "run-item-4fail-a" + string(rune('0'+i))
			ts := baseAt.Add(time.Duration(i) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-4fail', 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
				rid, run.StateExited, ts, ts+1000, i,
			); err != nil {
				return err
			}
			objID := rid
			if _, err := tx.Append(event.Event{
				Kind:       storelog.RefusalKind,
				ObjectType: "run",
				ObjectID:   &objID,
				Payload:    []byte(`{"item_id":"item-4fail","step":"no-op","detail":"different error"}`),
				At:         baseAt.Add(time.Duration(i) * time.Minute),
			}); err != nil {
				return err
			}
		}
		// Seed 2 failed attempts totaling 15.5M tokens on item-15mtok.
		for i, tok := range []int64{8_000_000, 7_500_000} {
			rid := "run-item-15mtok-a" + string(rune('1'+i))
			ts := baseAt.Add(time.Duration(i+1) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-15mtok', 'lane-2', 'agy', ?, 0, ?, ?, '[]', ?, ?)`,
				rid, run.StateExited, ts, ts+1000, i+10, tok,
			); err != nil {
				return err
			}
			objID := rid
			if _, err := tx.Append(event.Event{
				Kind:       storelog.RefusalKind,
				ObjectType: "run",
				ObjectID:   &objID,
				Payload:    []byte(`{"item_id":"item-15mtok","step":"gate","detail":"check failed"}`),
				At:         baseAt.Add(time.Duration(i+1) * time.Minute),
			}); err != nil {
				return err
			}
		}
		for _, lane := range []string{"lane-1", "lane-2"} {
			if _, err := tx.Exec(`INSERT INTO lanes (lane_id, state) VALUES (?, 'free')`, lane); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	pol := &policyPkg.Policy{
		Root:     dir,
		Seats:    map[string]string{"build": "agy"},
		Backends: map[string]policyPkg.Backend{"agy": {Adapter: "bin/agy"}},
	}
	planDecisions := func(at time.Time) map[string]Decision {
		var envs []Decision
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			rawEnvs, err := Plan(r, Pass{Now: at.Format(time.RFC3339)}, pol, nil)
			if err != nil {
				return err
			}
			for _, env := range rawEnvs {
				var d Decision
				if err := json.Unmarshal(env.Payload, &d); err != nil {
					return err
				}
				envs = append(envs, d)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		out := map[string]Decision{}
		for _, d := range envs {
			out[d.ItemID] = d
		}
		return out
	}

	got := planDecisions(baseAt.Add(5 * time.Minute))
	for _, id := range []string{"item-4fail", "item-15mtok"} {
		d := got[id]
		if d.Action != drainmodel.ActionHold || !strings.HasPrefix(d.Reason, drainmodel.ReasonRetryCircuitBreaker+":") {
			t.Fatalf("%s decision = %+v, want hold with reason prefix %q", id, d, drainmodel.ReasonRetryCircuitBreaker+":")
		}
		rule := holdrules.For(d.Reason)
		if rule.HandlerKind != holdrules.HandlerWhale || rule.HandlerID != "rung:whale" {
			t.Fatalf("holdrules.For(%q) = %+v, want HandlerWhale / rung:whale", d.Reason, rule)
		}
	}

	// Explicit amendment resets item-4fail's generation so it dispatches again.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		id := "item-4fail"
		_, err := tx.Append(event.Event{
			Kind:       item.AmendedKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    []byte(`{"item_id":"item-4fail"}`),
			At:         baseAt.Add(10 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gotAfter := planDecisions(baseAt.Add(11 * time.Minute))
	if d := gotAfter["item-4fail"]; d.Action != drainmodel.ActionDispatch {
		t.Fatalf("item-4fail after amendment = %+v, want dispatch", d)
	}
	if d := gotAfter["item-15mtok"]; d.Action != drainmodel.ActionHold || !strings.HasPrefix(d.Reason, drainmodel.ReasonRetryCircuitBreaker+":") {
		t.Fatalf("item-15mtok still tripped = %+v, want hold", d)
	}
}

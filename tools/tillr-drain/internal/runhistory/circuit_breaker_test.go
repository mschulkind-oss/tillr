package runhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCircuitBreakerAttemptAndTokenCeilings(t *testing.T) {
	t.Parallel()

	// 3 failed attempts stays below ceiling.
	attempts := []CircuitBreakerAttempt{
		{RunID: "r1", StartedAt: 100, Tokens: 1_000_000, Failed: true},
		{RunID: "r2", StartedAt: 200, Tokens: 1_000_000, Failed: true},
		{RunID: "r3", StartedAt: 300, Tokens: 1_000_000, Failed: true},
	}
	st := EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.FailedAttempts != 3 || st.CumulativeTokens != 3_000_000 {
		t.Fatalf("3 attempts: got %+v, want not tripped", st)
	}

	// 4th failed attempt trips by attempts.
	attempts = append(attempts, CircuitBreakerAttempt{RunID: "r4", StartedAt: 400, Tokens: 1_000_000, Failed: true})
	st = EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.TrippedBy != "attempts" || st.FailedAttempts != 4 {
		t.Fatalf("4 attempts: got %+v, want tripped by attempts", st)
	}
	if !strings.HasPrefix(st.Reason(), drainmodel.ReasonRetryCircuitBreaker+":") {
		t.Fatalf("Reason() = %q, want prefix %q", st.Reason(), drainmodel.ReasonRetryCircuitBreaker+":")
	}

	// 2 failed attempts totaling 15M tokens trips by tokens.
	tokAttempts := []CircuitBreakerAttempt{
		{RunID: "t1", StartedAt: 100, Tokens: 8_000_000, Failed: true},
		{RunID: "t2", StartedAt: 200, Tokens: 7_000_000, Failed: true},
	}
	st = EvaluateCircuitBreaker("item-b", tokAttempts, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.TrippedBy != "tokens" || st.CumulativeTokens != 15_000_000 {
		t.Fatalf("15M tokens: got %+v, want tripped by tokens", st)
	}

	// Explicit retry superseding r4 resets the generation.
	st = EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{AtMS: 400, SupersededRunID: "r4"}, 0, 0)
	if st.Tripped || st.FailedAttempts != 0 || st.CumulativeTokens != 0 {
		t.Fatalf("after explicit retry reset: got %+v, want reset to 0", st)
	}

	// Amendment after r4 resets the generation.
	st = EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{AtMS: 450}, 0, 0)
	if st.Tripped || st.FailedAttempts != 0 || st.CumulativeTokens != 0 {
		t.Fatalf("after amendment reset: got %+v, want reset to 0", st)
	}
}

func TestCircuitBreakerDoesNotChargeMechanicRunsAsWorkerAttempts(t *testing.T) {
	t.Parallel()

	attempts := []CircuitBreakerAttempt{
		{RunID: "r1", Attempt: 1, Seat: item.SeatDesign, StartedAt: 100, Tokens: 1_000_000, Failed: true, Refusals: []BreakerRefusal{{Seq: 1, RunID: "r1", Step: "eval-failed"}}},
		{RunID: "r2", Attempt: 2, Seat: item.SeatDesign, StartedAt: 200, Tokens: 1_000_000, Failed: true, Refusals: []BreakerRefusal{{Seq: 2, RunID: "r2", Step: "eval-failed"}}},
		{RunID: "r3", Attempt: 3, Seat: item.SeatDesign, StartedAt: 300, Tokens: 1_000_000, Failed: true, Refusals: []BreakerRefusal{{Seq: 3, RunID: "r3", Step: "eval-failed"}}},
		// Infra-invalid mechanic run fails and consumes tokens, but must not count as a failed
		// worker attempt, total worker attempt, or refusal source.
		{RunID: "m1", Attempt: 4, Seat: item.SeatMechanic, StartedAt: 400, Tokens: 250_000, Failed: true, Refusals: []BreakerRefusal{{Seq: 4, RunID: "m1", Step: "no-op"}}},
		// Successful mechanic run must not occupy a worker attempt slot either.
		{RunID: "m2", Attempt: 5, Seat: item.SeatMechanic, StartedAt: 500, Tokens: 150_000, Failed: false},
	}
	st := EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{}, 0, 0)
	if st.Tripped {
		t.Fatalf("mechanic runs tripped worker attempt breaker: %+v", st)
	}
	if st.FailedAttempts != 3 {
		t.Fatalf("FailedAttempts = %d, want 3", st.FailedAttempts)
	}
	if st.TotalAttempts != 3 {
		t.Fatalf("TotalAttempts = %d, want 3", st.TotalAttempts)
	}
	if st.CumulativeTokens != 3_400_000 {
		t.Fatalf("CumulativeTokens = %d, want 3400000", st.CumulativeTokens)
	}
	if len(st.Refusals) != 3 {
		t.Fatalf("len(Refusals) = %d, want 3", len(st.Refusals))
	}
}

func TestReadCircuitBreakerStatesForItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		// item-attempts: 4 refused runs + 1 trunk-already-red acquittal.
		for i := 1; i <= 4; i++ {
			rid := "run-att-" + string(rune('0'+i))
			ts := baseAt.Add(time.Duration(i) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-attempts', 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 500000)`,
				rid, run.StateExited, ts, ts+1000, i,
			); err != nil {
				return err
			}
			id := rid
			if _, err := tx.Append(event.Event{
				Kind:       storelog.RefusalKind,
				ObjectType: "run",
				ObjectID:   &id,
				Payload:    []byte(`{"item_id":"item-attempts","step":"no-op"}`),
				At:         baseAt.Add(time.Duration(i) * time.Minute),
			}); err != nil {
				return err
			}
		}
		// item-tokens: 2 runs totaling 15M tokens.
		for i, tok := range []int64{9_000_000, 6_500_000} {
			rid := "run-tok-" + string(rune('1'+i))
			ts := baseAt.Add(time.Duration(i+1) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens, end_cause)
				 VALUES (?, 'item-tokens', 'lane-1', 'agy', ?, NULL, ?, ?, '[]', ?, ?, ?)`,
				rid, run.StateTimedOut, ts, ts+1000, i+10, tok, run.EndBudgetExhausted,
			); err != nil {
				return err
			}
		}
		// item-protocol: invalid obstacle schemas and ending-call corrections are protocol
		// refusals, not failed candidate verdicts, and must not burn the item ceiling.
		for _, spec := range []struct {
			itemID  string
			prefix  string
			cause   string
			callErr bool
		}{
			{itemID: "item-schema", prefix: "run-schema-", cause: `"refusal_causes":[{"cause":"obstacle-schema"}]`},
			{itemID: "item-ending-call", prefix: "run-ending-", callErr: true},
		} {
			for i := 1; i <= 4; i++ {
				rid := fmt.Sprintf("%s%d", spec.prefix, i)
				ts := baseAt.Add(time.Duration(i) * time.Minute).UnixMilli()
				if _, err := tx.Exec(
					`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
					 VALUES (?, ?, 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
					rid, spec.itemID, run.StateExited, ts, ts+1000, 100+i,
				); err != nil {
					return err
				}
				id := rid
				payload := fmt.Sprintf(`{"item_id":%q,"step":"no-op"}`, spec.itemID)
				if spec.cause != "" {
					payload = fmt.Sprintf(`{"item_id":%q,"step":"no-op",%s}`, spec.itemID, spec.cause)
				}
				if _, err := tx.Append(event.Event{Kind: storelog.RefusalKind, ObjectType: "run", ObjectID: &id, Payload: []byte(payload), At: baseAt.Add(time.Duration(i) * time.Minute)}); err != nil {
					return err
				}
				if spec.callErr {
					if _, err := tx.Append(event.Event{Kind: run.EndingCallFailedKind, ObjectType: "run", ObjectID: &id, Payload: []byte(`{"tool":"obstacle","error":"missing checks"}`), At: baseAt.Add(time.Duration(i)*time.Minute + time.Second)}); err != nil {
						return err
					}
				}
			}
		}
		// item-acquitted: 4 trunk-already-red refusals must NOT trip attempts ceiling.
		for i := 1; i <= 4; i++ {
			rid := "run-acq-" + string(rune('0'+i))
			ts := baseAt.Add(time.Duration(i) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-acquitted', 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
				rid, run.StateExited, ts, ts+1000, i+20,
			); err != nil {
				return err
			}
			id := rid
			if _, err := tx.Append(event.Event{
				Kind:       storelog.RefusalKind,
				ObjectType: "run",
				ObjectID:   &id,
				Payload:    []byte(`{"item_id":"item-acquitted","step":"trunk-already-red"}`),
				At:         baseAt.Add(time.Duration(i) * time.Minute),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-attempts", "item-tokens", "item-schema", "item-ending-call", "item-acquitted"})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if !got["item-attempts"].Tripped || got["item-attempts"].TrippedBy != "attempts" {
		t.Fatalf("item-attempts = %+v, want tripped by attempts", got["item-attempts"])
	}
	if !got["item-tokens"].Tripped || got["item-tokens"].TrippedBy != "tokens" {
		t.Fatalf("item-tokens = %+v, want tripped by tokens", got["item-tokens"])
	}
	for _, itemID := range []string{"item-schema", "item-ending-call", "item-acquitted"} {
		if got[itemID].Tripped || got[itemID].FailedAttempts != 0 {
			t.Fatalf("%s = %+v, want 0 failed attempts and not tripped", itemID, got[itemID])
		}
	}

	// A persisted explicit raise supersedes the default token ceiling.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		id := "item-tokens"
		_, err := tx.Append(event.Event{
			Kind:       CircuitBreakerCeilingKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    []byte(`{"item_id":"item-tokens","max_tokens":20000000}`),
			At:         baseAt.Add(8 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-tokens"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got["item-tokens"].Tripped || got["item-tokens"].MaxTokens != 20_000_000 {
		t.Fatalf("raised item-tokens = %+v, want 20M ceiling and no trip", got["item-tokens"])
	}

	// Recording an explicit amendment on item-attempts resets its generation.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		id := "item-attempts"
		_, err := tx.Append(event.Event{
			Kind:       item.AmendedKind,
			ObjectType: "item",
			ObjectID:   &id,
			Payload:    []byte(`{"item_id":"item-attempts"}`),
			At:         baseAt.Add(10 * time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Recording an explicit retry on item-tokens resets its generation.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at)
			 VALUES ('retry-item-tokens-run-tok-2', 'item-tokens', 'run-tok-2', 'whale', 'revised approach', ?)`,
			baseAt.Add(10*time.Minute).UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-attempts", "item-tokens"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got["item-attempts"].Tripped || got["item-attempts"].FailedAttempts != 0 {
		t.Fatalf("item-attempts after amendment = %+v, want reset", got["item-attempts"])
	}
	if got["item-tokens"].Tripped || got["item-tokens"].CumulativeTokens != 0 {
		t.Fatalf("item-tokens after explicit retry = %+v, want reset", got["item-tokens"])
	}
}

func TestReadCircuitBreakerStatesResetsOnSyncDefinitionChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	appendItemEvent := func(tx *store.Tx, kind, itemID string, at time.Time, criterionText, rank string) error {
		body, err := json.Marshal(map[string]any{
			"item_id":  itemID,
			"title":    "Sync item",
			"body_ref": "docs/roadmap.md#sync-item",
			"state":    "in-queue",
			"rank":     rank,
			"criteria": []map[string]string{{
				"criterion_id": "c1",
				"text":         criterionText,
				"claim_class":  "general",
			}},
			"blocked_by": []string{},
			"workflow":   "single-worker@v1",
		})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at})
		return err
	}
	appendRun := func(tx *store.Tx, itemID, runID string, attempt int, at time.Time) error {
		start := at.UnixMilli()
		eventSeq := attempt
		if attempt == 5 {
			eventSeq = 100
		}
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
			 VALUES (?, ?, 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
			runID, itemID, run.StateExited, start, start+1000, eventSeq,
		); err != nil {
			return err
		}
		payload := []byte(fmt.Sprintf(`{"item_id":%q,"step":"no-op"}`, itemID))
		_, err := tx.Append(event.Event{Kind: storelog.RefusalKind, ObjectType: "run", ObjectID: &runID, Payload: payload, At: at})
		return err
	}

	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, itemID := range []string{"item-sync-narrowed", "item-sync-reranked"} {
			if err := appendItemEvent(tx, item.AddKind, itemID, baseAt, "Cover the broad original scope", "a"); err != nil {
				return err
			}
			for attempt := 1; attempt <= 4; attempt++ {
				if err := appendRun(tx, itemID, fmt.Sprintf("%s-before-%d", itemID, attempt), attempt, baseAt.Add(time.Duration(attempt)*time.Minute)); err != nil {
					return err
				}
			}
		}
		if err := appendItemEvent(tx, item.UpdateKind, "item-sync-narrowed", baseAt.Add(5*time.Minute), "Cover only the narrowed part", "a"); err != nil {
			return err
		}
		if err := appendItemEvent(tx, item.UpdateKind, "item-sync-reranked", baseAt.Add(5*time.Minute), "Cover the broad original scope", "b"); err != nil {
			return err
		}
		return appendRun(tx, "item-sync-narrowed", "item-sync-narrowed-after", 5, baseAt.Add(6*time.Minute))
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		states, err := ReadCircuitBreakerStatesForItems(r, []string{"item-sync-narrowed", "item-sync-reranked"})
		if err != nil {
			return err
		}
		narrowed := states["item-sync-narrowed"]
		if narrowed.Tripped || narrowed.FailedAttempts != 1 || narrowed.TotalAttempts != 1 || narrowed.CumulativeTokens != 100_000 {
			t.Fatalf("narrowed sync definition = %+v, want one post-change attempt in a fresh generation", narrowed)
		}
		reranked := states["item-sync-reranked"]
		if !reranked.Tripped || reranked.TrippedBy != "attempts" || reranked.FailedAttempts != 4 {
			t.Fatalf("rank-only sync update = %+v, want the pre-update breaker generation preserved", reranked)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadCircuitBreakerStatesAcquitsPreJudgeLeftUndoneRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
	cases := []struct {
		itemID string
		step   string
	}{
		{"item-left-undone-quote", RefusalLeftUndoneInvalid},
		{"item-left-undone-context", RefusalLeftUndoneNotRequest},
	}
	var itemIDs []string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for _, tc := range cases {
			itemIDs = append(itemIDs, tc.itemID)
			for i := 1; i <= 4; i++ {
				runID := fmt.Sprintf("run-%s-%d", tc.itemID, i)
				at := baseAt.Add(time.Duration(i) * time.Minute)
				if _, err := tx.Exec(
					`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
					 VALUES (?, ?, 'lane-1', 'pi', ?, 1, ?, ?, '[]', ?, 100000)`,
					runID, tc.itemID, run.StateExited, at.UnixMilli(), at.Add(time.Second).UnixMilli(), i,
				); err != nil {
					return err
				}
				if _, err := tx.Append(event.Event{
					Kind: storelog.RefusalKind, ObjectType: "run", ObjectID: &runID,
					Payload: fmt.Appendf(nil, `{"item_id":%q,"step":%q,"detail":"land LEFT-UNDONE quote syntax"}`, tc.itemID, tc.step),
					At:      at,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		got, err := ReadCircuitBreakerStatesForItems(r, itemIDs)
		if err != nil {
			return err
		}
		for _, tc := range cases {
			state := got[tc.itemID]
			if state.Tripped || state.FailedAttempts != 0 || state.TotalAttempts != 0 || state.CumulativeTokens != 0 {
				t.Fatalf("%s = %+v, want pre-judge %s refusals acquitted", tc.itemID, state, tc.step)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadCircuitBreakerStatesAcquitsStaleBaseGateNoVerdict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	// Only the conjunction of stale base, no-verdict refusal, and passing
	// gate verdict acquits the run and its spend. Check each prefix, not just
	// the final hold, so a missed charge cannot cancel a duplicate charge.
	cases := []struct {
		id, verdict      string
		stale, noVerdict bool
	}{
		{"item-stale-pass", "pass", true, true},
		{"item-stale-fail", "fail", true, true},
		{"item-no-stale", "", false, true},
		{"item-fresh-pass", "pass", false, true},
		{"item-stale-candidate-refusal", "pass", true, false},
	}
	var itemIDs []string
	for _, tc := range cases {
		itemIDs = append(itemIDs, tc.id)
	}
	for i := 1; i <= 4; i++ {
		ts := baseAt.Add(time.Duration(i) * time.Minute)
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			for _, tc := range cases {
				rid := fmt.Sprintf("run-%s-a%d", tc.id, i)
				if _, err := tx.Exec(
					`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
					 VALUES (?, ?, 'lane-1', 'agy', ?, 1, ?, ?, '[]', ?, 100)`,
					rid, tc.id, run.StateExited, ts.UnixMilli(), ts.Add(time.Second).UnixMilli(), i,
				); err != nil {
					return err
				}
				causes := "[]"
				if tc.noVerdict {
					causes = `[{"cause":"gate:no-verdict"}]`
				}
				if _, err := tx.Append(event.Event{
					Kind: storelog.RefusalKind, ObjectType: "run", ObjectID: &rid,
					Payload: fmt.Appendf(nil, `{"item_id":%q,"step":"gate","refusal_causes":%s}`, tc.id, causes),
					At:      ts,
				}); err != nil {
					return err
				}
				if tc.verdict != "" {
					if _, err := tx.Append(event.Event{
						Kind: storelog.GateVerdictKind, ObjectType: "run", ObjectID: &rid,
						Payload: fmt.Appendf(nil, `{"result":%q}`, tc.verdict), At: ts,
					}); err != nil {
						return err
					}
				}
				if tc.stale {
					if _, err := tx.Append(event.Event{
						Kind: staleBaseRecordedKind, ObjectType: "run", ObjectID: &rid,
						Payload: fmt.Appendf(nil, `{"run_id":%q,"item_id":%q}`, rid, tc.id), At: ts,
					}); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var got map[string]CircuitBreakerState
		if err := st.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			got, err = ReadCircuitBreakerStatesForItems(r, itemIDs)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			want, trip := i, ""
			if tc.id == "item-stale-pass" {
				want = 0
			} else if i == 4 {
				trip = "attempts"
			}
			cb := got[tc.id]
			if cb.ItemID != tc.id || cb.TotalAttempts != want || cb.FailedAttempts != want || cb.CumulativeTokens != int64(100*want) || cb.Tripped != (trip != "") || cb.TrippedBy != trip || cb.Reset != (CircuitBreakerReset{}) {
				t.Fatalf("%s after run %d = %+v, want %d charged attempts, %d tokens, trip %q and no reset", tc.id, i, cb, want, 100*want, trip)
			}
		}
	}
}

func TestReadCircuitBreakerStatesAcquitsPostGateQuotaRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	// Four exited-1 runs would trip the 4-attempt ceiling. The last one is acquitted by
	// its immutable refusal event even after another refusal overwrites backend_windows.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 1; i <= 4; i++ {
			ts := baseAt.Add(time.Duration(i) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq)
				 VALUES (?, 'item-quota', 'lane-1', 'claude-build', ?, 1, ?, ?, '[]', ?)`,
				"run-quota-"+string(rune('0'+i)), run.StateExited, ts, ts+1000, i,
			); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'run', 'run-quota-4', ?)`,
			baseAt.Add(5*time.Minute).UnixMilli(), backendQuotaRefusedKind,
			[]byte(`{"backend":"claude-build","finish_seq":4}`),
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO backend_windows (backend, kind, fraction, status, reset_at, run_id, closure_state, window_gen)
			 VALUES ('claude-build', 'seven_day', 1, 'rejected', ?, 'run-quota-other', 'closed', 1)`,
			baseAt.Add(time.Hour).UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-quota"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got["item-quota"].Tripped || got["item-quota"].FailedAttempts != 3 {
		t.Fatalf("item-quota = %+v, want the quota-refused run acquitted: 3 failed attempts, not tripped", got["item-quota"])
	}
}

func TestReadCircuitBreakerStatesDoesNotAcquitQuotaResumedRunAfterLaterFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	const runID = "run-quota-resumed"
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'run', ?, ?)`,
			baseAt.UnixMilli(), backendQuotaRefusedKind, runID,
			[]byte(`{"backend":"claude-build","finish_seq":1}`),
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'run', ?, ?)`,
			baseAt.Add(time.Minute).UnixMilli(), run.FinishKind, runID,
			[]byte(`{"state":"failed","exit_code":1}`),
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq)
			 VALUES (?, 'item-quota-resumed', 'lane-1', 'claude-build', ?, 1, ?, ?, '[]', 2)`,
			runID, run.StateExited, baseAt.UnixMilli(), baseAt.Add(time.Minute).UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-quota-resumed"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state := got["item-quota-resumed"]
	if state.FailedAttempts != 1 || state.TotalAttempts != 1 {
		t.Fatalf("item-quota-resumed = %+v, want the resumed run's later failure counted", state)
	}
}

func TestReadCircuitBreakerStatesRequestAmendmentsRFC3339Nano(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const amendTS = "2026-12-04T10:13:16.997562972Z"
	amendTime, err := time.Parse(time.RFC3339Nano, amendTS)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		// Insert 4 failed runs before the amendment timestamp.
		for i := 1; i <= 4; i++ {
			rid := "run-pre-" + string(rune('0'+i))
			ts := amendTime.Add(-time.Duration(5-i) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-amend-rfc3339', 'lane-1', 'agy', ?, 1, ?, ?, '[]', ?, 500000)`,
				rid, run.StateExited, ts, ts+1000, i,
			); err != nil {
				return err
			}
		}
		// Insert a request_amendments row with RFC3339Nano TEXT created_at.
		if _, err := tx.Exec(
			`INSERT INTO request_amendments (amendment_id, item_id, seq, design_run_id, call_ids_json, statement_json, content_hash, created_at)
			 VALUES ('amend-1', 'item-amend-rfc3339', 1, 'run-design-1', '[]', '{}', 'hash-1', ?)`,
			amendTS,
		); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-amend-rfc3339"})
		return err
	}); err != nil {
		t.Fatalf("ReadCircuitBreakerStatesForItems failed on RFC3339Nano request_amendments.created_at: %v", err)
	}

	stItem := got["item-amend-rfc3339"]
	if stItem.Tripped || stItem.FailedAttempts != 0 || stItem.CumulativeTokens != 0 {
		t.Fatalf("item-amend-rfc3339 = %+v, want generation reset to 0", stItem)
	}
	if stItem.Reset.AtMS != amendTime.UnixMilli() {
		t.Fatalf("Reset.AtMS = %d, want %d", stItem.Reset.AtMS, amendTime.UnixMilli())
	}

	// A failed run after the amendment is counted in the new generation.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		ts := amendTime.Add(time.Minute).UnixMilli()
		_, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
			 VALUES ('run-post-1', 'item-amend-rfc3339', 'lane-1', 'agy', ?, 1, ?, ?, '[]', 5, 250000)`,
			run.StateExited, ts, ts+1000,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-amend-rfc3339"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stItem = got["item-amend-rfc3339"]
	if stItem.Tripped || stItem.FailedAttempts != 1 || stItem.CumulativeTokens != 250000 {
		t.Fatalf("item-amend-rfc3339 after post-amendment run = %+v, want 1 failed attempt and 250000 tokens", stItem)
	}
}

func TestCircuitBreakerExcludesAcquittedAttemptsAndTokens(t *testing.T) {
	t.Parallel()

	acquitted := []CircuitBreakerAttempt{
		{RunID: "judge-1", Attempt: 1, Seat: "review", StartedAt: 100, Tokens: 8_000_000, Failed: true, Acquitted: true},
		{RunID: "judge-2", Attempt: 2, Seat: "review", StartedAt: 200, Tokens: 7_000_000, Failed: true, Acquitted: true},
		{RunID: "judge-3", Attempt: 3, Seat: "review", StartedAt: 300, Tokens: 1_000_000, Failed: true, Acquitted: true},
		{RunID: "judge-4", Attempt: 4, Seat: "review", StartedAt: 400, Tokens: 1_000_000, Failed: true, Acquitted: true},
	}
	st := EvaluateCircuitBreaker("item-judge", acquitted, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.FailedAttempts != 0 || st.TotalAttempts != 0 || st.CumulativeTokens != 0 {
		t.Fatalf("acquitted judge runs: got %+v, want zero attempt/token charge", st)
	}
}

func TestReadCircuitBreakerStatesExcludesJudgeUnreadableAndInfraJudgeRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	itemIDs := []string{
		"item-run-node-post-gate",
		"item-legacy-post-gate",
		"item-standalone-judge",
		"item-infra-refusal",
		"item-candidate-failure",
	}
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		insertRun := func(itemID, runID, node string, atOffset, eventSeq int) error {
			ts := baseAt.Add(time.Duration(atOffset) * time.Minute).UnixMilli()
			_, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, node, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens, end_cause)
				 VALUES (?, ?, 'lane-1', 'fixture', ?, ?, 1, ?, ?, '[]', ?, 4000000, ?)`,
				runID, itemID, node, run.StateExited, ts, ts+1000, eventSeq, run.EndProviderError,
			)
			return err
		}
		appendRefusal := func(itemID, runID, step string, atOffset int) error {
			_, err := tx.Append(event.Event{
				Kind: storelog.RefusalKind, ObjectType: "run", ObjectID: &runID,
				Payload: []byte(`{"item_id":"` + itemID + `","step":"` + step + `"}`),
				At:      baseAt.Add(time.Duration(atOffset) * time.Minute),
			})
			return err
		}

		// Real runs.node post-gate readers are acquitted without node_runs or refusal rows.
		for i := 1; i <= 4; i++ {
			if err := insertRun(itemIDs[0], "run-post-gate-"+string(rune('0'+i)), "post-gate-review", i, i); err != nil {
				return err
			}
		}

		// Legacy judge requests identify post-gate readers only through the event payload.
		for i := 1; i <= 4; i++ {
			rid := "run-legacy-post-gate-" + string(rune('0'+i))
			if err := insertRun(itemIDs[1], rid, "", i+10, i+10); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, 'drain.judge.request', 'run', ?, ?)`,
				baseAt.Add(time.Duration(i+10)*time.Minute).UnixMilli(), rid,
				[]byte(`{"item_id":"item-legacy-post-gate","post_gate_reader":"landing"}`),
			); err != nil {
				return err
			}
		}

		// Standalone runs.node=judge infrastructure retries have no refusal or node_runs row.
		for i := 1; i <= 4; i++ {
			if err := insertRun(itemIDs[2], "run-standalone-judge-"+string(rune('0'+i)), "judge", i+20, i+20); err != nil {
				return err
			}
		}

		// Judge-unreadable and verify-no-verdict refusals are infrastructure endings.
		for i := 1; i <= 4; i++ {
			rid := "run-infra-refusal-" + string(rune('0'+i))
			if err := insertRun(itemIDs[3], rid, "build", i+30, i+30); err != nil {
				return err
			}
			step := drainmodel.ReasonJudgeUnreadable
			if i == 4 {
				step = RefusalVerifyNoVerdict
			}
			if err := appendRefusal(itemIDs[3], rid, step, i+30); err != nil {
				return err
			}
		}

		// Candidate-failure refusals from judge and judge-1 runs still charge the breaker.
		for i := 1; i <= 4; i++ {
			node := "judge"
			step := ReasonEvalFailed
			if i%2 == 0 {
				node = "judge-1"
				step = RefusalVerifyNotDone
			}
			rid := "run-candidate-failure-" + string(rune('0'+i))
			if err := insertRun(itemIDs[4], rid, node, i+40, i+40); err != nil {
				return err
			}
			if err := appendRefusal(itemIDs[4], rid, step, i+40); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, itemIDs)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, itemID := range itemIDs[:4] {
		if state := got[itemID]; state.Tripped || state.FailedAttempts != 0 || state.TotalAttempts != 0 || state.CumulativeTokens != 0 {
			t.Errorf("%s = %+v, want acquitted with zero attempts and tokens", itemID, state)
		}
	}
	if state := got[itemIDs[4]]; !state.Tripped || !strings.Contains(state.TrippedBy, "attempts") || state.FailedAttempts != 4 {
		t.Errorf("%s = %+v, want genuine judge candidate failures counted", itemIDs[4], state)
	}
}

func TestCircuitBreakerPingPongAndNonConvergingAttempts(t *testing.T) {
	t.Parallel()

	// 1. One design/review cycle does not trip.
	oneCycle := []CircuitBreakerAttempt{
		{RunID: "run-p-a1-n1", Attempt: 1, Seat: "design", StartedAt: 100},
		{RunID: "run-p-a1-n2", Attempt: 1, Seat: "review", StartedAt: 200},
		{RunID: "run-p-a2-n1", Attempt: 2, Seat: "design", StartedAt: 300},
	}
	st := EvaluateCircuitBreaker("item-p", oneCycle, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.PingPongCycles != 1 {
		t.Fatalf("1.5 ping-pong cycles: got %+v, want PingPongCycles=1 and not tripped", st)
	}

	// 2. Completing the 2nd design/review cycle trips the circuit breaker.
	twoCycles := append(oneCycle, CircuitBreakerAttempt{RunID: "run-p-a2-n2", Attempt: 2, Seat: "review", StartedAt: 400})
	st = EvaluateCircuitBreaker("item-p", twoCycles, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.TrippedBy != "ping-pong" || st.PingPongCycles != 2 {
		t.Fatalf("2 ping-pong cycles: got %+v, want tripped by ping-pong with PingPongCycles=2", st)
	}
	if !strings.HasPrefix(st.Reason(), drainmodel.ReasonRetryCircuitBreaker+":") || !strings.Contains(st.Reason(), "ping-pong") {
		t.Fatalf("ping-pong Reason() = %q, want retry-circuit-breaker with ping-pong detail", st.Reason())
	}

	// 3. Forward progress on another seat (build) resets the ping-pong streak.
	withProgress := []CircuitBreakerAttempt{
		{RunID: "run-q-a1-n1", Attempt: 1, Seat: "design", StartedAt: 100},
		{RunID: "run-q-a1-n2", Attempt: 1, Seat: "review", StartedAt: 200},
		{RunID: "run-q-a1-n3", Attempt: 1, Seat: "build", StartedAt: 300},
		{RunID: "run-q-a2-n1", Attempt: 2, Seat: "design", StartedAt: 400},
		{RunID: "run-q-a2-n2", Attempt: 2, Seat: "review", StartedAt: 500},
	}
	st = EvaluateCircuitBreaker("item-q", withProgress, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.PingPongCycles != 1 {
		t.Fatalf("ping-pong with build progress: got %+v, want PingPongCycles=1 and not tripped", st)
	}

	// 4. Multiple workflow nodes in one attempt count as 1 total attempt and do not trip.
	singleAttemptNodes := []CircuitBreakerAttempt{
		{RunID: "run-w-a1-n1", Attempt: 1, Seat: "plan", StartedAt: 100},
		{RunID: "run-w-a1-n2", Attempt: 1, Seat: "scout", StartedAt: 200},
		{RunID: "run-w-a1-n3", Attempt: 1, Seat: "build", StartedAt: 300},
		{RunID: "run-w-a1-n4", Attempt: 1, Seat: "review", StartedAt: 400},
		{RunID: "run-w-a1-n5", Attempt: 1, Seat: "verify", StartedAt: 500},
		{RunID: "run-w-a1-n6", Attempt: 1, Seat: "audit", StartedAt: 600},
	}
	st = EvaluateCircuitBreaker("item-w", singleAttemptNodes, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.TotalAttempts != 1 {
		t.Fatalf("6 nodes in attempt 1: got %+v, want TotalAttempts=1 and not tripped", st)
	}

	// 5. Five exit-0 non-converging attempts (a1..a5) trip even with 0 failed attempts.
	var nonConverging []CircuitBreakerAttempt
	for i := 1; i <= 4; i++ {
		nonConverging = append(nonConverging, CircuitBreakerAttempt{
			RunID: "run-nc-a" + string(rune('0'+i)), Attempt: i, Seat: "plan", StartedAt: int64(i * 100),
		})
	}
	st = EvaluateCircuitBreaker("item-nc", nonConverging, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.TotalAttempts != 4 {
		t.Fatalf("4 non-converging attempts: got %+v, want TotalAttempts=4 and not tripped", st)
	}
	nonConverging = append(nonConverging, CircuitBreakerAttempt{
		RunID: "run-nc-a5", Attempt: 5, Seat: "plan", StartedAt: 500,
	})
	st = EvaluateCircuitBreaker("item-nc", nonConverging, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.TrippedBy != "non-converging" || st.TotalAttempts != 5 {
		t.Fatalf("5 non-converging attempts: got %+v, want tripped by non-converging", st)
	}
	if !strings.HasPrefix(st.Reason(), drainmodel.ReasonRetryCircuitBreaker+":") || !strings.Contains(st.Reason(), "non-converging") {
		t.Fatalf("non-converging Reason() = %q, want retry-circuit-breaker with non-converging detail", st.Reason())
	}

	// 6. Acquitted attempts do not count toward non-converging or ping-pong ceilings.
	var acquitted []CircuitBreakerAttempt
	for i := 1; i <= 6; i++ {
		seat := "design"
		if i%2 == 0 {
			seat = "review"
		}
		acquitted = append(acquitted, CircuitBreakerAttempt{
			RunID: "run-acq-a" + string(rune('0'+i)), Attempt: i, Seat: seat, StartedAt: int64(i * 100), Acquitted: true,
		})
	}
	st = EvaluateCircuitBreaker("item-acq", acquitted, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.TotalAttempts != 0 || st.PingPongCycles != 0 {
		t.Fatalf("acquitted runs: got %+v, want 0 total/ping-pong and not tripped", st)
	}
}

func TestReadCircuitBreakerStatesPingPongAndNonConvergingFromStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS seat_dispatches (
			ordinal INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id TEXT NOT NULL UNIQUE,
			seat TEXT NOT NULL,
			backend TEXT NOT NULL
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS node_runs (
			item_id TEXT NOT NULL,
			attempt INTEGER NOT NULL,
			node_id TEXT NOT NULL,
			run_id TEXT NOT NULL UNIQUE,
			outcome TEXT NOT NULL,
			seat TEXT,
			model TEXT,
			quick_way INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY(item_id,attempt,node_id)
		)`); err != nil {
			return err
		}

		// item-pingpong: design -> review -> design -> review (all exit 0, no refusal).
		pp := []struct {
			attempt int
			node    string
			seat    string
		}{
			{1, "design", "design"},
			{1, "review", "review"},
			{2, "design", "design"},
			{2, "review", "review"},
		}
		for i, step := range pp {
			rid := "run-item-pingpong-a" + string(rune('0'+step.attempt)) + "-" + step.node
			ts := baseAt.Add(time.Duration(i+1) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-pingpong', 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
				rid, run.StateExited, ts, ts+1000, i+1,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome, seat) VALUES ('item-pingpong', ?, ?, ?, 'passed', ?)`,
				step.attempt, step.node, rid, step.seat,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO seat_dispatches (run_id, seat, backend) VALUES (?, ?, 'agy')`,
				rid, step.seat,
			); err != nil {
				return err
			}
		}

		// item-tooling-obstacle: an infrastructure refusal in the review seat is excluded
		// from the design/review alternation.
		obstacleSteps := []struct {
			attempt    int
			node, seat string
		}{
			{1, "design", "design"}, {1, "check", "review"}, {2, "design", "design"},
		}
		for i, step := range obstacleSteps {
			rid := fmt.Sprintf("run-item-tooling-obstacle-a%d-%s", step.attempt, step.node)
			ts := baseAt.Add(time.Duration(i+20) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-tooling-obstacle', 'lane-1', 'pi-review', ?, 2, ?, ?, '[]', ?, 100000)`,
				rid, run.StateExited, ts, ts+1000, i+20,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome, seat) VALUES ('item-tooling-obstacle', ?, ?, ?, 'failed', ?)`,
				step.attempt, step.node, rid, step.seat,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO seat_dispatches (run_id, seat, backend) VALUES (?, ?, 'pi-review')`, rid, step.seat); err != nil {
				return err
			}
			if step.node == "check" {
				id := rid
				if _, err := tx.Append(event.Event{Kind: storelog.RefusalKind, ObjectType: "run", ObjectID: &id,
					Payload: []byte(`{"item_id":"item-tooling-obstacle","step":"obstacle-tooling"}`), At: baseAt.Add(time.Duration(i+20) * time.Minute)}); err != nil {
					return err
				}
			}
		}

		// item-spin: 5 exit-0 plan attempts a1..a5 without landing.
		for i := 1; i <= 5; i++ {
			rid := "run-item-spin-a" + string(rune('0'+i))
			ts := baseAt.Add(time.Duration(i+10) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-spin', 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
				rid, run.StateExited, ts, ts+1000, i+10,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO seat_dispatches (run_id, seat, backend) VALUES (?, 'plan', 'agy')`,
				rid,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-pingpong", "item-spin", "item-tooling-obstacle"})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if !got["item-pingpong"].Tripped || got["item-pingpong"].TrippedBy != "ping-pong" || got["item-pingpong"].PingPongCycles != 2 {
		t.Fatalf("item-pingpong = %+v, want tripped by ping-pong (2 cycles)", got["item-pingpong"])
	}
	if !got["item-spin"].Tripped || got["item-spin"].TrippedBy != "non-converging" || got["item-spin"].TotalAttempts != 5 {
		t.Fatalf("item-spin = %+v, want tripped by non-converging (5 attempts)", got["item-spin"])
	}
	if got["item-tooling-obstacle"].PingPongCycles != 0 || got["item-tooling-obstacle"].TrippedBy == "ping-pong" {
		t.Fatalf("item-tooling-obstacle = %+v, want review tooling obstacle excluded from ping-pong", got["item-tooling-obstacle"])
	}
}

// No-split answers leave the design/review alternation intact even though they do not
// consume the pre-split build-attempt slot.
func TestCircuitBreakerAcquittedReviewObstacleDoesNotCountAsPingPong(t *testing.T) {
	t.Parallel()
	attempts := []CircuitBreakerAttempt{
		{RunID: "design-1", Attempt: 1, Seat: "design", StartedAt: 100},
		{RunID: "review-obstacle", Attempt: 1, Seat: "review", StartedAt: 200, Acquitted: true},
		{RunID: "design-2", Attempt: 2, Seat: "design", StartedAt: 300},
	}
	st := EvaluateCircuitBreaker("item-obstacle", attempts, CircuitBreakerReset{}, 0, 0)
	if st.PingPongCycles != 0 || st.TrippedBy == "ping-pong" {
		t.Fatalf("acquitted review obstacle = %+v, want no ping-pong cycle", st)
	}
}

func TestCircuitBreakerNoSplitAnswerIsNotPingPong(t *testing.T) {
	t.Parallel()

	// The auxiliary design calls still account for the real review ping-pong sequence.
	attempts := []CircuitBreakerAttempt{
		{RunID: "run-n-a1-n1", Attempt: 1, Seat: "design", StartedAt: 100, NoSplitAnswer: true},
		{RunID: "run-n-a1-n2", Attempt: 1, Seat: "review", StartedAt: 200},
		{RunID: "run-n-a2-n1", Attempt: 2, Seat: "design", StartedAt: 300, NoSplitAnswer: true},
		{RunID: "run-n-a2-n2", Attempt: 2, Seat: "review", StartedAt: 400},
	}
	st := EvaluateCircuitBreaker("item-n", attempts, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.PingPongCycles != 2 {
		t.Fatalf("no-split design runs: got %+v, want PingPongCycles=2 and tripped", st)
	}

	// The same shape with genuine design runs still trips at two cycles.
	genuine := []CircuitBreakerAttempt{
		{RunID: "run-g-a1-n1", Attempt: 1, Seat: "design", StartedAt: 100},
		{RunID: "run-g-a1-n2", Attempt: 1, Seat: "review", StartedAt: 200},
		{RunID: "run-g-a2-n1", Attempt: 2, Seat: "design", StartedAt: 300},
		{RunID: "run-g-a2-n2", Attempt: 2, Seat: "review", StartedAt: 400},
	}
	st = EvaluateCircuitBreaker("item-g", genuine, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.TrippedBy != "ping-pong" || st.PingPongCycles != 2 {
		t.Fatalf("genuine ping-pong: got %+v, want tripped by ping-pong with PingPongCycles=2", st)
	}
}

// The store path preserves review ping-pong accounting while excluding no-split runs
// from the total-attempt side of the breaker.
func TestCircuitBreakerNoSplitDoesNotConsumePostSplitTotalAttemptSlot(t *testing.T) {
	t.Parallel()
	attempts := []CircuitBreakerAttempt{
		{RunID: "run-a1", Attempt: 1, Seat: "build", StartedAt: 100},
		{RunID: "run-a2", Attempt: 2, Seat: "build", StartedAt: 200},
		{RunID: "run-a3", Attempt: 3, Seat: "build", StartedAt: 300},
		{RunID: "run-a4", Attempt: 4, Seat: "build", StartedAt: 400},
		{RunID: "run-a5", Attempt: 5, Seat: "design", StartedAt: 500, NoSplitAnswer: true},
	}
	st := EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.TotalAttempts != 4 {
		t.Fatalf("pre-split breaker after no-split = %+v, want one post-no-split build slot", st)
	}
}

func TestCircuitBreakerNoSplitStillParticipatesInReviewPingPong(t *testing.T) {
	t.Parallel()
	attempts := []CircuitBreakerAttempt{
		{RunID: "run-a1-design", Attempt: 1, Seat: "design", StartedAt: 100, NoSplitAnswer: true},
		{RunID: "run-a1-review", Attempt: 1, Seat: "review", StartedAt: 200},
		{RunID: "run-a2-design", Attempt: 2, Seat: "design", StartedAt: 300, NoSplitAnswer: true},
		{RunID: "run-a2-review", Attempt: 2, Seat: "review", StartedAt: 400},
	}
	st := EvaluateCircuitBreaker("item-a", attempts, CircuitBreakerReset{}, 0, 0)
	if st.PingPongCycles != 2 || st.TrippedBy != "ping-pong" {
		t.Fatalf("no-split review ping-pong = %+v, want two cycles preserved", st)
	}
}

func TestCircuitBreakerPassedReviewCheckResetsNonConvergingAttempts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS node_runs (
			item_id TEXT NOT NULL,
			attempt INTEGER NOT NULL,
			node_id TEXT NOT NULL,
			run_id TEXT NOT NULL UNIQUE,
			outcome TEXT NOT NULL,
			seat TEXT,
			model TEXT,
			quick_way INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY(item_id,attempt,node_id)
		)`); err != nil {
			return err
		}
		for attempt := 1; attempt <= 6; attempt++ {
			rid := fmt.Sprintf("run-item-pass-check-a%d-n1", attempt)
			ts := baseAt.Add(time.Duration(attempt) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, node, seat, state, exit_code, started_at, finished_at, artifact_refs, event_seq)
				 VALUES (?, 'item-pass-check', 'lane-1', 'agy', 'answer', 'design', ?, 0, ?, ?, '[]', ?)`,
				rid, run.StateExited, ts, ts+1000, attempt,
			); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome, seat)
				 VALUES ('item-pass-check', ?, 'answer', ?, 'passed', 'design')`, attempt, rid,
			); err != nil {
				return err
			}
		}
		checkRunID := "run-item-pass-check-a4-n2"
		ts := baseAt.Add(4*time.Minute + 30*time.Second).UnixMilli()
		if _, err := tx.Exec(
			`INSERT INTO runs (run_id, item_id, lane_id, backend, node, seat, state, exit_code, started_at, finished_at, artifact_refs, event_seq)
			 VALUES (?, 'item-pass-check', 'lane-1', 'agy', 'check', 'review', ?, 0, ?, ?, '[]', 7)`,
			checkRunID, run.StateExited, ts, ts+1000,
		); err != nil {
			return err
		}
		_, err := tx.Exec(
			`INSERT INTO node_runs (item_id, attempt, node_id, run_id, outcome, seat)
			 VALUES ('item-pass-check', 4, 'check', ?, 'passed', 'review')`, checkRunID,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-pass-check"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state := got["item-pass-check"]
	if state.Tripped {
		t.Fatalf("passing review/check attempt did not reset non-converging attempts: %+v", state)
	}
	if state.TotalAttempts != 2 {
		t.Fatalf("TotalAttempts = %d, want 2 attempts after the passing review/check node", state.TotalAttempts)
	}
}

func TestReadCircuitBreakerStatesNoSplitAnswerFromStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	st, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	baseAt := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS seat_dispatches (
			ordinal INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id TEXT NOT NULL UNIQUE,
			seat TEXT NOT NULL,
			backend TEXT NOT NULL
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-ns', 'ns', 'in-queue', 0), ('item-real', 'real', 'in-queue', 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO split_calls (item_id, caller, run_id, signals, status, design_run_id, created_at) VALUES
			('item-ns', 'design', 'run-item-ns-a1-design', X'7B7D', 'no-split', 'run-item-ns-a1-design', '2026-12-19T12:00:00Z'),
			('item-ns', 'design', 'run-item-ns-a2-design', X'7B7D', 'no-split', 'run-item-ns-a2-design', '2026-12-19T12:05:00Z'),
			('item-real', 'design', 'run-item-real-unrelated', X'7B7D', 'no-split', 'run-item-real-unrelated', '2026-12-19T12:00:00Z')`); err != nil {
			return err
		}
		// item-ns and item-real share the design/review shape; item-ns's design runs are no-split.
		for _, item := range []string{"item-ns", "item-real"} {
			for i, step := range []struct {
				attempt int
				seat    string
			}{{1, "design"}, {1, "review"}, {2, "design"}, {2, "review"}} {
				rid := "run-" + item + "-a" + string(rune('0'+step.attempt)) + "-" + step.seat
				if item == "item-ns" && step.seat == "design" {
					rid = "run-item-ns-a" + string(rune('0'+step.attempt)) + "-design"
				}
				ts := baseAt.Add(time.Duration(i+1) * time.Minute).UnixMilli()
				if _, err := tx.Exec(
					`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
					 VALUES (?, ?, 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
					rid, item, run.StateExited, ts, ts+1000, i+1,
				); err != nil {
					return err
				}
				if _, err := tx.Exec(
					`INSERT INTO seat_dispatches (run_id, seat, backend) VALUES (?, ?, 'agy')`,
					rid, step.seat,
				); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-ns", "item-real"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !got["item-ns"].Tripped || got["item-ns"].PingPongCycles != 2 || got["item-ns"].TotalAttempts != 2 {
		t.Fatalf("item-ns with no-split design runs = %+v, want ping-pong preserved and 2 real attempts", got["item-ns"])
	}
	if !got["item-real"].Tripped || got["item-real"].TrippedBy != "ping-pong" || got["item-real"].PingPongCycles != 2 {
		t.Fatalf("item-real = %+v, want tripped by ping-pong (2 cycles)", got["item-real"])
	}
}

func TestReadCircuitBreakerExcludesConflictRefusals(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	baseAt := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES ('item-conflict', 'conflict', 'in-queue', 0)`); err != nil {
			return err
		}
		for i := 1; i <= 4; i++ {
			rid := fmt.Sprintf("run-item-conflict-a%d-n1", i)
			ts := baseAt.Add(time.Duration(i) * time.Minute).UnixMilli()
			if _, err := tx.Exec(
				`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at, artifact_refs, event_seq, usage_tokens)
				 VALUES (?, 'item-conflict', 'lane-1', 'agy', ?, 0, ?, ?, '[]', ?, 100000)`,
				rid, run.StateExited, ts, ts+1000, i,
			); err != nil {
				return err
			}
			payload, _ := json.Marshal(map[string]any{
				"item_id": "item-conflict",
				"step":    RefusalConflict,
				"detail":  "CONFLICT (content): Merge conflict in foo.go",
			})
			if _, err := tx.Append(event.Event{
				Kind:       storelog.RefusalKind,
				ObjectType: "run",
				ObjectID:   &rid,
				Payload:    payload,
				At:         baseAt.Add(time.Duration(i) * time.Minute),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var got map[string]CircuitBreakerState
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-conflict"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cb := got["item-conflict"]
	if cb.Tripped || cb.FailedAttempts != 0 {
		t.Fatalf("item-conflict circuit breaker = %+v, want not tripped and 0 failed attempts", cb)
	}
}

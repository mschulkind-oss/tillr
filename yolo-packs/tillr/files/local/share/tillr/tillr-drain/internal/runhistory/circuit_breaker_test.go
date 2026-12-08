package runhistory

import (
	"context"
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
		got, err = ReadCircuitBreakerStatesForItems(r, []string{"item-attempts", "item-tokens", "item-acquitted"})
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
	if got["item-acquitted"].Tripped || got["item-acquitted"].FailedAttempts != 0 {
		t.Fatalf("item-acquitted = %+v, want 0 failed attempts and not tripped", got["item-acquitted"])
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

package watch

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchConsumersMigrationStoreAndState(t *testing.T) {
	ctx := context.Background()

	// --store schema has watch_consumers with consumer_id, last_seq, updated_at.
	s := watchStore(t)
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		has, err := tableExists(rd, "watch_consumers")
		if err != nil {
			return err
		}
		if !has {
			t.Fatal("watch_consumers missing from --store schema")
		}
		var count int
		return rd.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('watch_consumers') WHERE name IN ('consumer_id','last_seq','updated_at')`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}

	// --state schema has watch_consumers, and reopening an older state file
	// without watch_consumers adds it via additive migration.
	statePath := filepath.Join(t.TempDir(), "watch-state.db")
	st, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(`DROP TABLE watch_consumers`)
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.ReadState(ctx, func(rd StateReader) error {
		var count int
		if err := rd.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('watch_consumers') WHERE name IN ('consumer_id','last_seq','updated_at')`).Scan(&count); err != nil {
			return err
		}
		if count != 3 {
			t.Fatalf("watch_consumers column count = %d, want 3", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestConsumerTransitionsAndCursorPersistenceStore(t *testing.T) {
	ctx := context.Background()
	s := watchStore(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	if err := event.Register("watch-test.fail", "watch-test"); err != nil {
		t.Fatal(err)
	}
	if err := event.Register("watch-test.pass", "watch-test"); err != nil {
		t.Fatal(err)
	}

	rule := Rule{
		ID:       "sub-rule",
		Scope:    "*",
		Severity: "warning",
		Enabled:  true,
		Reads:    Reads{Events: []string{"watch-test.fail", "watch-test.pass"}},
		When: When{
			Pattern:   PredicateMatch,
			GroupBy:   "item",
			Threshold: 1,
			Window:    5 * time.Minute,
			Match:     mustExpr(t, `event.kind == "watch-test.fail"`),
			ClearWhen: mustExpr(t, `event.kind == "watch-test.pass"`),
		},
		Guidance: Guidance{Summary: "failed {{subject}}"},
	}

	e := Evaluator{Store: s, Rules: []Rule{rule}, Clock: func() time.Time { return now }}
	// First pass establishes the rule load baseline; subsequent facts trigger.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "watch-test.fail", At: now, Payload: []byte(`{"item":"i1"}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Acknowledge, then clear to produce 3 watch.alert.* transitions.
	var alertID string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id='sub-rule'`).Scan(&alertID)
	}); err != nil {
		t.Fatal(err)
	}
	note := "checking"
	if err := e.Ack(ctx, alertID, "tester", &note); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "watch-test.pass", At: now.Add(time.Second), Payload: []byte(`{"item":"i1"}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.Clock = func() time.Time { return now.Add(2 * time.Second) }
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	all, err := e.ConsumerTransitions(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("len(transitions) = %d, want 3: %+v", len(all), all)
	}
	wantKinds := []string{openedKind, acknowledgedKind, resolvedKind}
	for i, wantKind := range wantKinds {
		if all[i].Kind != wantKind {
			t.Errorf("tr[%d].Kind = %q, want %q", i, all[i].Kind, wantKind)
		}
		if all[i].AlertID != alertID || all[i].RuleID != "sub-rule" || all[i].Subject != "i1" {
			t.Errorf("tr[%d] metadata mismatch: %+v", i, all[i])
		}
		if all[i].Bundle == nil || all[i].Bundle.Guidance.Summary != "failed i1" {
			t.Errorf("tr[%d].Bundle = %+v, want summary 'failed i1'", i, all[i].Bundle)
		}
	}

	// Advance c1 to the first transition; c1 resumes strictly after it, while c2 still sees all 3.
	if err := e.AdvanceConsumer(ctx, "c1", all[0].Seq); err != nil {
		t.Fatal(err)
	}
	cur, err := e.ConsumerCursor(ctx, "c1")
	if err != nil || cur != all[0].Seq {
		t.Fatalf("ConsumerCursor(c1) = %d, %v; want %d", cur, err, all[0].Seq)
	}
	// Monotonic: advancing to a smaller seq does not regress.
	if err := e.AdvanceConsumer(ctx, "c1", 0); err != nil {
		t.Fatal(err)
	}
	cur, err = e.ConsumerCursor(ctx, "c1")
	if err != nil || cur != all[0].Seq {
		t.Fatalf("ConsumerCursor(c1) after 0 = %d, %v; want %d", cur, err, all[0].Seq)
	}
	var updatedAt int64
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT updated_at FROM watch_consumers WHERE consumer_id='c1'`).Scan(&updatedAt)
	}); err != nil {
		t.Fatal(err)
	}
	if updatedAt <= 0 {
		t.Fatalf("updated_at = %d, want > 0", updatedAt)
	}

	rest, err := e.ConsumerTransitions(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) != 2 || rest[0].Seq != all[1].Seq || rest[1].Seq != all[2].Seq {
		t.Fatalf("c1 resumed transitions = %+v, want [%d, %d]", rest, all[1].Seq, all[2].Seq)
	}

	c2All, err := e.ConsumerTransitions(ctx, "c2")
	if err != nil {
		t.Fatal(err)
	}
	if len(c2All) != 3 {
		t.Fatalf("c2 transitions = %d, want 3", len(c2All))
	}
}

func TestConsumerTransitionsAndCursorPersistenceState(t *testing.T) {
	ctx := context.Background()
	statePath := filepath.Join(t.TempDir(), "state.db")
	st, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	var seq1, seq2 int64
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		if _, err := tx.Exec(`INSERT INTO alert_episodes(
			alert_id, rule_id, subject_key, episode_num, state, severity,
			condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json
		) VALUES ('a-1', 'r-1', 's-1', 1, 'open', 'high', '', 1, ?, 1, ?, '{"summary":"alert s-1"}')`,
			now.UnixMilli(), now.UnixMilli()); err != nil {
			return err
		}
		var err error
		seq1, err = tx.AppendNotice(StateEvent{Kind: openedKind, ObjectType: "alert", ObjectID: "a-1", At: now})
		if err != nil {
			return err
		}
		seq2, err = tx.AppendNotice(StateEvent{Kind: resolvedKind, ObjectType: "alert", ObjectID: "a-1", At: now.Add(time.Second)})
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}

	e := Evaluator{State: st, Clock: func() time.Time { return now }}
	trs, err := e.ConsumerTransitions(ctx, "state-sub")
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	if len(trs) != 2 || trs[0].Seq != seq1 || trs[1].Seq != seq2 {
		st.Close()
		t.Fatalf("initial transitions = %+v, want seqs [%d, %d]", trs, seq1, seq2)
	}
	if err := e.AdvanceConsumer(ctx, "state-sub", seq1); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen state file to verify persistence across restarts.
	reopened, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	e2 := Evaluator{State: reopened}
	cur, err := e2.ConsumerCursor(ctx, "state-sub")
	if err != nil || cur != seq1 {
		t.Fatalf("reopened ConsumerCursor = %d, %v; want %d", cur, err, seq1)
	}
	rest, err := e2.ConsumerTransitions(ctx, "state-sub")
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) != 1 || rest[0].Seq != seq2 || rest[0].Kind != resolvedKind {
		t.Fatalf("reopened transitions = %+v, want [%d resolved]", rest, seq2)
	}

	// Ensure unused sql import is not left if unused.
	_ = sql.ErrNoRows
}

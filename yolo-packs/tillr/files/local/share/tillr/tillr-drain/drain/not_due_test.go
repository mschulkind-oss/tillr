package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestNotDuePlannerGateAndPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowStr := now.Format(time.RFC3339)
	future := now.Add(24 * time.Hour).UnixMilli()
	past := now.Add(-1 * time.Hour).UnixMilli()

	f, l := passFixture(t, "due-past", "not-due-dep", "not-due-unmapped", "blocked-future", "not-started-future", "landed-future", "inflight-future")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, stmt := range []struct {
			q    string
			args []any
		}{
			{`UPDATE items SET due_at = ? WHERE item_id = 'due-past'`, []any{past}},
			{`UPDATE items SET due_at = ? WHERE item_id = 'not-due-dep'`, []any{future}},
			{`UPDATE items SET due_at = ?, seat = 'nonexistent-seat' WHERE item_id = 'not-due-unmapped'`, []any{future}},
			{`UPDATE items SET state = 'blocked', due_at = ? WHERE item_id = 'blocked-future'`, []any{future}},
			{`UPDATE items SET state = 'not-started', due_at = ? WHERE item_id = 'not-started-future'`, []any{future}},
			{`UPDATE items SET state = 'landed', due_at = ? WHERE item_id = 'landed-future'`, []any{future}},
			{`UPDATE items SET due_at = ? WHERE item_id = 'inflight-future'`, []any{future}},
			{`INSERT INTO item_edges(item_id, blocked_by) VALUES ('not-due-dep', 'blocked-future')`, nil},
			{`INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle')`, nil},
			{`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES ('lane-2', 'leased', 'run-inflight-1', ?)`, []any{now.Add(time.Hour).UnixMilli()}},
			{`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, 'drain.started', 'run', 'run-inflight-1', '{"run_id":"run-inflight-1","item_id":"inflight-future","lane_id":"lane-2","backend":"pi","decision":{"item_id":"inflight-future","action":"dispatch","reason":"ready","lane_id":"lane-2","attempt":1,"from":"queued","to":"running","run_request":{"run_id":"run-inflight-1","item_id":"inflight-future","lane_id":"lane-2","backend":"pi"}}}')`, []any{now.UnixMilli()}},
		} {
			if _, err := tx.Exec(stmt.q, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	})

	s := openFixture(t, f.storePath)
	defer s.Close()

	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		envs, err := Plan(r, Pass{Now: nowStr}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}

		// Past due_at dispatches.
		if got := decisions["due-past"]; got.Action != ActionDispatch || got.Reason != ReasonReady {
			t.Fatalf("due-past = %+v, want dispatch (ready)", got)
		}
		// Future due_at on in-queue item holds as not-due ahead of dependency and seat/workflow checks.
		for _, id := range []string{"not-due-dep", "not-due-unmapped"} {
			got := decisions[id]
			if got.Action != ActionHold || got.Reason != ReasonNotDue || got.DueAt == nil || *got.DueAt != future {
				t.Fatalf("%s = %+v, want hold (not-due, due_at=%d)", id, got, future)
			}
		}
		// blocked, not-started, landed keep their own disposition even with future due_at.
		if got := decisions["blocked-future"]; got.Action != ActionHold || got.Reason != ReasonBlocked {
			t.Fatalf("blocked-future = %+v, want hold (blocked)", got)
		}
		if got := decisions["not-started-future"]; got.Action != ActionHold || got.Reason != ReasonNotReady {
			t.Fatalf("not-started-future = %+v, want hold (not-ready)", got)
		}
		if got := decisions["landed-future"]; got.Action != ActionHold || got.Reason != ReasonNotReady {
			t.Fatalf("landed-future = %+v, want hold (not-ready)", got)
		}
		// In-flight item keeps its in-flight disposition and is not held as not-due.
		if got := decisions["inflight-future"]; got.Reason == ReasonNotDue {
			t.Fatalf("inflight-future was held as not-due: %+v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNotDuePlannerDecideDirect(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour).UnixMilli()
	def := definition.Definition{Ready: StateInQueue, Blocked: StateBlocked}
	p := &planner{
		definition: &def,
		at:         now,
		attempts:   map[string]int{},
	}
	// Ahead of dependency, retry, and no-policy checks for in-queue.
	d := p.decide(itemRow{ItemID: "a", State: StateInQueue, DueAt: &future}, []itemEdge{{Kind: "blocked_by", Target: "b"}})
	if d.Action != ActionHold || d.Reason != ReasonNotDue || d.DueAt == nil || *d.DueAt != future {
		t.Fatalf("decide(in-queue, future) = %+v, want hold not-due with DueAt=%d", d, future)
	}
	// blocked keeps ReasonBlocked.
	dBlocked := p.decide(itemRow{ItemID: "b", State: StateBlocked, DueAt: &future}, nil)
	if dBlocked.Action != ActionHold || dBlocked.Reason != ReasonBlocked {
		t.Fatalf("decide(blocked, future) = %+v, want hold blocked", dBlocked)
	}
}

func TestNotDueRankOrderingAndNoOverdueBoost(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	nowStr := now.Format(time.RFC3339)
	future := now.Add(2 * time.Hour).UnixMilli()
	barelyOverdue := now.Add(-1 * time.Minute).UnixMilli()
	threeWeeksOverdue := now.Add(-21 * 24 * time.Hour).UnixMilli()

	// Case 1: rank a not-due does not block rank b due on a single offered lane.
	f1, l1 := passFixture(t, "item-a", "item-b")
	fixtureWrite(t, f1, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET rank = 'a', due_at = ? WHERE item_id = 'item-a'`, future); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank = 'b', due_at = ? WHERE item_id = 'item-b'`, barelyOverdue); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle')`)
		return err
	})
	s1 := openFixture(t, f1.storePath)
	defer s1.Close()
	if err := s1.ReadTx(context.Background(), func(r *store.Reader) error {
		envs, err := Plan(r, Pass{Now: nowStr}, l1.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		if got := decisions["item-a"]; got.Action != ActionHold || got.Reason != ReasonNotDue {
			t.Fatalf("item-a = %+v, want hold not-due", got)
		}
		if got := decisions["item-b"]; got.Action != ActionDispatch || got.LaneID != "lane-1" {
			t.Fatalf("item-b = %+v, want dispatch on lane-1", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Case 2: rank a due beats rank b 3-weeks overdue on a single offered lane (no overdue boost).
	f2, l2 := passFixture(t, "item-a", "item-b")
	fixtureWrite(t, f2, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET rank = 'a', due_at = ? WHERE item_id = 'item-a'`, barelyOverdue); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET rank = 'b', due_at = ? WHERE item_id = 'item-b'`, threeWeeksOverdue); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle')`)
		return err
	})
	s2 := openFixture(t, f2.storePath)
	defer s2.Close()
	if err := s2.ReadTx(context.Background(), func(r *store.Reader) error {
		envs, err := Plan(r, Pass{Now: nowStr}, l2.cfg.Policy, nil)
		if err != nil {
			return err
		}
		decisions := map[string]Decision{}
		for _, env := range envs {
			var d Decision
			if err := json.Unmarshal(env.Payload, &d); err != nil {
				return err
			}
			decisions[d.ItemID] = d
		}
		if got := decisions["item-a"]; got.Action != ActionDispatch || got.LaneID != "lane-1" {
			t.Fatalf("item-a = %+v, want dispatch on lane-1", got)
		}
		if got := decisions["item-b"]; got.Action != ActionHold || (got.Reason != ReasonNoLane && got.Reason != ReasonAgentLimit) {
			t.Fatalf("item-b = %+v, want hold no-lane or agent-limit", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNotDueReportOnlyWritesZeroDispatchesAndEvents(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	future := now.Add(24 * time.Hour).UnixMilli()

	f, l := passFixture(t, "future-item")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			UPDATE items SET due_at = ? WHERE item_id = 'future-item';
			INSERT INTO lanes(lane_id, state) VALUES ('lane-1', 'idle');
		`, future)
		return err
	})
	l.cfg.Now = func() time.Time { return now }

	s := openFixture(t, f.storePath)
	var beforeDispatches, beforeEvents int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id = 'future-item'`).Scan(&beforeDispatches); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id = 'future-item'`).Scan(&beforeEvents)
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	if write := holdWriter(plannedApplication{decision: Decision{ItemID: "future-item", Action: ActionHold, Reason: ReasonNotDue, DueAt: &future}}, now); write != nil {
		t.Fatal("holdWriter returned non-nil for ReasonNotDue, want nil (report-only)")
	}
	if _, err := l.pass(context.Background(), &LoopResult{}); err != nil {
		t.Fatalf("pass: %v", err)
	}

	s2 := openFixture(t, f.storePath)
	defer s2.Close()
	var afterDispatches, afterEvents int
	if err := s2.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE item_id = 'future-item'`).Scan(&afterDispatches); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE object_id = 'future-item'`).Scan(&afterEvents)
	}); err != nil {
		t.Fatal(err)
	}
	if afterDispatches != beforeDispatches {
		t.Fatalf("dispatches count changed from %d to %d for not-due item", beforeDispatches, afterDispatches)
	}
	if afterEvents != beforeEvents {
		t.Fatalf("events count changed from %d to %d for not-due item", beforeEvents, afterEvents)
	}
}

func TestNotDueWhySummaryAndDetail(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	dueOneShot := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).UnixMilli()
	dueRecurring := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC).UnixMilli()
	sevenDaysMs := int64(7 * 24 * 60 * 60 * 1000)

	f, l := passFixture(t, "one-shot", "recurring")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET due_at = ? WHERE item_id = 'one-shot'`, dueOneShot); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET due_at = ?, recur_interval_ms = ? WHERE item_id = 'recurring'`, dueRecurring, sevenDaysMs)
		return err
	})

	s := openFixture(t, f.storePath)
	defer s.Close()
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{Now: now.Format(time.RFC3339)}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		if answer.Summary.NotDue != 2 {
			t.Fatalf("Summary.NotDue = %d, want 2", answer.Summary.NotDue)
		}
		if answer.Summary.Held[ReasonNotDue] != 0 || len(answer.Summary.Held) != 0 {
			t.Fatalf("Summary.Held = %v, want empty", answer.Summary.Held)
		}
		if answer.Summary.OwnerWaiting != 0 || answer.Summary.OperatorNext != 0 || answer.Summary.DesignNext != 0 || answer.Summary.DrainNext != 0 || answer.Summary.CouldRun != 0 {
			t.Fatalf("non-zero unexpected summary counters: %+v", answer.Summary)
		}
		if !strings.Contains(answer.Summary.String(), "not-due 2") {
			t.Fatalf("Summary.String() = %q, want not-due 2", answer.Summary.String())
		}
		rows := map[string]WhyRow{}
		for _, row := range answer.Rows {
			rows[row.ItemID] = row
		}
		r1 := rows["one-shot"]
		if r1.Reason != ReasonNotDue || r1.Class != "waits on the loop" || r1.Where != "queue" || r1.Mover != "the due time to arrive" {
			t.Fatalf("one-shot row = %+v", r1)
		}
		if r1.Why != "not-due: due 2026-12-03T00:00:00Z" {
			t.Fatalf("one-shot Why = %q, want %q", r1.Why, "not-due: due 2026-12-03T00:00:00Z")
		}
		r2 := rows["recurring"]
		if r2.Why != "not-due: due 2026-12-09T00:00:00Z · every 7d" {
			t.Fatalf("recurring Why = %q, want %q", r2.Why, "not-due: due 2026-12-09T00:00:00Z · every 7d")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

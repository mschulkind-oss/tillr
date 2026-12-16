package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestEvaluateItemQuietStateUnit(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	cfg := QuietConfig{FixStallAfter: 2 * time.Hour, UnqueuedGrace: 10 * time.Minute}
	openEp := QuietEpisode{AlertID: "alrt-1", State: "open", SettlementState: "uninvestigated", ConditionFiring: true}

	t.Run("in-queue with active lease stays quiet even past fix_stall_after", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "in-queue", UpdatedAt: now.Add(-10 * time.Hour)}
		dec := evaluateItemQuietState(item, true, now.Add(-10*time.Hour), openEp, now, cfg)
		if !dec.QuietActive || dec.QuietReason != QuietReasonActiveFixItem || dec.WakeCause != "" || dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("in-queue with recent activity within fix_stall_after stays quiet", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "in-queue", UpdatedAt: now.Add(-30 * time.Minute)}
		dec := evaluateItemQuietState(item, false, now.Add(-30*time.Minute), openEp, now, cfg)
		if !dec.QuietActive || dec.QuietReason != QuietReasonActiveFixItem || dec.WakeCause != "" || dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("in-queue without lease and idle >= fix_stall_after wakes linked-item-stalled", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "in-queue", UpdatedAt: now.Add(-2 * time.Hour)}
		dec := evaluateItemQuietState(item, false, now.Add(-2*time.Hour), openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "linked-item-stalled" || !dec.ShouldEmitWake || dec.NextWakeCause != "linked-item-stalled" {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("blocked wakes linked-item-blocked", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "blocked", WaitingOn: "owner-decision"}
		dec := evaluateItemQuietState(item, false, now, openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "linked-item-blocked" || !dec.ShouldEmitWake || dec.WaitingOn != "owner-decision" {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("blocked on design seat stays quiet with active lease or recent activity", func(t *testing.T) {
		waiting := `{"waiter":"design","reason":"open-questions"}`
		item := QuietItem{ItemID: "item-1", Exists: true, State: "blocked", WaitingOn: waiting}
		for _, tc := range []struct {
			name       string
			lease      bool
			activityAt time.Time
		}{
			{"active lease", true, now.Add(-10 * time.Hour)},
			{"recent activity", false, now.Add(-30 * time.Minute)},
		} {
			dec := evaluateItemQuietState(item, tc.lease, tc.activityAt, openEp, now, cfg)
			if !dec.QuietActive || dec.QuietReason != QuietReasonActiveFixItem || dec.WakeCause != "" || dec.ShouldEmitWake {
				t.Fatalf("%s: got %+v", tc.name, dec)
			}
		}
	})

	t.Run("blocked on design seat past fix_stall_after without lease wakes linked-item-stalled", func(t *testing.T) {
		waiting := `{"waiter":"design","reason":"open-questions"}`
		item := QuietItem{ItemID: "item-1", Exists: true, State: "blocked", WaitingOn: waiting}
		dec := evaluateItemQuietState(item, false, now.Add(-2*time.Hour), openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "linked-item-stalled" || !dec.ShouldEmitWake || dec.NextWakeCause != "linked-item-stalled" {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("blocked on owner, empty, or non-JSON waiter still wakes linked-item-blocked", func(t *testing.T) {
		for _, waiting := range []string{`{"waiter":"owner","reason":"decision"}`, "", "owner-decision"} {
			item := QuietItem{ItemID: "item-1", Exists: true, State: "blocked", WaitingOn: waiting}
			dec := evaluateItemQuietState(item, true, now.Add(-30*time.Minute), openEp, now, cfg)
			if dec.QuietActive || dec.WakeCause != "linked-item-blocked" || !dec.ShouldEmitWake {
				t.Fatalf("waiting_on %q: got %+v", waiting, dec)
			}
		}
	})

	t.Run("not-started within unqueued_grace does not wake", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "not-started", UpdatedAt: now.Add(-5 * time.Minute)}
		dec := evaluateItemQuietState(item, false, now.Add(-5*time.Minute), openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "" || dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("not-started past unqueued_grace wakes linked-item-not-started", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "not-started", UpdatedAt: now.Add(-10 * time.Minute)}
		dec := evaluateItemQuietState(item, false, now.Add(-10*time.Minute), openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "linked-item-not-started" || !dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("closed wakes linked-item-closed", func(t *testing.T) {
		item := QuietItem{ItemID: "item-1", Exists: true, State: "closed"}
		dec := evaluateItemQuietState(item, false, now, openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "linked-item-closed" || !dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("missing wakes linked-item-missing", func(t *testing.T) {
		item := QuietItem{ItemID: "item-missing", Exists: false}
		dec := evaluateItemQuietState(item, false, time.Time{}, openEp, now, cfg)
		if dec.QuietActive || dec.WakeCause != "linked-item-missing" || dec.ItemState != "missing" || !dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})

	for _, termState := range []string{"landed", "resolved-elsewhere"} {
		t.Run(termState+" with post-landing recurrence wakes", func(t *testing.T) {
			ep := openEp
			ep.PostLandingRecurrence = true
			item := QuietItem{ItemID: "item-1", Exists: true, State: termState}
			dec := evaluateItemQuietState(item, false, now, ep, now, cfg)
			want := "recurred-after-item-" + termState
			if dec.QuietActive || dec.WakeCause != want || !dec.ShouldEmitWake {
				t.Fatalf("got %+v, want WakeCause=%q", dec, want)
			}
		})

		t.Run(termState+" without post-landing recurrence does not wake", func(t *testing.T) {
			item := QuietItem{ItemID: "item-1", Exists: true, State: termState}
			dec := evaluateItemQuietState(item, false, now, openEp, now, cfg)
			if dec.QuietActive || dec.WakeCause != "" || dec.ShouldEmitWake {
				t.Fatalf("got %+v", dec)
			}
		})
	}

	t.Run("one-shot guard suppresses duplicate wake when quiet_wake_cause already set", func(t *testing.T) {
		ep := openEp
		ep.QuietWakeCause = "linked-item-blocked"
		item := QuietItem{ItemID: "item-1", Exists: true, State: "blocked"}
		dec := evaluateItemQuietState(item, false, now, ep, now, cfg)
		if dec.ShouldEmitWake {
			t.Fatalf("expected ShouldEmitWake=false, got %+v", dec)
		}
	})

	t.Run("terminal transition replaces a stale earlier wake cause", func(t *testing.T) {
		for _, termState := range []string{"closed", "landed", "resolved-elsewhere"} {
			ep := openEp
			ep.QuietWakeCause = "linked-item-stalled"
			ep.PostLandingRecurrence = true
			item := QuietItem{ItemID: "item-1", Exists: true, State: termState}
			dec := evaluateItemQuietState(item, false, now, ep, now, cfg)
			want := "linked-item-closed"
			if termState != "closed" {
				want = "recurred-after-item-" + termState
			}
			if dec.WakeCause != want || dec.NextWakeCause != want || !dec.ShouldEmitWake {
				t.Fatalf("%s: got %+v, want cause %q", termState, dec, want)
			}
			// Unchanged cause stays one-shot.
			ep.QuietWakeCause = want
			dec = evaluateItemQuietState(item, false, now, ep, now, cfg)
			if dec.ShouldEmitWake || dec.NextWakeCause != want {
				t.Fatalf("%s: duplicate wake: %+v", termState, dec)
			}
			// Terminal reopen/silence causes for the same terminal state stay one-shot.
			for _, equiv := range []string{"recurred-after-item-" + termState, "silence-item-" + termState} {
				ep.QuietWakeCause = equiv
				dec = evaluateItemQuietState(item, false, now, ep, now, cfg)
				if dec.ShouldEmitWake {
					t.Fatalf("%s: duplicate wake for %q: %+v", termState, equiv, dec)
				}
			}
		}
	})

	t.Run("landed without recurrence clears a stale cause", func(t *testing.T) {
		for _, termState := range []string{"landed", "resolved-elsewhere"} {
			ep := openEp
			ep.QuietWakeCause = "linked-item-stalled"
			item := QuietItem{ItemID: "item-1", Exists: true, State: termState}
			dec := evaluateItemQuietState(item, false, now, ep, now, cfg)
			if dec.NextWakeCause != "" || dec.ShouldEmitWake || dec.ItemState != termState {
				t.Fatalf("%s: got %+v", termState, dec)
			}
		}
	})

	t.Run("resuming active in-queue clears quiet_wake_cause", func(t *testing.T) {
		ep := openEp
		ep.QuietWakeCause = "linked-item-blocked"
		item := QuietItem{ItemID: "item-1", Exists: true, State: "in-queue", UpdatedAt: now}
		dec := evaluateItemQuietState(item, false, now, ep, now, cfg)
		if !dec.QuietActive || dec.NextWakeCause != "" || dec.ShouldEmitWake {
			t.Fatalf("got %+v", dec)
		}
	})
}

func setupQuietTestStore(t *testing.T, clk *time.Time) (*store.Store, Evaluator, Rule) {
	t.Helper()
	register(t, "watch-test.fact")
	s := watchStore(t)

	watchSQL(t, s, `CREATE TABLE IF NOT EXISTS items(
		item_id TEXT PRIMARY KEY,
		state TEXT NOT NULL,
		seat TEXT,
		waiting_on TEXT,
		updated_at INTEGER NOT NULL DEFAULT 0,
		event_seq INTEGER NOT NULL DEFAULT 0
	)`)
	watchSQL(t, s, `CREATE TABLE IF NOT EXISTS lanes(
		lane_id TEXT PRIMARY KEY,
		state TEXT NOT NULL,
		run_id TEXT,
		leased_until INTEGER
	)`)
	watchSQL(t, s, `CREATE TABLE IF NOT EXISTS runs(
		run_id TEXT PRIMARY KEY,
		item_id TEXT NOT NULL,
		lane_id TEXT,
		state TEXT
	)`)

	rule := Rule{
		ID:       "quiet-test-rule",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: 24 * time.Hour},
		Delivery: Delivery{Receiver: "foreground"},
	}
	e := Evaluator{
		Store: s,
		Rules: []Rule{rule},
		Clock: func() time.Time { return *clk },
	}
	return s, e, rule
}

func TestQuietPeriodActiveInQueueAndReopenPause(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()
	s, e, _ := setupQuietTestStore(t, &now)

	// Establish baseline, then open an alert.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	watchFact(t, s, now, `{"subject":"subj-1"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("pending = %+v, err=%v", notices, err)
	}
	alertID := notices[0].AlertID
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// Link to an active in-queue item with a live lease via alert_item_links.
	watchSQL(t, s, `INSERT INTO items(item_id, state, updated_at, event_seq) VALUES('item-fix', 'in-queue', ?, 1)`, now.Add(-5*time.Hour).UnixMilli())
	watchSQL(t, s, `INSERT INTO runs(run_id, item_id, lane_id, state) VALUES('run-1', 'item-fix', 'lane-1', 'running')`)
	watchSQL(t, s, `INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES('lane-1', 'leased', 'run-1', ?)`, now.Add(time.Hour).UnixMilli())
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return LinkAlertItemInTx(tx, alertID, "item-fix", "filed", "whale", "filed fix", now)
	}); err != nil {
		t.Fatal(err)
	}

	// Even past remindAfter (and past 2h because of active lease), UnsettledReminders excludes the episode.
	now = now.Add(3 * time.Hour)
	watchSQL(t, s, `UPDATE lanes SET leased_until = ? WHERE lane_id = 'lane-1'`, now.Add(time.Hour).UnixMilli())
	rem, err := e.UnsettledReminders(ctx, "foreground", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 0 {
		t.Fatalf("expected 0 reminders while linked fix item has active lease, got %+v", rem)
	}

	// Status exposes linked_item_id, linked_item_state, quiet_active, quiet_reason.
	st, err := e.ReadStatusWithOptions(ctx, func(string) (bool, error) { return false, nil }, StatusOptions{OnlyUnsettled: true})
	if err != nil || len(st.Alerts) != 1 {
		t.Fatalf("status = %+v, err=%v", st, err)
	}
	if st.Alerts[0].LinkedItemID != "item-fix" || st.Alerts[0].LinkedItemState != "in-queue" || !st.Alerts[0].QuietActive || st.Alerts[0].QuietReason != QuietReasonActiveFixItem {
		t.Fatalf("unexpected alert status: %+v", st.Alerts[0])
	}

	// Now investigate and settle with fix-fault --item item-fix; new matching event refreshes observation quietly without reopening.
	if err := e.Investigate(ctx, alertID, "whale", "root cause", "observed in test"); err != nil {
		t.Fatal(err)
	}
	if err := e.Settle(ctx, alertID, SettleOptions{By: "whale", Outcome: "fix-fault", ItemID: "item-fix"}); err != nil {
		t.Fatal(err)
	}
	watchFact(t, s, now, `{"subject":"subj-1"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	var state, settlement string
	var obsCount int64
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, observation_count FROM alert_episodes WHERE alert_id = ?`, alertID).
			Scan(&state, &settlement, &obsCount)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "open" || settlement != "settled" || obsCount != 2 {
		t.Fatalf("expected settled episode to refresh quietly (state=open, settlement=settled, obs=2), got state=%s settlement=%s obs=%d", state, settlement, obsCount)
	}
}

func TestQuietRewakeTriggersAndResume(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()
	s, e, _ := setupQuietTestStore(t, &now)

	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	watchFact(t, s, now, `{"subject":"subj-1"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("pending = %+v, err=%v", notices, err)
	}
	alertID := notices[0].AlertID
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	watchSQL(t, s, `INSERT INTO items(item_id, state, updated_at, event_seq) VALUES('item-fix', 'in-queue', ?, 1)`, now.UnixMilli())
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return LinkAlertItemInTx(tx, alertID, "item-fix", "filed", "whale", "filed fix", now)
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Item transitions to blocked -> immediate wake with linked-item-blocked.
	now = now.Add(time.Minute)
	watchSQL(t, s, `UPDATE items SET state='blocked', waiting_on='owner-answer', updated_at=? WHERE item_id='item-fix'`, now.UnixMilli())
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("expected 1 wake notice on blocked, got %+v (err=%v)", notices, err)
	}
	var wakeCause sql.NullString
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT quiet_wake_cause FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&wakeCause)
	}); err != nil {
		t.Fatal(err)
	}
	if wakeCause.String != "linked-item-blocked" {
		t.Fatalf("quiet_wake_cause = %q, want linked-item-blocked", wakeCause.String)
	}
	// Verify watch.alert.reopened event payload.
	var bodyRaw string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT payload FROM events WHERE seq = ?`, notices[0].Seq).Scan(&bodyRaw)
	}); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(bodyRaw), &body); err != nil {
		t.Fatal(err)
	}
	if body["cause"] != "linked-item-blocked" || body["item_id"] != "item-fix" || body["item_state"] != "blocked" {
		t.Fatalf("unexpected reopened payload: %+v", body)
	}
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// Second pass while still blocked does NOT emit another wake.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("expected 0 duplicate wakes while still blocked, got %+v", notices)
	}

	// 2. Resume active in-queue -> clears quiet_wake_cause back to "".
	now = now.Add(time.Minute)
	watchSQL(t, s, `UPDATE items SET state='in-queue', waiting_on=NULL, updated_at=? WHERE item_id='item-fix'`, now.UnixMilli())
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT quiet_wake_cause FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&wakeCause)
	}); err != nil {
		t.Fatal(err)
	}
	if wakeCause.String != "" {
		t.Fatalf("expected quiet_wake_cause cleared on resume, got %q", wakeCause.String)
	}

	// 3. Stall past fix_stall_after (2h) -> wakes with linked-item-stalled.
	now = now.Add(2*time.Hour + time.Minute)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("expected 1 wake notice on stall, got %+v (err=%v)", notices, err)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT quiet_wake_cause FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&wakeCause)
	}); err != nil {
		t.Fatal(err)
	}
	if wakeCause.String != "linked-item-stalled" {
		t.Fatalf("quiet_wake_cause = %q, want linked-item-stalled", wakeCause.String)
	}
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// Resume active in-queue via event activity, then test not-started past unqueued_grace.
	now = now.Add(time.Minute)
	watchSQL(t, s, `UPDATE items SET state='not-started', updated_at=? WHERE item_id='item-fix'`, now.UnixMilli())
	watchSQL(t, s, `UPDATE alert_episodes SET quiet_wake_cause='' WHERE alert_id=?`, alertID)
	// Within 10m grace -> no wake.
	now = now.Add(5 * time.Minute)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("expected 0 wakes within unqueued_grace, got %+v", notices)
	}
	// Past 10m grace -> linked-item-not-started.
	now = now.Add(6 * time.Minute)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("expected 1 wake past unqueued_grace, got %+v", notices)
	}
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// 4. Closed -> linked-item-closed.
	watchSQL(t, s, `UPDATE alert_episodes SET quiet_wake_cause='' WHERE alert_id=?`, alertID)
	watchSQL(t, s, `UPDATE items SET state='closed', updated_at=? WHERE item_id='item-fix'`, now.UnixMilli())
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("expected 1 wake on closed, got %+v", notices)
	}
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// 5. Landed with post-landing observation -> recurred-after-item-landed.
	watchSQL(t, s, `UPDATE alert_episodes SET quiet_wake_cause='' WHERE alert_id=?`, alertID)
	landSeq := notices[0].Seq
	watchSQL(t, s, `UPDATE items SET state='landed', event_seq=?, updated_at=? WHERE item_id='item-fix'`, landSeq, now.UnixMilli())
	watchFact(t, s, now, `{"subject":"subj-1"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("expected 1 wake on post-landing recurrence, got %+v", notices)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT quiet_wake_cause FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&wakeCause)
	}); err != nil {
		t.Fatal(err)
	}
	if wakeCause.String != "recurred-after-item-landed" {
		t.Fatalf("quiet_wake_cause = %q, want recurred-after-item-landed", wakeCause.String)
	}
	if err := e.Shown(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// 6. Missing item -> linked-item-missing.
	watchSQL(t, s, `UPDATE alert_episodes SET quiet_wake_cause='' WHERE alert_id=?`, alertID)
	watchSQL(t, s, `DELETE FROM items WHERE item_id='item-fix'`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 {
		t.Fatalf("expected 1 wake on missing item, got %+v", notices)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT quiet_wake_cause FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&wakeCause)
	}); err != nil {
		t.Fatal(err)
	}
	if wakeCause.String != "linked-item-missing" {
		t.Fatalf("quiet_wake_cause = %q, want linked-item-missing", wakeCause.String)
	}
}

func TestStandaloneStateNeverActivatesItemQuietPeriod(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()
	statePath := filepath.Join(t.TempDir(), "watch.db")
	st, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	rule := Rule{
		ID:       "standalone-rule",
		Scope:    "*",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: 24 * time.Hour},
		Delivery: Delivery{Receiver: "default"},
	}
	src := &memoryObservationSource{}
	e := Evaluator{
		State:  st,
		Source: src,
		Rules:  []Rule{rule},
		Clock:  func() time.Time { return now },
	}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("watch-test.fact", now, map[string]any{"subject": "subj-1"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "default")
	if err != nil || len(notices) != 1 {
		t.Fatalf("pending = %+v, err=%v", notices, err)
	}
	alertID := notices[0].AlertID
	if err := e.Shown(ctx, "default", notices[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "default", notices[0].Seq); err != nil {
		t.Fatal(err)
	}

	// Set tracking_item_id on the standalone episode; because there is no items table,
	// standalone --state mode must never activate item-linked quiet periods.
	if err := st.WriteState(ctx, func(tx StateWriter) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET tracking_item_id='item-1' WHERE alert_id=?`, alertID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(20 * time.Minute)
	rem, err := e.UnsettledReminders(ctx, "default", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(rem) != 1 {
		t.Fatalf("expected 1 reminder in standalone --state mode, got %+v", rem)
	}

	status, err := e.ReadStatusWithOptions(ctx, func(string) (bool, error) { return false, nil }, StatusOptions{OnlyUnsettled: true})
	if err != nil || len(status.Alerts) != 1 {
		t.Fatalf("status = %+v, err=%v", status, err)
	}
	if status.Alerts[0].QuietActive {
		t.Fatalf("expected QuietActive=false in standalone --state mode, got %+v", status.Alerts[0])
	}
}

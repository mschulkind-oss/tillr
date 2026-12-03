package watch

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func seedItemAtHead(t *testing.T, s *store.Store, itemID, state string) int64 {
	t.Helper()
	seedItemsTable(t, s)
	var seq int64
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		res, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES (?, 'item.state-changed', 'item', ?, ?)`,
			time.Now().UTC().UnixMilli(), itemID, `{"state":"`+state+`"}`)
		if err != nil {
			return err
		}
		seq, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT OR REPLACE INTO items(item_id, state, event_seq) VALUES (?, ?, ?)`, itemID, state, seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

func TestSilenceItemLandingStaysQuietUntilPostLandingEvent(t *testing.T) {
	register(t, "item.state-changed")
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	s := watchStore(t)
	seedItemAtHead(t, s, "item-fix", "in-queue")

	r := Rule{
		ID:       "pkg-red",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When: When{
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.step == "fail"`),
			ClearWhen: mustExpr(t, `event.step == "clear"`),
			GroupBy:   "detail.package",
			Threshold: 1,
			Window:    time.Hour,
		},
		Delivery: Delivery{Receiver: "operator-session"},
	}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Open an alert and confirm initial delivery.
	watchFact(t, s, now, `{"step":"fail","detail":{"package":"tools/flaky"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := e.Pending(ctx, "operator-session")
	if err != nil || len(pending) != 1 {
		t.Fatalf("initial pending = %+v, err=%v", pending, err)
	}
	alertID := pending[0].AlertID
	if err := e.Shown(ctx, "operator-session", pending[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "operator-session", pending[0].Seq); err != nil {
		t.Fatal(err)
	}

	// Silence the alert against open fix item item-fix.
	until := "2h"
	sil, err := e.Silence(ctx, SilenceOptions{
		AlertID:  alertID,
		By:       "operator-session",
		ItemID:   "item-fix",
		Reason:   "fixing flaky test",
		Until:    &until,
		Cause:    "race in tools/flaky",
		Evidence: "event seq 2",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Another pre-landing matching event arrives while item-fix is still in flight.
	now = now.Add(2 * time.Minute)
	watchFact(t, s, now, `{"step":"fail","detail":{"package":"tools/flaky"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "operator-session"); err != nil || len(notices) != 0 {
		t.Fatalf("pending while silenced = %+v, err=%v", notices, err)
	}

	// Land item-fix with NO new matching event after landing, then evaluate (c6).
	now = now.Add(5 * time.Minute)
	landSeq := seedItemAtHead(t, s, "item-fix", "landed")
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Silence lifted automatically as item-landed.
	lifted, err := e.ListSilences(ctx, true)
	if err != nil || len(lifted) != 1 || lifted[0].SilenceID != sil.SilenceID || lifted[0].LiftedReason != "item-landed" {
		t.Fatalf("lifted silences = %+v, err=%v", lifted, err)
	}

	// Assert NO notice is delivered and NO watch.alert.reopened event was recorded.
	if notices, err := e.Pending(ctx, "operator-session"); err != nil || len(notices) != 0 {
		t.Fatalf("pending after item landing with no new event = %+v (err=%v), want 0 notices", notices, err)
	}
	var epState, epSettlement, epOutcome, epTrackedItem string
	var epSettledSeq int64
	var reopenEvCount, settledByEvalCount int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT state, settlement_state, COALESCE(outcome,''), COALESCE(tracking_item_id,''), COALESCE(settled_seq,0) FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&epState, &epSettlement, &epOutcome, &epTrackedItem, &epSettledSeq); err != nil {
			return err
		}
		if err := rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened' AND object_id=?`, alertID).Scan(&reopenEvCount); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='watch.alert.settled' AND object_id=? AND json_extract(payload,'$.by')='evaluator' AND json_extract(payload,'$.item_state')='landed'`, alertID).Scan(&settledByEvalCount)
	}); err != nil {
		t.Fatal(err)
	}
	if epState != "open" || epSettlement != "settled" || epOutcome != "silence" || epTrackedItem != "item-fix" || epSettledSeq != landSeq {
		t.Fatalf("episode after landing = state=%q settlement=%q outcome=%q item=%q settled_seq=%d (want open, settled, silence, item-fix, %d)",
			epState, epSettlement, epOutcome, epTrackedItem, epSettledSeq, landSeq)
	}
	if reopenEvCount != 0 || settledByEvalCount != 1 {
		t.Fatalf("events after landing: reopened=%d (want 0), evaluator-settled=%d (want 1)", reopenEvCount, settledByEvalCount)
	}

	// Assert the alert is NOT listed as unsettled and triggers NO unsettled reminder.
	notAttached := func(string) (bool, error) { return false, nil }
	unsettledStatus, err := e.ReadStatusWithOptions(ctx, notAttached, StatusOptions{OnlyUnsettled: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(unsettledStatus.Alerts) != 0 || unsettledStatus.Summary.Unsettled != 0 || unsettledStatus.Summary.Settled != 1 {
		t.Fatalf("status --unsettled after landing = alerts=%+v summary=%+v, want 0 unsettled and 1 settled",
			unsettledStatus.Alerts, unsettledStatus.Summary)
	}
	now = now.Add(30 * time.Minute)
	if reminders, err := e.UnsettledReminders(ctx, "operator-session", 15*time.Minute); err != nil || len(reminders) != 0 {
		t.Fatalf("unsettled reminders after landing = %+v (err=%v), want none", reminders, err)
	}
	// A subsequent evaluation pass with still-in-window pre-landing events remains quiet.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "operator-session"); err != nil || len(notices) != 0 {
		t.Fatalf("second pass pending after landing = %+v (err=%v), want 0", notices, err)
	}

	// Record a matching event AFTER the landing -> alert reopens and wakes its receiver (c7).
	now = now.Add(time.Minute)
	watchFact(t, s, now, `{"step":"fail","detail":{"package":"tools/flaky"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	reopenedNotices, err := e.Pending(ctx, "operator-session")
	if err != nil || len(reopenedNotices) != 1 || reopenedNotices[0].AlertID != alertID {
		t.Fatalf("pending after post-landing matching event = %+v (err=%v), want reopened alert %s", reopenedNotices, err, alertID)
	}
	var reopenCause string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT state, settlement_state, COALESCE(tracking_item_id,''), COALESCE(silence_id,'') FROM alert_episodes WHERE alert_id=?`, alertID).
			Scan(&epState, &epSettlement, &epTrackedItem, &epOutcome); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT json_extract(payload,'$.cause') FROM events WHERE kind='watch.alert.reopened' AND object_id=? ORDER BY seq DESC LIMIT 1`, alertID).
			Scan(&reopenCause)
	}); err != nil {
		t.Fatal(err)
	}
	if epState != "open" || epSettlement != "uninvestigated" || epTrackedItem != "" || epOutcome != "" {
		t.Fatalf("reopened episode = state=%q settlement=%q item=%q silence_id=%q, want open/uninvestigated/empty/empty",
			epState, epSettlement, epTrackedItem, epOutcome)
	}
	if reopenCause != "silence-item-landed" {
		t.Fatalf("reopen cause = %q, want silence-item-landed", reopenCause)
	}
	unsettledAfter, err := e.ReadStatusWithOptions(ctx, notAttached, StatusOptions{OnlyUnsettled: true})
	if err != nil || len(unsettledAfter.Alerts) != 1 || unsettledAfter.Summary.Unsettled != 1 {
		t.Fatalf("unsettled status after post-landing reopen = %+v (err=%v), want 1 unsettled alert", unsettledAfter, err)
	}
}

func TestSilenceClosedItemReopensImmediatelyAndSettleItemLandingAdvancesWatermark(t *testing.T) {
	register(t, "item.state-changed")
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)
	s := watchStore(t)
	seedItemAtHead(t, s, "item-abandoned", "in-queue")
	seedItemAtHead(t, s, "item-fault", "in-queue")

	r := Rule{
		ID:       "pkg-red",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When: When{
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.step == "fail"`),
			GroupBy:   "detail.package",
			Threshold: 1,
			Window:    time.Hour,
		},
		Delivery: Delivery{Receiver: "foreground"},
	}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Silenced alert whose item closes without landing reopens immediately even with no new event.
	watchFact(t, s, now, `{"step":"fail","detail":{"package":"pkg/closed"}}`)
	watchFact(t, s, now, `{"step":"fail","detail":{"package":"pkg/settled"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	initial, err := e.Pending(ctx, "foreground")
	if err != nil || len(initial) != 2 {
		t.Fatalf("initial pending = %+v, err=%v", initial, err)
	}
	var closedAlertID, settledAlertID string
	var maxSeq int64
	for _, n := range initial {
		if n.Seq > maxSeq {
			maxSeq = n.Seq
		}
		if n.Bundle.Subject == "pkg/closed" {
			closedAlertID = n.AlertID
		} else {
			settledAlertID = n.AlertID
		}
	}
	if err := e.Shown(ctx, "foreground", maxSeq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", maxSeq); err != nil {
		t.Fatal(err)
	}

	until := "2h"
	if _, err := e.Silence(ctx, SilenceOptions{
		AlertID: closedAlertID, By: "operator", ItemID: "item-abandoned",
		Reason: "investigating", Until: &until, Cause: "known", Evidence: "seq 1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Settle(ctx, settledAlertID, SettleOptions{
		By: "operator", Outcome: "fix-fault",
		ItemID: "item-fault", LinkKind: "filed", Cause: "defect", Evidence: "seq 2",
	}); err != nil {
		t.Fatal(err)
	}

	// Close item-abandoned and land item-fault with no new matching events.
	now = now.Add(time.Minute)
	seedItemAtHead(t, s, "item-abandoned", "closed")
	faultLandSeq := seedItemAtHead(t, s, "item-fault", "landed")
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	afterLift, err := e.Pending(ctx, "foreground")
	if err != nil || len(afterLift) != 1 || afterLift[0].AlertID != closedAlertID {
		t.Fatalf("pending after close+land = %+v (err=%v), want only closedAlertID %s", afterLift, err, closedAlertID)
	}
	var settledSeq int64
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT settled_seq FROM alert_episodes WHERE alert_id=?`, settledAlertID).Scan(&settledSeq)
	}); err != nil {
		t.Fatal(err)
	}
	if settledSeq != faultLandSeq {
		t.Fatalf("settled_seq on fix-fault episode = %d, want %d", settledSeq, faultLandSeq)
	}

	// Post-landing event on pkg/settled reopens it with recurred-after-item-landed.
	if err := e.Shown(ctx, "foreground", afterLift[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", afterLift[0].Seq); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	watchFact(t, s, now, `{"step":"fail","detail":{"package":"pkg/settled"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	afterRecur, err := e.Pending(ctx, "foreground")
	if err != nil || len(afterRecur) != 1 || afterRecur[0].AlertID != settledAlertID {
		t.Fatalf("pending after post-landing recurrence = %+v (err=%v), want reopened settledAlertID %s", afterRecur, err, settledAlertID)
	}
	var recurCause string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT json_extract(payload,'$.cause') FROM events WHERE kind='watch.alert.reopened' AND object_id=? ORDER BY seq DESC LIMIT 1`, settledAlertID).Scan(&recurCause)
	}); err != nil {
		t.Fatal(err)
	}
	if recurCause != "recurred-after-item-landed" {
		t.Fatalf("recurCause = %q, want recurred-after-item-landed", recurCause)
	}
}

func TestInMemorySourceSilenceItemLandingAndPostLandingReopen(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC)
	items := map[string]map[string]any{
		"item-fix": {"state": "in-queue", "event_seq": int64(1)},
	}
	src := &memoryObservationSource{
		projections: map[string]any{
			"charter": map[string]any{
				"closed":   "closed",
				"finished": []string{"landed"},
			},
			"items": items,
		},
	}
	r := Rule{
		ID:       "src-red",
		Scope:    "*",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When: When{
			Pattern:   PredicateMatch,
			Match:     mustExpr(t, `event.step == "fail"`),
			GroupBy:   "lane_id",
			Threshold: 1,
			Window:    time.Hour,
		},
		Delivery: Delivery{Receiver: "foreground"},
	}
	e := Evaluator{Source: src, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("watch-test.fact", now, map[string]any{"step": "fail", "lane_id": "lane-1"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := e.Pending(ctx, "foreground")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, err=%v", pending, err)
	}
	if err := e.Shown(ctx, "foreground", pending[0].Seq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", pending[0].Seq); err != nil {
		t.Fatal(err)
	}
	until := "1h"
	if _, err := e.Silence(ctx, SilenceOptions{
		AlertID: pending[0].AlertID, By: "operator", ItemID: "item-fix",
		Reason: "fixing", Until: &until, Cause: "known", Evidence: "seq 1",
	}); err != nil {
		t.Fatal(err)
	}

	// Land item-fix with no new matching event -> quiet and not unsettled.
	now = now.Add(time.Minute)
	landEv := src.append("item.state-changed", now, map[string]any{"state": "landed"})
	items["item-fix"] = map[string]any{"state": "landed", "event_seq": landEv}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("source pending after landing = %+v (err=%v), want 0", notices, err)
	}
	st, err := e.ReadStatusWithOptions(ctx, func(string) (bool, error) { return false, nil }, StatusOptions{OnlyUnsettled: true})
	if err != nil || len(st.Alerts) != 0 || st.Summary.Unsettled != 0 || st.Summary.Settled != 1 {
		t.Fatalf("source status --unsettled after landing = %+v (err=%v), want 0 unsettled and 1 settled", st, err)
	}

	// Record matching event after landing -> reopens and wakes receiver.
	now = now.Add(time.Minute)
	src.append("watch-test.fact", now, map[string]any{"step": "fail", "lane_id": "lane-1"})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	reopened, err := e.Pending(ctx, "foreground")
	if err != nil || len(reopened) != 1 || reopened[0].AlertID != pending[0].AlertID {
		t.Fatalf("source pending after post-landing event = %+v (err=%v), want reopened alert", reopened, err)
	}
}

func TestOpenEpisodeResolvesAsRuleChangedWhenRuleDefinitionChanges(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	s := watchStore(t)
	seedSilenceItem(t, s, "item-fix-rule", "in-queue")

	doc := `
[[rule]]
id = "step-slow"
scope = "core"
severity = "warning"
enabled = true

[rule.reads]
events = ["watch-test.fact"]

[rule.when]
pattern = "count_in_window"
match = 'event.step in ["warn", "fatal"]'
fingerprint = ["step"]
group_by = "detail.package"
threshold = 2
window = "1h"

[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[rule.guidance]
summary = "package {{var.package}} slow"
check = ["inspect"]
do = ["tune"]
`
	rules := watchRules(t, doc)
	e := Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// pkg/uninvestigated has 2 "warn" events; pkg/settled has 2 "warn" events and is settled with fix-rule;
	// pkg/narrow has 2 "fatal" + 1 "warn" events and is settled with fix-rule.
	watchFact(t, s, now, `{"step":"warn","detail":{"package":"pkg/uninvestigated"}}`)
	watchFact(t, s, now, `{"step":"warn","detail":{"package":"pkg/uninvestigated"}}`)
	watchFact(t, s, now, `{"step":"warn","detail":{"package":"pkg/settled"}}`)
	watchFact(t, s, now, `{"step":"warn","detail":{"package":"pkg/settled"}}`)
	watchFact(t, s, now, `{"step":"fatal","detail":{"package":"pkg/narrow"}}`)
	watchFact(t, s, now, `{"step":"fatal","detail":{"package":"pkg/narrow"}}`)
	watchFact(t, s, now, `{"step":"warn","detail":{"package":"pkg/narrow"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := e.Pending(ctx, "foreground")
	if err != nil || len(pending) != 3 {
		t.Fatalf("initial pending = %+v, err=%v", pending, err)
	}
	bySubj := map[string]string{}
	var maxSeq int64
	for _, n := range pending {
		bySubj[n.Bundle.Subject] = n.AlertID
		if n.Seq > maxSeq {
			maxSeq = n.Seq
		}
	}
	if err := e.Shown(ctx, "foreground", maxSeq); err != nil {
		t.Fatal(err)
	}
	if err := e.Seen(ctx, "foreground", maxSeq); err != nil {
		t.Fatal(err)
	}

	if err := e.Settle(ctx, bySubj["pkg/settled"], SettleOptions{
		By: "operator", Outcome: "fix-rule",
		ItemID: "item-fix-rule", LinkKind: "filed", Cause: "warn is benign", Evidence: "seq 3-4",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Settle(ctx, bySubj["pkg/narrow"], SettleOptions{
		By: "operator", Outcome: "fix-rule",
		ItemID: "item-fix-rule", LinkKind: "linked", Cause: "narrow rule to fatal", Evidence: "seq 5-7",
	}); err != nil {
		t.Fatal(err)
	}

	// Change the rule via RuleStore.Tune so "warn" events no longer match (c8).
	rs := RuleStore{Store: s, FileRules: rules, Clock: func() time.Time { return now }}
	if err := rs.Tune(ctx, "step-slow", []string{`when.match='event.step == "fatal"'`}, "operator"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Both pkg/uninvestigated and pkg/settled no longer match and resolve with resolved_reason = "rule-changed".
	// Per OQ-AW2, pkg/uninvestigated remains uninvestigated while pkg/settled stays settled.
	for _, tc := range []struct {
		subj       string
		wantSettle string
	}{
		{"pkg/uninvestigated", "uninvestigated"},
		{"pkg/settled", "settled"},
	} {
		id := bySubj[tc.subj]
		var st, reason, settle string
		var evReason string
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			if err := rd.QueryRow(`SELECT state, COALESCE(resolved_reason,''), settlement_state FROM alert_episodes WHERE alert_id=?`, id).
				Scan(&st, &reason, &settle); err != nil {
				return err
			}
			return rd.QueryRow(`SELECT json_extract(payload,'$.reason') FROM events WHERE kind='watch.alert.resolved' AND object_id=? ORDER BY seq DESC LIMIT 1`, id).
				Scan(&evReason)
		}); err != nil {
			t.Fatal(err)
		}
		if st != "resolved" || reason != "rule-changed" || evReason != "rule-changed" || settle != tc.wantSettle {
			t.Fatalf("%s after rule tune: state=%q reason=%q evReason=%q settlement=%q, want resolved/rule-changed/rule-changed/%s",
				tc.subj, st, reason, evReason, settle, tc.wantSettle)
		}
		var transitions []AlertTransition
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			var err error
			transitions, err = readAlertTransitions(rd, id, 1, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		last := transitions[len(transitions)-1]
		if last.StateChange != "resolved" || last.Actor != "evaluator" || last.Detail != "rule-changed" {
			t.Fatalf("%s last transition = %+v, want resolved by evaluator (rule-changed)", tc.subj, last)
		}
	}

	// pkg/narrow still matches its 2 "fatal" events: stays open & settled, observation_count refreshed to 2, and does NOT falsely reopen!
	var narrowState, narrowSettle string
	var narrowCount int64
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, observation_count FROM alert_episodes WHERE alert_id=?`, bySubj["pkg/narrow"]).
			Scan(&narrowState, &narrowSettle, &narrowCount)
	}); err != nil {
		t.Fatal(err)
	}
	if narrowState != "open" || narrowSettle != "settled" || narrowCount != 2 {
		t.Fatalf("pkg/narrow after rule tune = (%q, %q, count=%d), want (open, settled, count=2)",
			narrowState, narrowSettle, narrowCount)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("pending after rule tune = %+v (err=%v), want 0", notices, err)
	}

	// Changing scope on the file rule (after reset) so pkg/narrow goes out of scope also resolves pkg/narrow as rule-changed.
	if err := rs.Reset(ctx, "step-slow", "operator"); err != nil {
		t.Fatal(err)
	}
	e.Rules = watchRules(t, strings.Replace(doc, `scope = "core"`, `scope = "workflow:other"`, 1))
	now = now.Add(time.Minute)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	var narrowReason string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, COALESCE(resolved_reason,'') FROM alert_episodes WHERE alert_id=?`, bySubj["pkg/narrow"]).
			Scan(&narrowState, &narrowReason)
	}); err != nil {
		t.Fatal(err)
	}
	if narrowState != "resolved" || narrowReason != "rule-changed" {
		t.Fatalf("pkg/narrow after scope change = (%q, %q), want (resolved, rule-changed)", narrowState, narrowReason)
	}

	// Standalone SQLiteState and in-memory Source parity for rule-changed resolution.
	src := &memoryObservationSource{projections: map[string]any{}}
	srcDoc := strings.Replace(doc, `scope = "core"`, `scope = "*"`, 1)
	statePath := filepath.Join(t.TempDir(), "watch.db")
	stState, err := OpenSQLiteState(ctx, statePath)
	if err != nil {
		t.Fatal(err)
	}
	defer stState.Close()

	eState := Evaluator{State: stState, Source: src, Rules: watchRules(t, srcDoc), Clock: func() time.Time { return now }}
	eMem := Evaluator{Source: src, Rules: watchRules(t, srcDoc), Clock: func() time.Time { return now }}
	if _, err := eState.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eMem.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("watch-test.fact", now, map[string]any{"step": "warn", "detail": map[string]any{"package": "pkg/a"}})
	src.append("watch-test.fact", now, map[string]any{"step": "warn", "detail": map[string]any{"package": "pkg/a"}})
	if _, err := eState.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eMem.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	tighterSrcDoc := strings.Replace(srcDoc, `threshold = 2`, `threshold = 5`, 1)
	eState.Rules = watchRules(t, tighterSrcDoc)
	eMem.Rules = watchRules(t, tighterSrcDoc)
	if _, err := eState.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := eMem.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	var stateReason string
	if err := stState.ReadState(ctx, func(rd StateReader) error {
		return rd.QueryRow(`SELECT COALESCE(resolved_reason,'') FROM alert_episodes WHERE rule_id='step-slow'`).Scan(&stateReason)
	}); err != nil {
		t.Fatal(err)
	}
	if stateReason != "rule-changed" {
		t.Fatalf("SQLiteState resolved_reason = %q, want rule-changed", stateReason)
	}
	if len(eMem.mem.episodes) != 1 || eMem.mem.episodes[0].state != "resolved" || eMem.mem.episodes[0].resolvedReason.String != "rule-changed" {
		t.Fatalf("memoryState episode = %+v, want resolved with rule-changed", eMem.mem.episodes)
	}
}

package alertroute

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

const testAutoItemEventKind = "watch-test.auto-item-fact"

const testItemAttemptEventKind = "watch-test.item-attempt"
const testAutoItemClearKind = "watch-test.auto-item-clear"

func init() {
	_ = event.Register(testAutoItemEventKind, "watch-test")
	_ = event.Register(testItemAttemptEventKind, "watch-test")
	_ = event.Register(testAutoItemClearKind, "watch-test")
}

func openAutoItemTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), t.TempDir()+"/state.db", true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func mustAutoExpr(t *testing.T, src string) *watch.Expression {
	t.Helper()
	e, err := watch.ParseExpression(src)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func emitAndEvalAutoItem(t *testing.T, s *store.Store, rules []watch.Rule, kind, subject string, now time.Time) string {
	t.Helper()
	ctx := context.Background()
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: "test",
			ObjectID:   &subject,
			Payload:    json.RawMessage(`{"subject":"` + subject + `"}`),
			At:         now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eval.Evaluate(ctx); err != nil {
		t.Fatal(err)
	}
	var alertID string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE subject_key = ? ORDER BY opened_seq DESC LIMIT 1`, subject).Scan(&alertID)
	})
	return alertID
}

func TestRouteAutoItemsDeterministicTemplateAndDedupReuse(t *testing.T) {
	s := openAutoItemTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()

	rules := []watch.Rule{{
		ID:       "det-auto-rule",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    watch.Reads{Events: []string{testAutoItemEventKind, testAutoItemClearKind}},
		When: watch.When{
			Pattern:   watch.PredicateMatch,
			GroupBy:   "subject",
			Threshold: 1,
			Window:    time.Hour,
			ClearWhen: mustAutoExpr(t, `event.kind == "`+testAutoItemClearKind+`"`),
		},
		Guidance: watch.Guidance{Summary: "Deterministic failure on {{subject}}"},
		Delivery: watch.Delivery{
			Remediation: watch.RemediationAutoItem,
			Receiver:    "triage",
			Template: &watch.AutoItemTemplate{
				Title: "Fix {{rule_id}} on {{subject}}",
				Words: "Alert {{alert_id}} fired for {{subject}}: {{summary}}",
			},
		},
	}}

	// Evaluate watch rule: zero items created by tillr-watch (R-AW2).
	alertID := emitAndEvalAutoItem(t, s, rules, testAutoItemEventKind, "subj-1", now)
	if alertID == "" {
		t.Fatal("expected open alert")
	}
	var itemCount int
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&itemCount)
	})
	if itemCount != 0 {
		t.Fatalf("tillr-watch created %d items; want 0", itemCount)
	}

	// RouteAutoItems files one deduplicated item with watch:<rule_id>:<subject_key>.
	res, err := RouteAutoItems(ctx, s, now, AutoItemOptions{Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems: %v", err)
	}
	if len(res.Filed) != 1 || res.Filed[0].AlertID != alertID {
		t.Fatalf("expected 1 filed item for %s, got %+v", alertID, res)
	}
	filedItemID := res.Filed[0].ItemID

	var dedupKey, sst, tState, linkKind, tracked string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT dedup_key FROM request_words WHERE item_id = ?`, filedItemID).Scan(&dedupKey); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT settlement_state, triage_state, item_link_kind, tracking_item_id FROM alert_episodes WHERE alert_id = ?`, alertID).
			Scan(&sst, &tState, &linkKind, &tracked)
	})
	if dedupKey != "watch:det-auto-rule:subj-1" {
		t.Fatalf("dedup_key = %q, want watch:det-auto-rule:subj-1", dedupKey)
	}
	if sst != "investigated" || tState != "settled" || linkKind != "filed" || tracked != filedItemID {
		t.Fatalf("unexpected episode state: sst=%q triage=%q link=%q tracked=%q", sst, tState, linkKind, tracked)
	}

	// Second pass is a no-op.
	res2, err := RouteAutoItems(ctx, s, now.Add(time.Minute), AutoItemOptions{Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems second pass: %v", err)
	}
	if len(res2.Filed) != 0 || len(res2.Linked) != 0 {
		t.Fatalf("expected no-op on second pass, got %+v", res2)
	}

	// Pre-file an open item for subj-reuse with dedup_key = "watch:det-auto-rule:subj-reuse",
	// then open an alert for subj-reuse: RouteAutoItems reuses it and appends evidence.
	now = now.Add(2 * time.Minute)
	var prefiledID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:        []byte("initial words"),
			Title:        "Existing fix item",
			Seat:         item.SeatBuild,
			Workflow:     item.SingleWorkerWorkflow,
			FiledBy:      "operator",
			DedupKey:     "watch:det-auto-rule:subj-reuse",
			IntakeSource: item.IntakeSourceAlertTriage,
			Ordinary:     true,
			Destination:  item.Destination{To: "last"},
			At:           now,
			By:           "operator",
			Via:          "test",
		})
		if err != nil {
			return err
		}
		var p struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			return err
		}
		prefiledID = p.ItemID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reuseAlertID := emitAndEvalAutoItem(t, s, rules, testAutoItemEventKind, "subj-reuse", now)
	res3, err := RouteAutoItems(ctx, s, now, AutoItemOptions{Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems reuse: %v", err)
	}
	if len(res3.Linked) != 1 || res3.Linked[0].AlertID != reuseAlertID || res3.Linked[0].ItemID != prefiledID || len(res3.Filed) != 0 {
		t.Fatalf("expected 1 linked reuse of %s, got %+v", prefiledID, res3)
	}
	var words string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT words FROM request_words WHERE item_id = ?`, prefiledID).Scan(&words)
	})
	if words == "" || !containsAll(words, reuseAlertID, "Deterministic failure on subj-reuse") {
		t.Fatalf("expected appended evidence in request_words.words, got %q", words)
	}
}

func TestRouteAutoItemsLinksConsumerAlertToExistingBlocker(t *testing.T) {
	for _, ruleID := range []string{"drain-item-fifth-attempt", "drain-repeated-refusal"} {
		t.Run(ruleID, func(t *testing.T) {
			s := openAutoItemTestStore(t)
			ctx := context.Background()
			now := time.Unix(1700000000, 0).UTC()
			const subjectID = "item-request-comment-only"
			const blockerID = "item-request-failing-test"

			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				for _, id := range []string{blockerID, subjectID} {
					payload, _ := json.Marshal(map[string]any{
						"item_id": id, "title": id, "state": "in-queue", "blocked_by": []string{},
						"rank": "050", "allowed_paths": []string{}, "seat": "build",
						"criteria": []map[string]string{{"criterion_id": "done", "text": "done", "state": "not-done"}},
					})
					env := record.Envelope{
						RecordVersion: 1, Kind: item.RecordKind, ID: id,
						Producer:  record.Producer{System: "tillr", Utility: "tillr-drain", Version: "1"},
						CreatedAt: now, Payload: payload,
					}
					if _, err := item.ApplyFiledWithSource(ctx, tx, env, "tillr-drain", item.IntakeSourceGenerated); err != nil {
						return err
					}
				}
				_, err := item.SetState(ctx, tx, subjectID, "blocked", now, item.WaitingOn{
					Waiter: "item:" + blockerID,
					Reason: "trunk-already-red: go-check",
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}

			rules := []watch.Rule{{
				ID: ruleID, Scope: "core", Enabled: true, Severity: "warning",
				Reads:    watch.Reads{Events: []string{testItemAttemptEventKind}},
				When:     watch.When{Pattern: watch.PredicateMatch, GroupBy: "subject", Threshold: 1, Window: time.Hour},
				Delivery: watch.Delivery{Remediation: watch.RemediationAutoItem, Receiver: "triage"},
			}}
			alertID := emitAndEvalAutoItem(t, s, rules, testItemAttemptEventKind, subjectID, now)

			res, err := RouteAutoItems(ctx, s, now, AutoItemOptions{ConsumerRepo: true, Rules: rules})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Linked) != 1 || res.Linked[0].AlertID != alertID || res.Linked[0].ItemID != blockerID {
				t.Fatalf("consumer alert was not linked to blocker: %+v", res)
			}
			if len(res.Escalated) != 0 || len(res.Filed) != 0 {
				t.Fatalf("consumer alert was escalated or duplicated instead of linked: %+v", res)
			}

			var tracked string
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT COALESCE(tracking_item_id, '') FROM alert_episodes WHERE alert_id = ?`, alertID).Scan(&tracked)
			}); err != nil {
				t.Fatal(err)
			}
			if tracked != blockerID {
				t.Fatalf("tracking item = %q, want %q", tracked, blockerID)
			}
		})
	}
}

func TestConsumerSlowGateRulesRemainLocallyTriagable(t *testing.T) {
	for _, ruleID := range []string{"fast-gate-run-slow", "fast-gate-median-slow"} {
		rules := []watch.Rule{{ID: ruleID, Scope: "core", Enabled: true}}
		if skipped := ConsumerCoreSkipRules(rules, nil)[ruleID]; skipped {
			t.Fatalf("consumer skip rules treated %s as tillr-only; want a local consumer path", ruleID)
		}
	}
}

func TestRouteAutoItemsSlowCheckSlugReuse(t *testing.T) {
	s := openAutoItemTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()

	// Seed an existing open slow-check-<slug> item from D-TB6.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		payload, _ := json.Marshal(map[string]any{
			"item_id":       "slow-check-go-test-tillr",
			"title":         "Reduce go-test-tillr slowness",
			"state":         "in-queue",
			"blocked_by":    []string{},
			"rank":          "050",
			"allowed_paths": []string{},
			"seat":          "build",
			"criteria":      []map[string]string{{"criterion_id": "reduce-check-slowness", "text": "reduce", "state": "not-done"}},
		})
		env := record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-slow-check-go-test-tillr",
			Producer:      record.Producer{System: "tillr", Utility: "tillr-drain", Version: "1"},
			CreatedAt:     now,
			Payload:       payload,
		}
		_, err := item.ApplyFiledWithSource(ctx, tx, env, "tillr-drain", item.IntakeSourceGenerated)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rules := []watch.Rule{{
		ID:       "fast-gate-run-slow",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    watch.Reads{Events: []string{testAutoItemEventKind}},
		When:     watch.When{Pattern: watch.PredicateMatch, GroupBy: "subject", Threshold: 1, Window: time.Hour},
		Delivery: watch.Delivery{Remediation: watch.RemediationAutoItem, Receiver: "triage"},
	}}
	alertID := emitAndEvalAutoItem(t, s, rules, testAutoItemEventKind, "go-test-tillr", now)
	res, err := RouteAutoItems(ctx, s, now, AutoItemOptions{Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems slow-check: %v", err)
	}
	if len(res.Linked) != 1 || res.Linked[0].ItemID != "slow-check-go-test-tillr" {
		t.Fatalf("expected link to slow-check-go-test-tillr, got %+v", res)
	}
	var note string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COALESCE(note, '') FROM alert_item_links WHERE alert_id = ? AND item_id = 'slow-check-go-test-tillr'`, alertID).Scan(&note)
	})
	if note == "" {
		t.Fatal("expected evidence note in alert_item_links")
	}
}

func TestRouteAutoItemsConsumerRepoPromotesRung2(t *testing.T) {
	s := openAutoItemTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()

	rules := []watch.Rule{{
		ID:       "core-auto-rule",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    watch.Reads{Events: []string{testAutoItemEventKind}},
		When:     watch.When{Pattern: watch.PredicateMatch, GroupBy: "subject", Threshold: 1, Window: time.Hour},
		Delivery: watch.Delivery{
			Remediation: watch.RemediationAutoItem,
			Receiver:    "triage",
			Template: &watch.AutoItemTemplate{
				Title: "Fix core defect",
				Words: "Core defect on {{subject}}",
			},
		},
	}}
	alertID := emitAndEvalAutoItem(t, s, rules, testAutoItemEventKind, "subj-consumer", now)

	res, err := RouteAutoItems(ctx, s, now, AutoItemOptions{ConsumerRepo: true, Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems consumer: %v", err)
	}
	if len(res.Escalated) != 1 || res.Escalated[0] != alertID || len(res.Filed) != 0 {
		t.Fatalf("expected 1 escalated alert and 0 filed items, got %+v", res)
	}

	var itemCount, rung int
	var escTo, actionNeeded string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&itemCount); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT escalation_rung, escalated_to, COALESCE(triage_action_needed, '') FROM alert_episodes WHERE alert_id = ?`, alertID).
			Scan(&rung, &escTo, &actionNeeded)
	})
	if itemCount != 0 {
		t.Fatalf("expected 0 items filed in consumer repo, got %d", itemCount)
	}
	if rung != 2 || escTo != "operator-session" || actionNeeded == "" {
		t.Fatalf("expected rung=2 escalated_to=operator-session with D-OD8 remedy, got rung=%d esc=%q remedy=%q", rung, escTo, actionNeeded)
	}

	// Second pass is idempotent.
	res2, err := RouteAutoItems(ctx, s, now.Add(time.Minute), AutoItemOptions{ConsumerRepo: true, Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems consumer second pass: %v", err)
	}
	if len(res2.Escalated) != 0 {
		t.Fatalf("expected 0 duplicate escalations on second pass, got %+v", res2.Escalated)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !containsStr(s, sub) {
			return false
		}
	}
	return true
}

func containsStr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexStr(s, sub) >= 0)
}

func indexStr(s, sub string) int {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestConsumerRemedyCommandFallbackUsesRealWatchFace(t *testing.T) {
	got := consumerRemedyCommand(watch.EligibleTriageEpisode{AlertID: "alert-1"}, "/tmp/state.db")
	want := "tillr watch status --store /tmp/state.db --unsettled && tillr operator brief --json --store /tmp/state.db"
	if got != want {
		t.Fatalf("consumerRemedyCommand fallback = %q, want %q", got, want)
	}
	if strings.Contains(got, "watch show") {
		t.Fatalf("consumerRemedyCommand must not mention nonexistent 'watch show': %q", got)
	}
}

func TestRouteAutoItemsConsumerRepoDefersConsumerItemRule(t *testing.T) {
	s := openAutoItemTestStore(t)
	ctx := context.Background()
	now := time.Unix(1700000000, 0).UTC()

	rules := []watch.Rule{
		{
			ID:       "core-auto-rule",
			Scope:    "core",
			Enabled:  true,
			Severity: "warning",
			Reads:    watch.Reads{Events: []string{testAutoItemEventKind}},
			When:     watch.When{Pattern: watch.PredicateMatch, GroupBy: "subject", Threshold: 1, Window: time.Hour},
			Delivery: watch.Delivery{
				Remediation: watch.RemediationAutoItem,
				Receiver:    "triage",
				Template:    &watch.AutoItemTemplate{Title: "Fix core defect", Words: "Core defect on {{subject}}"},
			},
		},
		{
			ID:       "drain-item-fifth-attempt",
			Scope:    "core",
			Enabled:  true,
			Severity: "warning",
			Reads:    watch.Reads{Events: []string{testItemAttemptEventKind}},
			When:     watch.When{Pattern: watch.PredicateMatch, GroupBy: "subject", Threshold: 1, Window: time.Hour},
			Delivery: watch.Delivery{Remediation: watch.RemediationAutoItem, Receiver: "triage"},
		},
	}
	coreAlertID := emitAndEvalAutoItem(t, s, rules, testAutoItemEventKind, "subj-core", now)
	itemAlertID := emitAndEvalAutoItem(t, s, rules, testItemAttemptEventKind, "subj-item", now)

	res, err := RouteAutoItems(ctx, s, now, AutoItemOptions{ConsumerRepo: true, Rules: rules})
	if err != nil {
		t.Fatalf("RouteAutoItems consumer: %v", err)
	}
	if len(res.Escalated) != 1 || res.Escalated[0] != coreAlertID {
		t.Fatalf("core tillr-source rule must still escalate under D-OD8, got %+v", res)
	}
	if len(res.Deferred) != 1 || res.Deferred[0] != itemAlertID {
		t.Fatalf("drain-item-fifth-attempt must defer to consumer triage, got %+v", res)
	}

	var rung int
	var escTo string
	_ = s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT escalation_rung, COALESCE(escalated_to, '') FROM alert_episodes WHERE alert_id = ?`, itemAlertID).Scan(&rung, &escTo)
	})
	if rung == 2 || escTo == "operator-session" {
		t.Fatalf("deferred consumer-item alert was promoted: rung=%d escalated_to=%q", rung, escTo)
	}
}

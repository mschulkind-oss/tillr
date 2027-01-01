package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestShippedRuleReceiversMatchAlertTriageDesign(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}

	wantAutoItem := map[string]bool{
		"bridge-outbox-stalled":              true,
		"ci-run-failed":                      true,
		"ci-watch-unavailable":               true,
		"drain-backend-closed":               true,
		"drain-dispatch-declined":            true,
		"drain-ended-work-large":             true,
		"drain-ended-work-saved":             true,
		"drain-fixer-held-new-attempt":       true,
		"drain-heavy-fault":                  true,
		"drain-item-fault":                   true,
		"drain-item-fifth-attempt":           true,
		"drain-judge-unreadable":             true,
		"drain-obstacle-hold":                true,
		"drain-operator-hold":                true,
		"drain-plan-output-unparseable":      true,
		"drain-proved-fixer-gated":           true,
		"drain-repeated-item-conflicts":      true,
		"drain-repeated-refusal":             true,
		"drain-repeated-step-dispatches":     true,
		"drain-repeated-verifier-refusals":   true,
		"drain-resolved-elsewhere-after-run": true,
		"drain-tmp-usage-high":               true,
		"drain-trunk-fixer-proved-queued":    true,
		"fast-gate-run-slow":                 true,
		"fast-gate-median-slow":              true,
		"gate-fail-then-pass":                true,
		"land-repeated-squash-conflicts":     true,
		"land-squash-conflict":               true,
		"operator-hand-action-fault":         true,
		"operator-hand-action-item":          true,
		"read-face-failed":                   true,
		"read-face-median-slow":              true,
		"read-face-sample-slow":              true,
		"condition-probe-failed":             true,
	}
	wantEscalate := map[string]bool{
		"live-check-preexisting-red":      true,
		"live-env-unavailable":            true,
		"drain-loop-fault":                true,
		"drain-loop-no-pass":              true,
		"drain-restart-unanswered":        true,
		"drain-roll-failed":               true,
		"drain-running-without-run":       true,
		"drain-store-busy":                true,
		"drain-sync-refused":              true,
		"drain-unrequested-start":         true,
		"drain-checkpoint-not-restarted":  true,
		"drain-pass-step-slow":            true,
		"drain-invariant-alert":           true,
		"trunk-proof-lag":                 true,
		"trunk-proof-stalled":             true,
		"trunk-proof-never-green":         true,
		"trunk-red-no-repair":             true,
		"drain-landing-reverted":          true,
		"drain-repair-refused":            true,
		"drain-revert-not-possible":       true,
		"drain-same-class-twice":          true,
		"drain-slot-idle":                 true,
		"drain-trunk-core-worktree":       true,
		"drain-trunk-fixer-filed":         true,
		"gate-drain-stalls":               true,
		"gate-repeated-stall":             true,
		"gate-verdict-overdue":            true,
		"drain-installed-gate-fault":      true,
		"drain-base-replay-overlap":       true,
		"drain-base-replay-slow":          true,
		"drain-lane-kept":                 true,
		"drain-lane-refused":              true,
		"drain-lane-children-live":        true,
		"drain-process-cpu-high":          true,
		"drain-run-scratch-process-live":  true,
		"drain-cgroup-pids-high":          true,
		"drain-worktree-budget-overshoot": true,
		"run-adapter-fault":               true,
		"run-model-timeout":               true,
		"run-reprompted":                  true,
		"run-ending-call-failed":          true,
		"drain-settled-decision-conflict": true,
		"drain-conflict-whale":            true,
		"loop-cycle-unverified":           true,
		"loop-brief-ready":                true,
		"condition-unprobed-open":         true,
		"drain-cutoff-stalled":            true,
		"drain-access-obstacle-hold":      true,
		"whale-escalation":                true,
		"drain-conflict-hotspot":          true,
		"drain-dirty-lane-sentinel":       true,
		"drain-perf-pressure":             true,
		"drain-post-gate-bounce":          true,
		"drain-regenerator-conflict-hotspot": true,
		"drain-starved-below-min-lanes":   true,
	}

	seen := map[string]bool{}
	var autoCount, escCount int
	for _, r := range rules {
		seen[r.ID] = true
		switch {
		case wantAutoItem[r.ID]:
			autoCount++
			if r.Delivery.Remediation != watch.RemediationAutoItem || r.Delivery.Receiver != "triage" {
				t.Errorf("rule %s: remediation=%q receiver=%q, want auto-item/triage", r.ID, r.Delivery.Remediation, r.Delivery.Receiver)
			}
		case wantEscalate[r.ID]:
			escCount++
			if r.Delivery.Remediation != watch.RemediationEscalate || r.Delivery.Receiver != "operator-session" {
				t.Errorf("rule %s: remediation=%q receiver=%q, want escalate/operator-session", r.ID, r.Delivery.Remediation, r.Delivery.Receiver)
			}
		default:
			t.Errorf("unexpected shipped rule %s (remediation=%q receiver=%q)", r.ID, r.Delivery.Remediation, r.Delivery.Receiver)
		}
	}
	if autoCount != 34 || escCount != 55 || len(rules) != 89 {
		t.Errorf("counts: total=%d auto-item=%d escalate=%d, want 89 (34 auto-item, 55 escalate)", len(rules), autoCount, escCount)
	}
	for id := range wantAutoItem {
		if !seen[id] {
			t.Errorf("auto-item rule %s missing from tools/tillr-watch/rules", id)
		}
	}
	for id := range wantEscalate {
		if !seen[id] {
			t.Errorf("escalate rule %s missing from tools/tillr-watch/rules", id)
		}
	}

	root := filepath.Clean(filepath.Join("..", ".."))
	policies, err := filepath.Glob(filepath.Join(root, "config", "tillr", "backend-policy*.json"))
	if err != nil || len(policies) == 0 {
		t.Fatalf("glob policies: %v (len=%d)", err, len(policies))
	}
	slices.Sort(policies)
	args := []string{"lint", root}
	for _, p := range policies {
		args = append(args, "--policy", p)
	}
	var out, stderr bytes.Buffer
	if code := run(t.Context(), args, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("tillr watch lint failed: code=%d stdout=%q stderr=%q", code, out.String(), stderr.String())
	}
}

func TestOperatorSessionWakeSurfaceWithCutoverShippedRules(t *testing.T) {
	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	pick := func(ids ...string) []watch.Rule {
		var out []watch.Rule
		for _, id := range ids {
			idx := slices.IndexFunc(allRules, func(r watch.Rule) bool { return r.ID == id })
			if idx < 0 {
				t.Fatalf("missing shipped rule %s", id)
			}
			out = append(out, allRules[idx])
		}
		return out
	}
	rules := pick("drain-dispatch-declined", "drain-loop-fault")

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	// A live triage receiver holds its lease, so triage-routed alerts have a taker.
	lease, err := watch.AcquireReceiverLease(s.Path(), "triage")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lease.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	appendDeclined := func(itemID string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"item_id": itemID, "reason": "dirty worktree"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: "drain.dispatch-declined", ObjectType: "item", ObjectID: &itemID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. A newly opened triage rule wakes tillr-triage and stays quiet for operator-session.
	appendDeclined("item-declined-1")
	appendDeclined("item-declined-1")
	appendDeclined("item-declined-1")
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	triageNotices, err := e.Pending(ctx, "tillr-triage")
	if err != nil || len(triageNotices) != 1 || triageNotices[0].Bundle.RuleID != "drain-dispatch-declined" {
		t.Fatalf("want 1 drain-dispatch-declined notice for tillr-triage, got %+v (err=%v)", triageNotices, err)
	}
	if opNotices, err := e.Pending(ctx, "operator-session"); err != nil || len(opNotices) != 0 {
		t.Fatalf("untriaged triage alert must not wake operator-session: %+v (err=%v)", opNotices, err)
	}

	// 2. Settling the triage episode keeps operator-session quiet.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-fix-declined', 'fix dispatch declined', 'in-queue', ?, 0)`, now.UnixMilli())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	settledID := triageNotices[0].AlertID
	if err := e.ClaimTriage(ctx, settledID, "run-triage-1"); err != nil {
		t.Fatal(err)
	}
	if err := e.RecordTriage(ctx, settledID, watch.RecordTriageOptions{
		RunID:       "run-triage-1",
		Outcome:     "filed",
		OutcomeKind: "fix-fault",
		ItemID:      "item-fix-declined",
		Finding:     "lane worktree had leftover untracked file",
	}); err != nil {
		t.Fatal(err)
	}
	if opNotices, err := e.Pending(ctx, "operator-session"); err != nil || len(opNotices) != 0 {
		t.Fatalf("settled triage alert must not wake operator-session: %+v (err=%v)", opNotices, err)
	}

	// 3. Reopening and escalating a triage episode wakes operator-session with the triage header attached.
	now = now.Add(time.Minute)
	appendDeclined("item-declined-2")
	appendDeclined("item-declined-2")
	appendDeclined("item-declined-2")
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	triageNotices, err = e.Pending(ctx, "tillr-triage")
	if err != nil || len(triageNotices) != 1 || triageNotices[0].Bundle.RuleID != "drain-dispatch-declined" {
		t.Fatalf("want 1 reopened drain-dispatch-declined triage notice, got %+v (err=%v)", triageNotices, err)
	}
	escalatedID := triageNotices[0].AlertID
	if err := e.ClaimTriage(ctx, escalatedID, "run-triage-2"); err != nil {
		t.Fatal(err)
	}
	if err := e.RecordTriage(ctx, escalatedID, watch.RecordTriageOptions{
		RunID:        "run-triage-2",
		Outcome:      "escalated",
		EscalateTo:   "operator-session",
		Finding:      "external process holds SQLite write lock",
		ActionNeeded: "inspect lsof on .tillr/state.db",
	}); err != nil {
		t.Fatal(err)
	}
	opNotices, err := e.Pending(ctx, "operator-session")
	if err != nil || len(opNotices) != 1 || opNotices[0].AlertID != escalatedID || opNotices[0].Bundle.Triage == nil {
		t.Fatalf("expected escalated alert with triage header for operator-session, got %+v (err=%v)", opNotices, err)
	}

	// 4. Loop-liveness alert wakes operator-session directly and never routes to tillr-triage.
	now = now.Add(time.Minute)
	faultBody, err := json.Marshal(map[string]any{"stop": "fault", "detail": "store corrupted"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "drain.loop-ended", At: now, Payload: faultBody})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if triageAfterLoop, err := e.Pending(ctx, "tillr-triage"); err != nil || len(triageAfterLoop) != 0 {
		t.Fatalf("loop-liveness alert must not route to tillr-triage: %+v (err=%v)", triageAfterLoop, err)
	}
	opAfterLoop, err := e.Pending(ctx, "operator-session")
	if err != nil || len(opAfterLoop) != 2 {
		t.Fatalf("expected escalated + loop-liveness notices for operator-session, got %+v (err=%v)", opAfterLoop, err)
	}
	if opAfterLoop[1].Bundle.RuleID != "drain-loop-fault" {
		t.Fatalf("expected second operator-session notice to be drain-loop-fault, got %+v", opAfterLoop[1])
	}
}

func TestDrainSettledDecisionConflictRule(t *testing.T) {
	allRules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(allRules, func(r watch.Rule) bool { return r.ID == "drain-settled-decision-conflict" })
	if idx < 0 {
		t.Fatal("missing drain-settled-decision-conflict rule")
	}
	rule := allRules[idx]
	if rule.Delivery.Remediation != watch.RemediationEscalate || rule.Delivery.Receiver != "operator-session" {
		t.Fatalf("remediation=%q receiver=%q, want escalate/operator-session", rule.Delivery.Remediation, rule.Delivery.Receiver)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: []watch.Rule{rule}, Clock: func() time.Time { return now }}
	appendEvent := func(kind, itemID string, payload any) {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &itemID, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at, event_seq) VALUES ('item-sdc-1', 'Test', 'blocked', 1, 0), ('item-sdc-2', 'Test 2', 'blocked', 1, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Raised or empty cited_decisions must not fire.
	appendEvent("item.conflict", "item-sdc-1", map[string]any{
		"conflict_id": "conf-0",
		"item_id":     "item-sdc-1",
		"run_id":      "run-0",
		"status":      "owner",
	})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("empty cited_decisions should not fire: %+v (err=%v)", notices, err)
	}

	// First settled-decision conflict fires immediately on foreground.
	now = now.Add(time.Minute)
	appendEvent("item.conflict", "item-sdc-1", map[string]any{
		"conflict_id":        "conf-1",
		"item_id":            "item-sdc-1",
		"run_id":             "run-1",
		"status":             "owner",
		"mover":              "operator",
		"filed_by":           "operator",
		"cited_decision_ids": []string{"D-OD3", "R-OD1"},
		"cited_decisions": []map[string]any{
			{"id": "D-OD3", "authority": "designer", "source": "docs/design/operator-decisions-inside-tillr.md#decision-ledger", "summary": "Route definition to design"},
			{"id": "R-OD1", "authority": "owner", "source": "docs/design/operator-decisions-inside-tillr.md#1-the-ruling", "summary": "Escalate inside tillr"},
		},
	})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "operator-session")
	if err != nil || len(notices) != 1 {
		t.Fatalf("want 1 foreground notice on first settled-decision conflict, got %+v (err=%v)", notices, err)
	}
	if !strings.Contains(notices[0].Bundle.Guidance.Summary, "operator") || !strings.Contains(notices[0].Bundle.Guidance.Summary, "D-OD3") {
		t.Fatalf("unexpected summary: %q", notices[0].Bundle.Guidance.Summary)
	}

	// Retry closes the conflict and clears the alert.
	now = now.Add(time.Minute)
	appendEvent("item.conflict", "item-sdc-1", map[string]any{
		"conflict_id": "conf-1",
		"item_id":     "item-sdc-1",
		"run_id":      "run-1",
		"status":      "closed",
	})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("retry close should clear alert, got %+v (err=%v)", notices, err)
	}

	// Second item fires, then clears when item closes.
	now = now.Add(time.Minute)
	appendEvent("item.conflict", "item-sdc-2", map[string]any{
		"conflict_id":        "conf-2",
		"item_id":            "item-sdc-2",
		"run_id":             "run-2",
		"status":             "owner",
		"mover":              "owner",
		"filed_by":           "owner",
		"cited_decision_ids": []string{"R-OD1"},
		"cited_decisions":    []map[string]any{{"id": "R-OD1", "authority": "owner", "source": "docs/design/operator-decisions-inside-tillr.md#1-the-ruling", "summary": "Escalate inside tillr"}},
	})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "operator-session"); err != nil || len(notices) != 1 {
		t.Fatalf("want 1 foreground notice for item-sdc-2, got %+v (err=%v)", notices, err)
	}
	now = now.Add(time.Minute)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-sdc-2'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendEvent("item.conflict", "item-sdc-2", map[string]any{
		"conflict_id": "conf-2",
		"item_id":     "item-sdc-2",
		"run_id":      "run-2",
		"status":      "closed",
	})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if notices, err := e.Pending(ctx, "foreground"); err != nil || len(notices) != 0 {
		t.Fatalf("closed item should clear alert, got %+v (err=%v)", notices, err)
	}
}

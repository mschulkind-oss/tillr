package watch

import (
	"context"
	"strings"
	"testing"
	"time"
)

func triageRoutedRule() Rule {
	return Rule{
		ID:       "rule-triage-only",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.triage"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour},
		Guidance: Guidance{Summary: "triage alert", Check: []string{"c"}, Do: []string{"d"}},
		Delivery: Delivery{Receiver: "triage"},
	}
}

func pendingRuleIDs(t *testing.T, e Evaluator, owner string) []string {
	t.Helper()
	notices, err := e.Pending(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range notices {
		ids = append(ids, n.Bundle.RuleID)
	}
	return ids
}

func nextTakers(t *testing.T, e Evaluator) []string {
	t.Helper()
	st, err := e.ReadStatusWithOptions(context.Background(), func(string) (bool, error) { return false, nil }, StatusOptions{OnlyUnsettled: true})
	if err != nil {
		t.Fatal(err)
	}
	var takers []string
	for _, a := range st.Alerts {
		takers = append(takers, a.NextTaker)
	}
	return takers
}

// A triage-routed alert with no live triage receiver (the policy names no
// triage seat, or no loop is running) reaches the operator watcher in the pass
// that opens it, and status names the operator as the next taker.
func TestTriageRoutedAlertReachesOperatorWhenNoTriageReceiver(t *testing.T) {
	register(t, "watch-test.triage")
	now := time.Unix(1700000000, 0)
	s := watchStore(t)
	e := Evaluator{Store: s, Rules: []Rule{triageRoutedRule()}, Clock: func() time.Time { return now }}
	evaluateLifecycle(t, &e)
	watchFactKind(t, s, now, "watch-test.triage", `{}`)
	evaluateLifecycle(t, &e)

	for _, owner := range []string{"operator-session", "foreground"} {
		if got := pendingRuleIDs(t, e, owner); len(got) != 1 || got[0] != "rule-triage-only" {
			t.Fatalf("%s pending = %v, want the triage-routed alert", owner, got)
		}
	}
	if got := nextTakers(t, e); len(got) != 1 || got[0] != "operator-session" {
		t.Fatalf("next takers = %v, want [operator-session]", got)
	}
}

// With a live triage receiver holding the lease, and then a run claiming the
// episode, the operator is not woken until the run escalates; a lease that
// drops (the loop dies) hands an unclaimed alert to the operator again.
func TestTriageReceiverKeepsFirstClaimUntilEscalation(t *testing.T) {
	register(t, "watch-test.triage")
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	s := watchStore(t)
	e := Evaluator{Store: s, Rules: []Rule{triageRoutedRule()}, Clock: func() time.Time { return now }}
	lease, err := AcquireReceiverLease(s.Path(), "triage")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	evaluateLifecycle(t, &e)
	watchFactKind(t, s, now, "watch-test.triage", `{}`)
	evaluateLifecycle(t, &e)

	if got := pendingRuleIDs(t, e, "operator-session"); len(got) != 0 {
		t.Fatalf("operator pending with a live triage receiver = %v, want none", got)
	}
	if got := nextTakers(t, e); len(got) != 1 || got[0] != "triage" {
		t.Fatalf("next takers = %v, want [triage]", got)
	}

	var alertID string
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes`, &alertID)
	if err := e.ClaimTriage(ctx, alertID, "run-1"); err != nil {
		t.Fatal(err)
	}
	if got := pendingRuleIDs(t, e, "operator-session"); len(got) != 0 {
		t.Fatalf("operator pending while a run holds the claim = %v, want none", got)
	}
	if got := nextTakers(t, e); len(got) != 1 || got[0] != "triage" {
		t.Fatalf("next takers while claimed = %v, want [triage]", got)
	}

	if err := e.RecordTriageFailure(ctx, alertID, TriageFailureOptions{RunID: "run-1", Finding: "adapter failed", ActionNeeded: "look"}); err != nil {
		t.Fatal(err)
	}
	if got := pendingRuleIDs(t, e, "operator-session"); len(got) != 1 {
		t.Fatalf("operator pending after escalation = %v, want the escalated alert", got)
	}
	if got := nextTakers(t, e); len(got) != 1 || got[0] != "operator-session" {
		t.Fatalf("next takers after escalation = %v, want [operator-session]", got)
	}
}

func TestReceiverLeaseIsHeldUntilClosed(t *testing.T) {
	path := t.TempDir() + "/store.db"
	if IsReceiverLeaseHeld(path, "triage") {
		t.Fatal("lease held before acquire")
	}
	lease, err := AcquireReceiverLease(path, "triage")
	if err != nil {
		t.Fatal(err)
	}
	if !IsReceiverLeaseHeld(path, "triage") || !IsReceiverLeaseHeld(path, "triage") {
		t.Fatal("lease not held after acquire (a probe must not drop it)")
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	if IsReceiverLeaseHeld(path, "triage") {
		t.Fatal("lease still held after Close")
	}
}

func TestMemorySourceTriageFallbackAndNextTaker(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	src := &memoryObservationSource{}
	r := triageRoutedRule()
	r.Scope = ""
	r.Reads = Reads{Events: []string{"src.triage"}}
	r.When.Match = mustExpr(t, `event.kind == "src.triage"`)
	e := Evaluator{Source: src, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	src.append("src.triage", now, map[string]any{})
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pendingRuleIDs(t, e, "operator-session"); len(got) != 1 {
		t.Fatalf("memory operator pending with no receiver = %v, want the alert", got)
	}
	e.SetReceiverAccepting("triage", true)
	if got := pendingRuleIDs(t, e, "operator-session"); len(got) != 0 {
		t.Fatalf("memory operator pending with a receiver = %v, want none", got)
	}
	st, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Alerts) != 1 || !strings.Contains(st.Alerts[0].NextTaker, "triage") {
		t.Fatalf("memory status alerts = %+v, want next taker triage", st.Alerts)
	}
}

// Concurrent probes must not read each other as a lease holder.
func TestReceiverLeaseProbesDoNotCollide(t *testing.T) {
	path := t.TempDir() + "/store.db"
	lease, err := AcquireReceiverLease(path, "triage")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	probe := func(want bool) {
		done := make(chan int, 2)
		for g := 0; g < 2; g++ {
			go func() {
				wrong := 0
				for i := 0; i < 3000; i++ {
					if IsReceiverLeaseHeld(path, "triage") != want {
						wrong++
					}
				}
				done <- wrong
			}()
		}
		if w := <-done + <-done; w != 0 {
			t.Fatalf("%d probes wrong, want held=%v", w, want)
		}
	}
	probe(false)
	held, err := AcquireReceiverLease(path, "triage")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	probe(true)
}

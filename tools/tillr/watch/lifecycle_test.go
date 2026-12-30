package watch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchFingerprintSchema(t *testing.T) {
	register(t, "test.watch")
	for _, value := range []string{`[]`, `['event.step']`, `['detail..check']`, `[42]`} {
		doc := strings.Replace(validRule, "[rule.when]\n", "[rule.when]\nfingerprint = "+value+"\n", 1)
		if _, err := LoadRuleDocument("test.toml", []byte(doc)); err == nil || !strings.Contains(err.Error(), "when.fingerprint") {
			t.Errorf("fingerprint %s: want a fingerprint refusal, got %v", value, err)
		}
	}
}

func TestWatchFingerprintEncodingAndSource(t *testing.T) {
	for _, pattern := range []string{PredicateMatch, CountInWindow, ConsecutiveCount, AlternatingPair, DurationWithoutEvent} {
		t.Run(pattern, func(t *testing.T) {
			s := watchStore(t)
			now := time.Unix(1700000000, 0)
			w := When{Pattern: pattern, GroupBy: "global", Field: "step", Pairs: [][2]string{{"a", "b"}}, Threshold: 1, Window: time.Hour, ThresholdDuration: time.Second, Fingerprint: []string{"missing", "detail.check", "step", "empty", "number", "bool", "list", "obj", "null"}}
			expr, _ := ParseExpression(`event.step == "b"`)
			if pattern == DurationWithoutEvent {
				w.After = expr
			} else if pattern != AlternatingPair {
				w.Match = expr
				if pattern != PredicateMatch {
					w.Reset, _ = ParseExpression(`event.step == "reset"`)
				}
			}
			r := Rule{ID: "rule", Scope: "core", Enabled: true, Severity: "warning", Reads: Reads{Events: []string{"watch-test.fact"}}, When: w}
			e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
			evaluateLifecycle(t, &e)
			watchFact(t, s, now.Add(-time.Minute), `{"step":"a"}`)
			watchFact(t, s, now.Add(-time.Second), `{"step":"b","detail":{"check":"λ"},"empty":"","number":42,"bool":true,"list":[],"obj":{},"null":null}`)
			if pattern != DurationWithoutEvent {
				// An equal observation is not counted for alternation; event patterns that
				// use match must likewise take the most recent *counted* fact.
				body := `{"step":"noise"}`
				if pattern == AlternatingPair {
					body = `{"step":"b","detail":{"check":"other"}}`
				}
				watchFact(t, s, now, body)
			}
			evaluateLifecycle(t, &e)
			// 0 for missing; tagged two-byte UTF-8 string, one-byte string, empty
			// string; tagged numeric scalar 42e0; tagged bool true; then one zero
			// for each of the three remaining nonstrings (list, obj, null).
			encoded := []byte("\x00\x01\x00\x00\x00\x00\x00\x00\x00\x02λ\x01\x00\x00\x00\x00\x00\x00\x00\x01b\x01\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x00\x00\x00\x00\x00\x00\x0442e0\x03\x01\x00\x00\x00")
			var got string
			lifecycleRead(t, s, `SELECT condition_fingerprint FROM alert_episodes`, &got)
			if want := fmt.Sprintf("%x", sha256.Sum256(encoded)); got != want {
				t.Fatalf("fingerprint = %q, want %q", got, want)
			}
		})
	}
}

func evaluateLifecycle(t *testing.T, e *Evaluator) {
	t.Helper()
	if _, err := e.EvaluateRules(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func lifecycleRead(t *testing.T, s *store.Store, query string, dest ...any) {
	t.Helper()
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error { return rd.QueryRow(query).Scan(dest...) }); err != nil {
		t.Fatal(err)
	}
}

func TestWatchEpisodeTimeSilenceAndClearing(t *testing.T) {
	for _, mode := range []string{"still-firing", "cleared", "cleared-and-firing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			now := time.Unix(1700000000, 0)
			s := watchStore(t)
			clear, err := ParseExpression(`event.step == "clear"`)
			if err != nil {
				t.Fatal(err)
			}
			r := Rule{ID: "rule", Scope: "core", Enabled: true, Severity: "warning", Reads: Reads{Events: []string{"watch-test.fact"}}, When: When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour, ClearWhen: clear, Fingerprint: []string{"step"}}, Delivery: Delivery{Receiver: "foreground"}}
			e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
			evaluateLifecycle(t, &e)
			watchFact(t, s, now, `{"step":"build"}`)
			pending := func() []Notice {
				t.Helper()
				n, err := e.Pending(ctx, "foreground")
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			evaluateLifecycle(t, &e)
			first := pending()
			if len(first) != 1 {
				t.Fatalf("first delivery: %v", first)
			}
			id := first[0].AlertID
			until := "10s"
			if _, err := e.Silence(ctx, SilenceOptions{
				AlertID:  id,
				By:       "operator",
				ItemID:   "item-1",
				Reason:   "waiting",
				Until:    &until,
				Cause:    "known cause",
				Evidence: "log seq",
			}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(9 * time.Second)
			watchFact(t, s, now, `{"step":"smoke"}`)
			evaluateLifecycle(t, &e)
			if got := pending(); len(got) != 0 {
				t.Fatalf("time silence reopened early: %v", got)
			}
			if mode != "still-firing" {
				watchFact(t, s, now, `{"step":"clear"}`)
			}
			if mode == "cleared-and-firing" {
				watchFact(t, s, now, `{"step":"build"}`)
			}
			now = now.Add(time.Second)
			evaluateLifecycle(t, &e)
			got := pending() // The old opening was never confirmed.
			switch mode {
			case "still-firing":
				if len(got) != 1 || got[0].AlertID != id || got[0].Seq <= first[0].Seq {
					t.Fatalf("latest delivery: %v (first %v)", got, first)
				}
				var cause string
				lifecycleRead(t, s, `SELECT json_extract(payload,'$.cause') FROM events WHERE kind='watch.alert.reopened'`, &cause)
				if cause != "silence-expired" {
					t.Fatalf("reopen cause = %s", cause)
				}
			case "cleared", "cleared-and-firing":
				if mode == "cleared" && len(got) != 0 || mode == "cleared-and-firing" && (len(got) != 1 || got[0].AlertID == id) {
					t.Fatalf("delivery after clearing: %v", got)
				}
				var state, reason string
				var reopened int
				lifecycleRead(t, s, `SELECT state,resolved_reason FROM alert_episodes WHERE episode_num=1`, &state, &reason)
				lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened'`, &reopened)
				if state != "resolved" || reason != "condition-cleared" || reopened != 0 {
					t.Fatalf("cleared state=%s reason=%s reopen events=%d", state, reason, reopened)
				}
			}
		})
	}
}

func TestWatchEpisodeFractionalSilenceDeadline(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1700000000, 0).UTC()
	s := watchStore(t)
	r := Rule{ID: "rule", Scope: "core", Enabled: true, Severity: "warning", Reads: Reads{Events: []string{"watch-test.fact"}}, When: When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour}, Delivery: Delivery{Receiver: "foreground"}}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	evaluateLifecycle(t, &e)
	watchFact(t, s, now, `{}`)
	evaluateLifecycle(t, &e)
	var id string
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes`, &id)
	deadline := now.Add(time.Second + 900*time.Microsecond)
	until := deadline.Format(time.RFC3339Nano)
	if _, err := e.Silence(ctx, SilenceOptions{
		AlertID:  id,
		By:       "operator",
		ItemID:   "item-1",
		Reason:   "waiting",
		Until:    &until,
		Cause:    "known cause",
		Evidence: "log seq",
	}); err != nil {
		t.Fatal(err)
	}
	var state string
	var count int
	now = deadline.Add(-time.Nanosecond)
	evaluateLifecycle(t, &e)
	lifecycleRead(t, s, `SELECT state FROM alert_episodes`, &state)
	lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened'`, &count)
	if state != "silenced" || count != 0 {
		t.Fatalf("before deadline: state=%s, reopen events=%d", state, count)
	}
	// The deadline column has millisecond resolution; reopen at the first
	// representable instant at or after the requested time.
	now = deadline.Add(100 * time.Microsecond)
	evaluateLifecycle(t, &e)
	lifecycleRead(t, s, `SELECT state FROM alert_episodes`, &state)
	lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened'`, &count)
	if state != "open" || count != 1 {
		t.Fatalf("after deadline: state=%s, reopen events=%d", state, count)
	}
}

func TestWatchEpisodeManualResolveSequence(t *testing.T) {
	for _, lag := range []bool{false, true} {
		t.Run(fmt.Sprintf("lag=%t", lag), func(t *testing.T) {
			ctx := context.Background()
			now := time.Unix(1700000000, 0)
			s := watchStore(t)
			r := Rule{ID: "rule", Scope: "core", Enabled: true, Severity: "warning", Reads: Reads{Events: []string{"watch-test.fact"}}, When: When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour}, Delivery: Delivery{Receiver: "foreground"}}
			e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
			if lag {
				root, _, _ := forkedRepo(t, now)
				e.Root = root
				e.Rules[0].Reads = Reads{Projections: []string{"git_refs:" + leaderRef + "," + followerRef}}
				e.Rules[0].When = When{Pattern: LagBehind, GroupBy: "global", Leader: leaderRef, Follower: followerRef, ThresholdCommits: 1}
			} else {
				evaluateLifecycle(t, &e)
			}
			factSeq := watchFact(t, s, now, `{}`)
			evaluateLifecycle(t, &e)
			notices, err := e.Pending(ctx, "foreground")
			if err != nil || len(notices) != 1 {
				t.Fatalf("pending: %v %v", notices, err)
			}
			head := notices[0].Seq
			if err := e.Settle(ctx, notices[0].AlertID, SettleOptions{
				By: "operator", Outcome: "fix-fault", ItemID: "item-1",
				Cause: "investigated", Evidence: "checked logs",
			}); err != nil {
				t.Fatal(err)
			}
			var settledSeq int64
			lifecycleRead(t, s, `SELECT settled_seq FROM alert_episodes`, &settledSeq)
			wantMinSeq := factSeq
			if lag {
				wantMinSeq = head
			}
			if settledSeq < wantMinSeq {
				t.Fatalf("settled_seq = %d, want >= %d", settledSeq, wantMinSeq)
			}
			evaluateLifecycle(t, &e)
			if !lag {
				var st string
				lifecycleRead(t, s, `SELECT state FROM alert_episodes`, &st)
				if st != "open" {
					t.Fatalf("settle should keep same window quiet without reopening: state=%q", st)
				}
				head = watchFact(t, s, now, `{}`)
				evaluateLifecycle(t, &e)
				var reopenEvCount int
				lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened'`, &reopenEvCount)
				if reopenEvCount != 1 {
					t.Fatalf("expected 1 reopen event after new fact past settled_seq, got %d", reopenEvCount)
				}
			} else {
				evaluateLifecycle(t, &e)
				var reopenEvCount int
				lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened'`, &reopenEvCount)
				if reopenEvCount != 0 {
					t.Fatalf("lag rule should not reopen on same lag pair after settle, got %d", reopenEvCount)
				}
				return
			}
			var reopenedSeq int64
			lifecycleRead(t, s, `SELECT last_observed_seq FROM alert_episodes WHERE state='open'`, &reopenedSeq)
			if reopenedSeq != head {
				t.Fatalf("reopened last_observed_seq = %d, want %d", reopenedSeq, head)
			}
		})
	}
}

func TestWatchFingerprintIncrementalCacheAndSharedKind(t *testing.T) {
	register(t, "watch-test.fact")
	now := time.Unix(1700000000, 0)
	s := watchStore(t)
	doc := `[[rule]]
id = "by-step"
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.fact"]
[rule.when]
group_by = "global"
pattern = "count_in_window"
threshold = 1
window = "1h"
fingerprint = ["step"]
[rule.guidance]
summary = "step"
check = ["check"]
do = ["do"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[[rule]]
id = "by-check"
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.fact"]
[rule.when]
group_by = "global"
pattern = "count_in_window"
threshold = 1
window = "1h"
fingerprint = ["detail.check"]
[rule.guidance]
summary = "check"
check = ["check"]
do = ["do"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	var queries int
	e := Evaluator{
		Store:        s,
		Rules:        watchRules(t, doc),
		Clock:        func() time.Time { return now },
		onEventQuery: func(string, int64, int) { queries++ },
	}
	writes := 0
	ctx := store.ObserveWrites(t.Context(), func(_, _ time.Time) { writes++ })
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	watchFact(t, s, now, `{"step":"build","detail":{"check":"lint"}}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	var stepID, stepFP, checkID, checkFP string
	lifecycleRead(t, s, `SELECT alert_id,condition_fingerprint FROM alert_episodes WHERE rule_id='by-step'`, &stepID, &stepFP)
	lifecycleRead(t, s, `SELECT alert_id,condition_fingerprint FROM alert_episodes WHERE rule_id='by-check'`, &checkID, &checkFP)
	if stepFP == "" || checkFP == "" || stepFP == checkFP {
		t.Fatalf("shared kind cache mixed fingerprints: step=%q check=%q", stepFP, checkFP)
	}
	if _, err := e.Silence(t.Context(), SilenceOptions{
		AlertID:     stepID,
		By:          "operator",
		ItemID:      "item-1",
		Reason:      "waiting",
		UntilChange: true,
		Cause:       "known cause",
		Evidence:    "log seq",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Settle(t.Context(), checkID, SettleOptions{
		By: "operator", Outcome: "fix-fault", ItemID: "item-1",
		Cause: "handled", Evidence: "checked logs",
	}); err != nil {
		t.Fatal(err)
	}
	// Advance cache past the silence and settle events, then verify an idle pass takes no writer.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	writes = 0
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatalf("quiet pass on silenced and manually-resolved episodes took %d writer transactions", writes)
	}
	// A live override changing when.fingerprint invalidates the rule cache without re-reading events.
	override := strings.Replace(strings.Split(doc, "\n\n")[0], `fingerprint = ["step"]`, `fingerprint = ["detail.check"]`, 1)
	seedLiveOverride(t, s, "by-step", override)
	queries = 0
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if queries != 0 {
		t.Fatalf("fingerprint override re-read %d event queries", queries)
	}
	var state, reopenedFP string
	lifecycleRead(t, s, `SELECT state,condition_fingerprint FROM alert_episodes WHERE alert_id='`+stepID+`'`, &state, &reopenedFP)
	if state != "open" || reopenedFP != checkFP {
		t.Fatalf("after fingerprint override: state=%s fp=%q, want open with %q", state, reopenedFP, checkFP)
	}
}

func TestExpressionModuloOperator(t *testing.T) {
	expr, err := ParseExpression(`event.attempt >= 5 and event.attempt % 5 == 0`)
	if err != nil {
		t.Fatalf("ParseExpression valid modulo: %v", err)
	}
	for _, tc := range []struct {
		name   string
		lookup func(string) any
		want   bool
	}{
		{"five", func(k string) any { return map[string]any{"attempt": int64(5)}[k] }, true},
		{"six", func(k string) any { return map[string]any{"attempt": int64(6)}[k] }, false},
		{"ten_json_number", func(k string) any { return map[string]any{"attempt": json.Number("10")}[k] }, true},
		{"missing", func(string) any { return nil }, false},
		{"string", func(k string) any { return map[string]any{"attempt": "5"}[k] }, false},
	} {
		if got := expr.Eval(tc.lookup); got != tc.want {
			t.Errorf("%s: Eval = %v, want %v", tc.name, got, tc.want)
		}
	}
	for _, bad := range []string{`event.attempt % 0 == 0`, `event.attempt % -0 == 0`} {
		if _, err := ParseExpression(bad); err == nil {
			t.Fatalf("ParseExpression(%q) succeeded, want modulo-by-zero refusal", bad)
		}
	}
	dynZero, err := ParseExpression(`event.attempt % event.divisor == 0`)
	if err != nil {
		t.Fatalf("ParseExpression dynamic divisor: %v", err)
	}
	if dynZero.Eval(func(k string) any { return map[string]any{"attempt": int64(5), "divisor": int64(0)}[k] }) {
		t.Fatalf("dynamic divisor 0 evaluated to true, want false")
	}
	minExpr, err := ParseExpression(`event.attempt % -1 == 0`)
	if err != nil {
		t.Fatalf("ParseExpression %% -1: %v", err)
	}
	if !minExpr.Eval(func(k string) any { return map[string]any{"attempt": int64(-1 << 63)}[k] }) {
		t.Fatalf("MinInt64 %% -1 == 0 evaluated to false, want true")
	}
}

func TestSettledFingerprintedEpisodeReopensOnlyOnFingerprintChange(t *testing.T) {
	s := watchStore(t)
	now := time.Unix(1700000000, 0)
	doc := `
[[rule]]
id = "fp-rule"
enabled = true
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.fact"]
[rule.when]
group_by = "step"
pattern = "predicate_match"
match = 'event.kind == "watch-test.fact" and event.attempt >= 5'
clear_when = 'event.kind == "watch-test.fact" and event.step == "clear"'
fingerprint = ["attempt"]
[rule.guidance]
summary = "attempt {{event.attempt}}"
check = ["c"]
do = ["d"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"

[[rule]]
id = "no-fp-rule"
enabled = true
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.fact"]
[rule.when]
group_by = "step"
pattern = "predicate_match"
match = 'event.kind == "watch-test.fact" and event.attempt >= 5'
clear_when = 'event.kind == "watch-test.fact" and event.step == "clear"'
[rule.guidance]
summary = "no fp"
check = ["c"]
do = ["d"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	rules, err := LoadRuleDocument("test.toml", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	clock := now
	e := Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return clock }}
	evaluateLifecycle(t, &e)
	watchFact(t, s, clock, `{"step":"s1","attempt":5,"node":"n1"}`)
	evaluateLifecycle(t, &e)

	var fpID, noFPID string
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE rule_id='fp-rule'`, &fpID)
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE rule_id='no-fp-rule'`, &noFPID)

	for _, id := range []string{fpID, noFPID} {
		if err := e.Settle(t.Context(), id, SettleOptions{
			By: "operator", Outcome: "fix-fault", ItemID: "item-1",
			Cause: "known", Evidence: "seq 1",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Replay a later match with the SAME fingerprint (attempt: 5, node: n2).
	clock = now.Add(time.Second)
	watchFact(t, s, clock, `{"step":"s1","attempt":5,"node":"n2"}`)
	evaluateLifecycle(t, &e)

	var fpState, fpSettle string
	var fpObsCount, fpLastSeq int64
	if err := s.ReadTx(t.Context(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state, observation_count, last_observed_seq FROM alert_episodes WHERE alert_id=?`, fpID).Scan(&fpState, &fpSettle, &fpObsCount, &fpLastSeq)
	}); err != nil {
		t.Fatal(err)
	}
	if fpSettle != "settled" || fpObsCount != 2 {
		t.Fatalf("same-fingerprint replay: state=%s settlement=%s obs=%d last_seq=%d, want settled with obs=2", fpState, fpSettle, fpObsCount, fpLastSeq)
	}
	var fpReopens int
	if err := s.ReadTx(t.Context(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='watch.alert.reopened' AND object_id=?`, fpID).Scan(&fpReopens)
	}); err != nil {
		t.Fatal(err)
	}
	if fpReopens != 0 {
		t.Fatalf("same-fingerprint replay emitted %d reopen events, want 0", fpReopens)
	}

	// Without when.fingerprint, the same newer match DOES reopen.
	var noFPSettle string
	if err := s.ReadTx(t.Context(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT settlement_state FROM alert_episodes WHERE alert_id=?`, noFPID).Scan(&noFPSettle)
	}); err != nil {
		t.Fatal(err)
	}
	if noFPSettle != "uninvestigated" {
		t.Fatalf("no-fingerprint rule settlement_state = %q, want uninvestigated (reopened)", noFPSettle)
	}

	// Now replay a later match with a DIFFERENT fingerprint (attempt: 6).
	clock = now.Add(2 * time.Second)
	watchFact(t, s, clock, `{"step":"s1","attempt":6,"node":"n1"}`)
	evaluateLifecycle(t, &e)
	if err := s.ReadTx(t.Context(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT state, settlement_state FROM alert_episodes WHERE alert_id=?`, fpID).Scan(&fpState, &fpSettle)
	}); err != nil {
		t.Fatal(err)
	}
	if fpState != "open" || fpSettle != "uninvestigated" {
		t.Fatalf("different-fingerprint replay: state=%s settlement=%s, want open/uninvestigated", fpState, fpSettle)
	}

	// If every fingerprinted field is nil/absent on the newest observation, settle must
	// not silently mute later matches.
	nilDoc := `
[[rule]]
id = "nil-fp-rule"
enabled = true
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.fact"]
[rule.when]
group_by = "step"
pattern = "predicate_match"
match = 'event.kind == "watch-test.fact" and event.step == "s2"'
clear_when = 'event.kind == "watch-test.fact" and event.step == "clear"'
fingerprint = ["attempt"]
[rule.guidance]
summary = "nil fp"
check = ["c"]
do = ["d"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	nilRules, err := LoadRuleDocument("nil.toml", []byte(nilDoc))
	if err != nil {
		t.Fatal(err)
	}
	clock = now.Add(3 * time.Second)
	ne := Evaluator{Store: s, Rules: nilRules, Clock: func() time.Time { return clock }}
	evaluateLifecycle(t, &ne)
	watchFact(t, s, clock, `{"step":"s2"}`)
	evaluateLifecycle(t, &ne)
	var nilID string
	if err := s.ReadTx(t.Context(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT alert_id FROM alert_episodes WHERE rule_id='nil-fp-rule'`).Scan(&nilID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := ne.Settle(t.Context(), nilID, SettleOptions{
		By: "operator", Outcome: "fix-fault", ItemID: "item-1",
		Cause: "known", Evidence: "seq 1",
	}); err != nil {
		t.Fatal(err)
	}
	clock = now.Add(4 * time.Second)
	watchFact(t, s, clock, `{"step":"s2"}`)
	evaluateLifecycle(t, &ne)
	var nilSettle string
	if err := s.ReadTx(t.Context(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT settlement_state FROM alert_episodes WHERE alert_id=?`, nilID).Scan(&nilSettle)
	}); err != nil {
		t.Fatal(err)
	}
	if nilSettle != "uninvestigated" {
		t.Fatalf("nil-fingerprint replay settlement_state = %q, want uninvestigated (reopened)", nilSettle)
	}
}

func TestInvestigateAndSettleReportAllMissingFlags(t *testing.T) {
	ctx := context.Background()
	s := watchStore(t)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r := Rule{
		ID:       "r1",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Match: mustExpr(t, `event.step == "s1"`), Window: time.Hour},
	}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	evaluateLifecycle(t, &e)
	watchFact(t, s, now, `{"step":"s1"}`)
	evaluateLifecycle(t, &e)
	var id string
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE rule_id='r1'`, &id)

	err := e.Investigate(ctx, id, "", "", "")
	if err == nil {
		t.Fatal("expected error for missing investigate fields")
	}
	for _, want := range []string{"--by", "--cause", "--evidence"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Investigate error missing %q: %v", want, err)
		}
	}

	err = e.Settle(ctx, id, SettleOptions{})
	if err == nil {
		t.Fatal("expected error for missing settle fields")
	}
	for _, want := range []string{"--by", "--outcome"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Settle error missing %q: %v", want, err)
		}
	}

	err = e.Settle(ctx, id, SettleOptions{By: "op", Outcome: OutcomeExternalFix})
	if err == nil {
		t.Fatal("expected error for missing external-fix fields")
	}
	for _, want := range []string{"--reason", "--repo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Settle external-fix error missing %q: %v", want, err)
		}
	}
}

func TestSettleGlobalAlertWithoutItem(t *testing.T) {
	ctx := context.Background()
	s := watchStore(t)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	r := Rule{
		ID:       "r-global",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Match: mustExpr(t, `event.step == "s1"`), Window: time.Hour},
	}
	e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	evaluateLifecycle(t, &e)
	watchFact(t, s, now, `{"step":"s1"}`)
	evaluateLifecycle(t, &e)
	var id string
	lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE rule_id='r-global'`, &id)

	if err := e.Settle(ctx, id, SettleOptions{
		By:       "whale",
		Outcome:  "fix-rule",
		Cause:    "exit-when-drained",
		Evidence: "seq 1",
	}); err != nil {
		t.Fatalf("Settle global alert without --item failed: %v", err)
	}
	var settledState string
	var trackingItem *string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT settlement_state, tracking_item_id FROM alert_episodes WHERE alert_id=?`, id).Scan(&settledState, &trackingItem)
	}); err != nil {
		t.Fatal(err)
	}
	if settledState != "settled" || trackingItem != nil {
		t.Fatalf("got settlement_state=%q tracking_item_id=%v, want settled and nil", settledState, trackingItem)
	}
}

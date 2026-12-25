package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

// The 2026-11-29 incident: passes of 4 to 671 seconds, every second in finish_run_step.
func TestDrainPassStepSlowRuleNamesTheStep(t *testing.T) {
	rules, err := watch.LoadRules("rules")
	if err != nil {
		t.Fatal(err)
	}
	idx := slices.IndexFunc(rules, func(r watch.Rule) bool { return r.ID == "drain-pass-step-slow" })
	if idx < 0 {
		t.Fatal("missing drain-pass-step-slow rule")
	}
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 29, 2, 55, 0, 0, time.UTC)
	e := watch.Evaluator{Store: s, Rules: rules[idx : idx+1], Clock: func() time.Time { return now }}
	appendPass := func(at time.Time, wallMS int64, slowest string, phases, steps map[string]int64) {
		t.Helper()
		body, err := json.Marshal(wire.LoopPassFact{SessionID: "sess", WallMS: wallMS, PhasesMS: phases, CompletionStepsMS: steps, SlowestStep: slowest, SlowestStepMS: max(phases[slowest], steps[slowest])})
		if err != nil {
			t.Fatal(err)
		}
		id := "sess"
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: wire.LoopPassKind, ObjectType: "session", ObjectID: &id, At: at, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pending := func() []watch.Notice {
		t.Helper()
		if _, err := e.EvaluateRules(ctx); err != nil {
			t.Fatal(err)
		}
		notices, err := e.Pending(ctx, "operator-session")
		if err != nil {
			t.Fatal(err)
		}
		return notices
	}

	appendPass(now.Add(-2*time.Hour), 631800, "plan", map[string]int64{"plan": 3516}, nil)
	appendPass(now, 120000, "plan", map[string]int64{"plan": 119000}, nil)
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("a boundary pass and an out-of-window pass alerted: %+v", notices)
	}
	appendPass(now, 631800, "wait_for_trigger", map[string]int64{"wait_for_trigger": 630000}, nil)
	if notices := pending(); len(notices) != 0 {
		t.Fatalf("an idle wait alerted: %+v", notices)
	}
	appendPass(now, 631800, "finish_run_step", map[string]int64{"drain_completions": 627918, "plan": 3516},
		map[string]int64{"finish_run_step": 627918, "take_completion": 236})
	notices := pending()
	if len(notices) != 1 || notices[0].Bundle.Subject != "finish_run_step" {
		t.Fatalf("want one alert naming finish_run_step: %+v", notices)
	}
	if summary := notices[0].Bundle.Guidance.Summary; !strings.Contains(summary, "finish_run_step") || !strings.Contains(summary, "627918") {
		t.Fatalf("summary lacks the step or its time: %q", summary)
	}
}

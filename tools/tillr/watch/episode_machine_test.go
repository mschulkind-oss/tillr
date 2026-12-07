package watch

import (
	"context"
	"errors"
	"testing"
)

func TestWatchEpisodeTerminalAndStateValidity(t *testing.T) {
	t.Parallel()
	if !StateSettled.IsTerminal() {
		t.Fatal("StateSettled must be terminal")
	}
	for _, st := range []State{
		StateUnopened,
		StateFiring,
		StateHolding,
		StateAcknowledged,
		StateSilenced,
		StateResolved,
		StateSettled,
	} {
		if !st.Valid() {
			t.Fatalf("state %q reported invalid", st)
		}
		if st != StateSettled && st.IsTerminal() {
			t.Fatalf("state %q must not be terminal", st)
		}
	}

	ctx := context.Background()
	h := episodeHandlers{}
	for _, ev := range []Event{
		EventFire,
		EventHold,
		EventWake,
		EventAcknowledge,
		EventSilence,
		EventInvestigate,
		EventSettle,
		EventResolve,
		EventReopen,
		EventRemind,
	} {
		if !ev.Valid() {
			t.Fatalf("event %q reported invalid", ev)
		}
		if _, err := Step(ctx, StateSettled, ev, ResolveInput{AlertID: "a-1"}, h); !errors.Is(err, ErrUndeclaredTransition) {
			t.Fatalf("Step(StateSettled, %s) err = %v, want ErrUndeclaredTransition", ev, err)
		}
	}
}

func TestWatchEpisodeStateMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state      string
		settlement string
		quiet      bool
		want       State
	}{
		{"", "", false, StateUnopened},
		{"open", "uninvestigated", false, StateFiring},
		{"open", "investigated", true, StateHolding},
		{"acknowledged", "investigating", false, StateAcknowledged},
		{"silenced", "settled", false, StateSilenced},
		{"resolved", "uninvestigated", false, StateResolved},
		{"resolved", "investigated", false, StateResolved},
		{"resolved", "settled", false, StateSettled},
	}
	for _, tc := range cases {
		if got := episodeStateFor(tc.state, tc.settlement, tc.quiet); got != tc.want {
			t.Errorf("episodeStateFor(%q, %q, %v) = %s, want %s", tc.state, tc.settlement, tc.quiet, got, tc.want)
		}
	}
}

func TestWatchEpisodeFireHoldWakeAckLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := episodeHandlers{}

	// Unopened -> Firing
	res, err := Step(ctx, StateUnopened, EventFire, FireInput{
		AlertID: "alrt-1", RuleID: "r1", SubjectKey: "s1",
	}, h)
	if err != nil || res.To != StateFiring {
		t.Fatalf("fire unopened -> firing: res=%+v err=%v", res, err)
	}
	if out := res.Output.(FireOutput); out.EpisodeState != "open" || out.SettlementState != "uninvestigated" {
		t.Fatalf("unexpected FireOutput: %+v", out)
	}

	// Unopened -> Silenced when active silence matches
	res, err = Step(ctx, StateUnopened, EventFire, FireInput{
		AlertID: "alrt-2", RuleID: "r1", SubjectKey: "s2", HasActiveSilence: true, SilenceID: "sil-1",
	}, h)
	if err != nil || res.To != StateSilenced {
		t.Fatalf("fire unopened -> silenced: res=%+v err=%v", res, err)
	}

	// Firing -> Holding -> Firing
	res, err = Step(ctx, StateFiring, EventHold, HoldInput{
		AlertID: "alrt-1", ItemID: "item-1", ItemState: "in-queue", QuietActive: true, QuietReason: QuietReasonActiveFixItem,
	}, h)
	if err != nil || res.To != StateHolding {
		t.Fatalf("hold firing -> holding: res=%+v err=%v", res, err)
	}
	res, err = Step(ctx, StateHolding, EventWake, WakeInput{
		AlertID: "alrt-1", ItemID: "item-1", ItemState: "blocked", ShouldEmitWake: true, WakeCause: "linked-item-blocked",
	}, h)
	if err != nil || res.To != StateFiring {
		t.Fatalf("wake holding -> firing: res=%+v err=%v", res, err)
	}

	// Firing & Holding -> Acknowledged; re-acknowledge refused
	for _, from := range []State{StateFiring, StateHolding} {
		res, err = Step(ctx, from, EventAcknowledge, AcknowledgeInput{
			AlertID: "alrt-1", By: "op", HasSettlementCols: true, SettlementState: "uninvestigated",
		}, h)
		if err != nil || res.To != StateAcknowledged {
			t.Fatalf("ack from %s: res=%+v err=%v", from, res, err)
		}
		if out := res.Output.(AcknowledgeOutput); out.NextSettlementState != "investigating" {
			t.Fatalf("ack from %s NextSettlementState = %q, want investigating", from, out.NextSettlementState)
		}
	}
	if _, err := Step(ctx, StateAcknowledged, EventAcknowledge, AcknowledgeInput{AlertID: "alrt-1", By: "op"}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("re-ack err = %v, want ErrUndeclaredTransition", err)
	}
}

func TestWatchEpisodeInvestigateSettleResolveReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := episodeHandlers{}

	// Investigate on firing, holding, acknowledged, resolved; refused on silenced.
	for _, st := range []State{StateFiring, StateHolding, StateAcknowledged, StateResolved} {
		res, err := Step(ctx, st, EventInvestigate, InvestigateInput{
			AlertID: "alrt-1", By: "op", Cause: "root cause", Evidence: "log line", SettlementState: "uninvestigated",
		}, h)
		if err != nil || res.To != st {
			t.Fatalf("investigate on %s: res=%+v err=%v", st, res, err)
		}
	}
	if _, err := Step(ctx, StateSilenced, EventInvestigate, InvestigateInput{
		AlertID: "alrt-1", By: "op", Cause: "root cause", Evidence: "log line", SettlementState: "settled",
	}, h); !errors.Is(err, ErrUndeclaredTransition) {
		t.Fatalf("investigate on silenced err = %v, want ErrUndeclaredTransition", err)
	}

	// Settle on resolved -> terminal StateSettled (manual & auto-settle).
	res, err := Step(ctx, StateResolved, EventSettle, SettleInput{
		AlertID: "alrt-1", By: "evaluator", Outcome: "fix-fault", ItemID: "item-1", ItemState: "landed", SettlementState: "investigated", AutoSettle: true,
	}, h)
	if err != nil || res.To != StateSettled {
		t.Fatalf("auto-settle resolved -> settled: res=%+v err=%v", res, err)
	}

	// Resolve unsettled -> StateResolved; resolve settled -> StateSettled.
	res, err = Step(ctx, StateFiring, EventResolve, ResolveInput{
		AlertID: "alrt-1", Reason: "condition-cleared", SettlementState: "uninvestigated",
	}, h)
	if err != nil || res.To != StateResolved {
		t.Fatalf("resolve unsettled firing -> resolved: res=%+v err=%v", res, err)
	}
	res, err = Step(ctx, StateFiring, EventResolve, ResolveInput{
		AlertID: "alrt-1", Reason: "condition-cleared", SettlementState: "settled",
	}, h)
	if err != nil || res.To != StateSettled {
		t.Fatalf("resolve settled firing -> settled: res=%+v err=%v", res, err)
	}
	res, err = Step(ctx, StateSilenced, EventResolve, ResolveInput{
		AlertID: "alrt-1", Reason: "condition-cleared", SettlementState: "settled",
	}, h)
	if err != nil || res.To != StateSettled {
		t.Fatalf("resolve silenced -> settled: res=%+v err=%v", res, err)
	}

	// Reopen from resolved -> firing or silenced.
	res, err = Step(ctx, StateResolved, EventReopen, ReopenInput{
		AlertID: "alrt-1", Cause: "recurred-after-clear", SettlementState: "investigating",
	}, h)
	if err != nil || res.To != StateFiring {
		t.Fatalf("reopen resolved -> firing: res=%+v err=%v", res, err)
	}
	res, err = Step(ctx, StateResolved, EventReopen, ReopenInput{
		AlertID: "alrt-1", Cause: "recurred-after-clear", HasActiveSilence: true, SilenceID: "sil-1",
	}, h)
	if err != nil || res.To != StateSilenced {
		t.Fatalf("reopen resolved -> silenced: res=%+v err=%v", res, err)
	}
}

func TestWatchEpisodeRemindAfter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := episodeHandlers{}

	// Due when unsettled and elapsed >= remindAfter.
	for _, st := range []State{StateFiring, StateAcknowledged} {
		res, err := Step(ctx, st, EventRemind, RemindInput{
			AlertID:         "alrt-1",
			SettlementState: "uninvestigated",
			ElapsedMS:       60000,
			RemindAfterMS:   30000,
		}, h)
		if err != nil || res.To != st {
			t.Fatalf("remind due on %s: res=%+v err=%v", st, res, err)
		}
	}

	// Suppressed when quiet-held, escalated to owner, active triage, settled, or before remindAfter.
	suppressed := []struct {
		name string
		st   State
		in   RemindInput
	}{
		{"holding", StateHolding, RemindInput{SettlementState: "uninvestigated", QuietActive: true, ElapsedMS: 60000, RemindAfterMS: 30000}},
		{"before_deadline", StateFiring, RemindInput{SettlementState: "uninvestigated", ElapsedMS: 10000, RemindAfterMS: 30000}},
		{"settled", StateFiring, RemindInput{SettlementState: "settled", ElapsedMS: 60000, RemindAfterMS: 30000}},
		{"escalated_owner", StateFiring, RemindInput{SettlementState: "uninvestigated", EscalatedTo: "owner", ElapsedMS: 60000, RemindAfterMS: 30000}},
		{"active_triage", StateFiring, RemindInput{SettlementState: "uninvestigated", ActiveTriageRunID: "run-1", ElapsedMS: 60000, RemindAfterMS: 30000}},
	}
	for _, tc := range suppressed {
		if _, err := Step(ctx, tc.st, EventRemind, tc.in, h); !errors.Is(err, ErrUndeclaredTransition) {
			t.Errorf("%s: remind err = %v, want ErrUndeclaredTransition", tc.name, err)
		}
	}
}

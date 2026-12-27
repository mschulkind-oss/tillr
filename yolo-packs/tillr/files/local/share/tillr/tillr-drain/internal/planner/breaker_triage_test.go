package planner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr/store"
)

func TestMechanicRearmAllowedNeedsAChangedIdentifiedEnvironment(t *testing.T) {
	env := func(digest, backend string) MechanicEnvironment {
		return MechanicEnvironment{Digest: digest, Backend: backend, PolicyHash: "p"}
	}
	one := []BreakerInvalid{{RunID: "run-1", Environment: env("build-1", "claude")}}
	for _, tc := range []struct {
		name    string
		cur     MechanicEnvironment
		invalid []BreakerInvalid
		want    bool
	}{
		{"unchanged environment holds", env("build-1", "claude"), one, false},
		{"new binary re-arms", env("build-2", "claude"), one, true},
		{"new backend re-arms", env("build-1", "pi"), one, true},
		{"unknown digest never counts as a change", env("", "pi"), one, false},
		{"legacy ending with unknown environment re-arms on first identified environment", env("build-1", "claude"), []BreakerInvalid{{RunID: "run-old"}}, true},
		{"returning to an earlier environment holds", env("build-1", "claude"), []BreakerInvalid{{Environment: env("build-2", "claude")}, {Environment: env("build-1", "claude")}}, false},
		{"three endings end re-arming", env("build-9", "claude"), []BreakerInvalid{{}, {}, {}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MechanicRearmAllowed(tc.cur, tc.invalid); got != tc.want {
				t.Fatalf("MechanicRearmAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLegacyNoVerdictTriageIsRecognizedExactly(t *testing.T) {
	for _, tc := range []struct {
		diagnosis string
		disp      runrecovery.State
		want      bool
	}{
		{"mechanic ended without a valid verdict (killed)", runrecovery.StateEscalateWhale, true},
		{"mechanic ended without a valid verdict (exited)", runrecovery.StateEscalateWhale, true},
		{"mechanic ended without a valid verdict (killed) and more", runrecovery.StateEscalateWhale, false},
		{"mechanic ended without a valid verdict (killed)", runrecovery.StateRetryWithBrief, false},
		{"the tree needs a whale", runrecovery.StateEscalateWhale, false},
	} {
		if got := isLegacyNoVerdict(BreakerTriage{Disposition: tc.disp, Diagnosis: tc.diagnosis}); got != tc.want {
			t.Errorf("isLegacyNoVerdict(%q, %s) = %v, want %v", tc.diagnosis, tc.disp, got, tc.want)
		}
	}
}

func TestBreakerTriageDecisionOmitsRetryRefusedForPriorGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(1000,?,'item','item-a',?)`,
			BreakerTriageKind, `{"run_id":"run-item-a-a4-n1","attempt":4,"disposition":"retry_with_brief","diagnosis":"stale a4 diagnosis"}`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var triages map[string]BreakerTriage
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		triages, _, err = ReadBreakerLedger(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	row := ItemRow{ItemID: "item-a"}
	const trigger = "retry-circuit-breaker: 4 failed attempts, 6748445 tokens in generation (ceiling: 4 attempts / 15000000 tokens)"

	sameGen := &Planner{
		breakerTriages:  triages,
		circuitBreakers: map[string]runhistory.CircuitBreakerState{"item-a": {Tripped: true}},
		LatestFinished:  map[string]string{"item-a": "run-item-a-a4-n1"},
	}
	dSame := sameGen.BreakerTriageDecision(row, trigger, false)
	if dSame.Action != drainmodel.ActionHold || !dSame.RunRecoveryEscalated {
		t.Fatalf("same-gen decision = %+v, want escalated hold", dSame)
	}
	if !strings.Contains(dSame.Reason, "; mechanic diagnosis: stale a4 diagnosis") || strings.Contains(dSame.Reason, "prior breaker generation") {
		t.Fatalf("same-gen reason = %q, want current-generation mechanic diagnosis", dSame.Reason)
	}
	if !strings.Contains(dSame.Reason, "; retry refused: mechanic retry has no bound authorization") {
		t.Fatalf("same-gen reason = %q, want D-MC13 refusal detail", dSame.Reason)
	}

	for _, tc := range []struct {
		name  string
		reset runhistory.CircuitBreakerReset
	}{
		{"event-seq reset", runhistory.CircuitBreakerReset{AtMS: 2000, EventSeq: triages["item-a"].EventSeq + 1}},
		{"timestamp-only reset", runhistory.CircuitBreakerReset{AtMS: 2000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			laterGen := &Planner{
				breakerTriages:  triages,
				circuitBreakers: map[string]runhistory.CircuitBreakerState{"item-a": {Tripped: true, Reset: tc.reset}},
				LatestFinished:  map[string]string{"item-a": "run-item-a-a22-r1-n2"},
			}
			dLater := laterGen.BreakerTriageDecision(row, trigger, false)
			if dLater.Action != drainmodel.ActionHold || !dLater.RunRecoveryEscalated {
				t.Fatalf("later-gen decision = %+v, want escalated hold", dLater)
			}
			if !strings.Contains(dLater.Reason, "; mechanic allowance already spent in a prior breaker generation (run-item-a-a4-n1; stale diagnosis omitted)") {
				t.Fatalf("later-gen reason = %q, want prior-generation note with run provenance", dLater.Reason)
			}
			if strings.Contains(dLater.Reason, "stale a4 diagnosis") || strings.Contains(dLater.Reason, "; mechanic diagnosis:") {
				t.Fatalf("later-gen reason = %q, must omit stale prior-generation diagnosis text", dLater.Reason)
			}
			if strings.Contains(dLater.Reason, "retry refused:") {
				t.Fatalf("later-gen reason = %q, must not report prior-generation retry as refused", dLater.Reason)
			}
		})
	}

	t.Run("prior-generation without run id", func(t *testing.T) {
		noRun := map[string]BreakerTriage{
			"item-a": {Disposition: runrecovery.StateEscalateWhale, Diagnosis: "old verdict", EventSeq: 1},
		}
		laterGen := &Planner{
			breakerTriages:  noRun,
			circuitBreakers: map[string]runhistory.CircuitBreakerState{"item-a": {Tripped: true, Reset: runhistory.CircuitBreakerReset{EventSeq: 2}}},
		}
		dLater := laterGen.BreakerTriageDecision(row, trigger, false)
		if !strings.Contains(dLater.Reason, "; mechanic allowance already spent in a prior breaker generation (stale diagnosis omitted)") {
			t.Fatalf("later-gen without run id reason = %q, want prior-generation note without empty run provenance", dLater.Reason)
		}
		if strings.Contains(dLater.Reason, "old verdict") {
			t.Fatalf("later-gen without run id reason = %q, must omit stale prior-generation diagnosis text", dLater.Reason)
		}
	})
}

func TestBreakerRetryClassifiesLegacySpentAndPriorGenerationTriages(t *testing.T) {
	t.Parallel()
	const id = "item-a"
	for _, tc := range []struct {
		name       string
		triage     BreakerTriage
		cb         runhistory.CircuitBreakerState
		next       int
		wantReason string
	}{
		{
			name:       "unspent legacy retry has no bound authorization",
			triage:     BreakerTriage{RunID: "run-a4", Attempt: 4, Disposition: runrecovery.StateRetryWithBrief, EventSeq: 10, EventAtMS: 1000},
			next:       5,
			wantReason: "mechanic retry has no bound authorization",
		},
		{
			name:       "spent legacy retry reports already spent",
			triage:     BreakerTriage{RunID: "run-a4", Attempt: 4, Disposition: runrecovery.StateRetryWithBrief, EventSeq: 10, EventAtMS: 1000},
			next:       6,
			wantReason: "mechanic retry already spent",
		},
		{
			name:       "prior generation legacy retry by seq reports breaker generation changed",
			triage:     BreakerTriage{RunID: "run-a4", Attempt: 4, Disposition: runrecovery.StateRetryWithBrief, EventSeq: 10, EventAtMS: 1000},
			cb:         runhistory.CircuitBreakerState{Reset: runhistory.CircuitBreakerReset{EventSeq: 20, AtMS: 2000}},
			next:       6,
			wantReason: "breaker generation changed",
		},
		{
			name:       "prior generation legacy retry by timestamp reports breaker generation changed",
			triage:     BreakerTriage{RunID: "run-a4", Attempt: 4, Disposition: runrecovery.StateRetryWithBrief, EventSeq: 10, EventAtMS: 1000},
			cb:         runhistory.CircuitBreakerState{Reset: runhistory.CircuitBreakerReset{AtMS: 2000}},
			next:       6,
			wantReason: "breaker generation changed",
		},
		{
			name: "prior generation bound retry reports breaker generation changed",
			triage: BreakerTriage{
				RunID:       "run-a4",
				Attempt:     4,
				Disposition: runrecovery.StateRetryWithBrief,
				Retry:       &BreakerRetry{},
				EventSeq:    10,
				EventAtMS:   1000,
			},
			cb:         runhistory.CircuitBreakerState{Reset: runhistory.CircuitBreakerReset{EventSeq: 20, AtMS: 2000}},
			next:       6,
			wantReason: "breaker generation changed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &Planner{
				Attempts:        map[string]int{id: tc.next},
				breakerTriages:  map[string]BreakerTriage{id: tc.triage},
				circuitBreakers: map[string]runhistory.CircuitBreakerState{id: tc.cb},
			}
			_, reason := p.breakerRetry(id)
			if reason != tc.wantReason {
				t.Fatalf("breakerRetry reason = %q, want %q", reason, tc.wantReason)
			}
		})
	}
}

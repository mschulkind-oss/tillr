package planner

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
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

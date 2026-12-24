package main_test

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/readiness"
)

// The breaker formatter and ClassifyCircuitBreakerKind must agree for every trip mode, or the
// queue's breaker sub-kind drifts from the reason the planner records.
func TestBreakerReasonAgreement(t *testing.T) {
	base := runhistory.CircuitBreakerState{
		MaxFailedAttempts: 4, MaxTotalAttempts: 5, MaxPingPongCycles: 2,
		MaxDesignChurnBounces: 3, MaxTokens: 15_000_000,
	}
	cases := map[string]struct {
		st   runhistory.CircuitBreakerState
		want string
	}{
		"token-budget":    {with(base, func(s *runhistory.CircuitBreakerState) { s.Tripped = true; s.CumulativeTokens = 15_000_000 }), "token-budget"},
		"failed-attempts": {with(base, func(s *runhistory.CircuitBreakerState) { s.Tripped = true; s.FailedAttempts = 4 }), "failed-attempts"},
		"both ceilings": {with(base, func(s *runhistory.CircuitBreakerState) {
			s.Tripped = true
			s.FailedAttempts = 4
			s.CumulativeTokens = 15_000_000
		}), "attempts+token-budget"},
		"design-churn":   {with(base, func(s *runhistory.CircuitBreakerState) { s.Tripped = true; s.DesignChurnBounces = 3 }), "design-churn"},
		"ping-pong":      {with(base, func(s *runhistory.CircuitBreakerState) { s.Tripped = true; s.PingPongCycles = 2 }), "ping-pong"},
		"non-converging": {with(base, func(s *runhistory.CircuitBreakerState) { s.Tripped = true; s.TotalAttempts = 5 }), "non-converging"},
	}
	for name, tc := range cases {
		reason := tc.st.Reason()
		if got := readiness.ClassifyCircuitBreakerKind(reason); got != tc.want {
			t.Errorf("%s: ClassifyCircuitBreakerKind(%q) = %q, want %q", name, reason, got, tc.want)
		}
	}
}

func with(s runhistory.CircuitBreakerState, f func(*runhistory.CircuitBreakerState)) runhistory.CircuitBreakerState {
	f(&s)
	return s
}

package runhistory

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// TestCircuitBreakerDesignChurnTripsOnThirdBounce pins the build<->design ping-pong
// ceiling: two bounces keep the item dispatchable, the third bounce holds it on
// design-churn. The attempts all exit cleanly, so only the bounce count can trip.
func TestCircuitBreakerDesignChurnTripsOnThirdBounce(t *testing.T) {
	t.Parallel()

	attempts := []CircuitBreakerAttempt{
		{RunID: "run-c-a1-build", Attempt: 1, Seat: "build", StartedAt: 100},
		{RunID: "run-c-a2-design", Attempt: 2, Seat: "design", StartedAt: 200},
		{RunID: "run-c-a3-build", Attempt: 3, Seat: "build", StartedAt: 300},
	}
	// build -> design -> build: two bounces.
	st := EvaluateCircuitBreaker("item-c", attempts, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.DesignChurnBounces != 2 {
		t.Fatalf("2 design-churn bounces: got %+v, want DesignChurnBounces=2 and not tripped", st)
	}

	// build -> design -> build -> design: the third bounce trips design-churn.
	attempts = append(attempts, CircuitBreakerAttempt{RunID: "run-c-a4-design", Attempt: 4, Seat: "design", StartedAt: 400})
	st = EvaluateCircuitBreaker("item-c", attempts, CircuitBreakerReset{}, 0, 0)
	if !st.Tripped || st.TrippedBy != "design-churn" || st.DesignChurnBounces != 3 {
		t.Fatalf("3 design-churn bounces: got %+v, want tripped by design-churn with DesignChurnBounces=3", st)
	}
	if !strings.HasPrefix(st.Reason(), drainmodel.ReasonRetryCircuitBreaker+":") || !strings.Contains(st.Reason(), "design-churn") {
		t.Fatalf("design-churn Reason() = %q, want retry-circuit-breaker with design-churn detail", st.Reason())
	}
}

// TestCircuitBreakerDesignChurnExcludesNoSplitAnswers pins SPLIT-ANSWER: a design run that
// answered a verifier split-call with no-split is not a build<->design bounce. Returning a kept
// donor to build for localized fixes must not trip design-churn, while genuine bounces still do.
func TestCircuitBreakerDesignChurnRequiresConsecutiveUnappliedBounces(t *testing.T) {
	t.Parallel()

	for _, attempts := range [][]CircuitBreakerAttempt{
		{
			{RunID: "run-progress-build", Attempt: 1, Seat: "build", StartedAt: 100},
			{RunID: "run-progress-design", Attempt: 1, Seat: "design", StartedAt: 200},
			{RunID: "run-progress-review", Attempt: 1, Seat: "review", StartedAt: 300, Progress: true},
			{RunID: "run-progress-build-2", Attempt: 2, Seat: "build", StartedAt: 400},
			{RunID: "run-progress-design-2", Attempt: 2, Seat: "design", StartedAt: 500},
		},
		{
			{RunID: "run-other-build", Attempt: 1, Seat: "build", StartedAt: 100},
			{RunID: "run-other-plan", Attempt: 1, Seat: "plan", StartedAt: 200},
			{RunID: "run-other-design", Attempt: 1, Seat: "design", StartedAt: 300},
			{RunID: "run-other-scout", Attempt: 1, Seat: "scout", StartedAt: 400},
			{RunID: "run-other-build-2", Attempt: 2, Seat: "build", StartedAt: 500},
			{RunID: "run-other-design-2", Attempt: 2, Seat: "design", StartedAt: 600},
		},
	} {
		st := EvaluateCircuitBreaker("item-break-streak", attempts, CircuitBreakerReset{}, 0, 0)
		if st.Tripped || st.DesignChurnBounces != 1 {
			t.Fatalf("non-consecutive bounces: got %+v, want one current bounce and not tripped", st)
		}
	}
}

func TestCircuitBreakerDesignChurnExcludesNoSplitAnswers(t *testing.T) {
	t.Parallel()

	// build -> no-split design -> build -> no-split design -> build -> no-split design -> build:
	// three no-split design runs bracketed by builds must not accumulate any bounce.
	noSplit := []CircuitBreakerAttempt{
		{RunID: "run-s-a1-build", Attempt: 1, Seat: "build", StartedAt: 100},
		{RunID: "run-s-a1-design", Attempt: 1, Seat: "design", StartedAt: 200, NoSplitAnswer: true},
		{RunID: "run-s-a2-build", Attempt: 2, Seat: "build", StartedAt: 300},
		{RunID: "run-s-a2-design", Attempt: 2, Seat: "design", StartedAt: 400, NoSplitAnswer: true},
		{RunID: "run-s-a3-build", Attempt: 3, Seat: "build", StartedAt: 500},
		{RunID: "run-s-a3-design", Attempt: 3, Seat: "design", StartedAt: 600, NoSplitAnswer: true},
		{RunID: "run-s-a4-build", Attempt: 4, Seat: "build", StartedAt: 700},
	}
	st := EvaluateCircuitBreaker("item-s", noSplit, CircuitBreakerReset{}, 0, 0)
	if st.Tripped || st.DesignChurnBounces != 0 {
		t.Fatalf("no-split design runs: got %+v, want DesignChurnBounces=0 and not tripped", st)
	}

	// The same build/design seat shape with genuine design runs still counts each bounce.
	genuine := []CircuitBreakerAttempt{
		{RunID: "run-g2-a1-build", Attempt: 1, Seat: "build", StartedAt: 100},
		{RunID: "run-g2-a2-design", Attempt: 2, Seat: "design", StartedAt: 200},
		{RunID: "run-g2-a3-build", Attempt: 3, Seat: "build", StartedAt: 300},
	}
	st = EvaluateCircuitBreaker("item-g2", genuine, CircuitBreakerReset{}, 0, 0)
	if st.DesignChurnBounces != 2 {
		t.Fatalf("genuine bounces: got %+v, want DesignChurnBounces=2", st)
	}
}

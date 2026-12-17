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

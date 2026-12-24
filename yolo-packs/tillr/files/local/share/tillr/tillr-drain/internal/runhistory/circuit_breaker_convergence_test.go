package runhistory

import "testing"

func TestEvaluateCircuitBreakerDefersConvergingAttemptsForTwoTrickyPolishRuns(t *testing.T) {
	attempts := []CircuitBreakerAttempt{
		{RunID: "run-1", Attempt: 1, Seat: "build", Failed: true, RefusalCount: 4, RefusalCountKnown: true},
		{RunID: "run-2", Attempt: 2, Seat: "build", Failed: true, RefusalCount: 3, RefusalCountKnown: true},
		{RunID: "run-3", Attempt: 3, Seat: "build", Failed: true, RefusalCount: 2, RefusalCountKnown: true},
	}

	third := EvaluateCircuitBreaker("item", attempts, CircuitBreakerReset{}, 4, 15_000_000)
	if third.Tripped || !third.Converging || third.EscalatedBuildAttempts != 0 {
		t.Fatalf("after three build failures = %+v, want converging and not tripped", third)
	}

	attempts = append(attempts, CircuitBreakerAttempt{
		RunID: "run-4", Attempt: 4, Seat: "tricky", Failed: true, RefusalCount: 1, RefusalCountKnown: true,
	})
	fourth := EvaluateCircuitBreaker("item", attempts, CircuitBreakerReset{}, 4, 15_000_000)
	if fourth.Tripped || !fourth.AttemptEscalationPending || !fourth.Converging || fourth.EscalatedBuildAttempts != 1 {
		t.Fatalf("after first tricky failure = %+v, want one bounded polish continuation", fourth)
	}

	attempts = append(attempts, CircuitBreakerAttempt{
		RunID: "run-5", Attempt: 5, Seat: "tricky", Failed: true, RefusalCount: 0, RefusalCountKnown: true,
	})
	fifth := EvaluateCircuitBreaker("item", attempts, CircuitBreakerReset{}, 4, 15_000_000)
	if !fifth.Tripped || fifth.TrippedBy != "attempts" || !fifth.Converging || fifth.EscalatedBuildAttempts != 2 {
		t.Fatalf("after two tricky failures = %+v, want ordinary breaker trip", fifth)
	}
}

func TestEvaluateCircuitBreakerDoesNotDeferNonConvergingOrTokenBoundedAttempts(t *testing.T) {
	base := []CircuitBreakerAttempt{
		{RunID: "run-1", Attempt: 1, Seat: "build", Failed: true, RefusalCount: 3, RefusalCountKnown: true},
		{RunID: "run-2", Attempt: 2, Seat: "build", Failed: true, RefusalCount: 2, RefusalCountKnown: true},
		{RunID: "run-3", Attempt: 3, Seat: "build", Failed: true, RefusalCount: 2, RefusalCountKnown: true},
		{RunID: "run-4", Attempt: 4, Seat: "build", Failed: true, RefusalCount: 2, RefusalCountKnown: true},
	}
	state := EvaluateCircuitBreaker("item", base, CircuitBreakerReset{}, 4, 15_000_000)
	if !state.Tripped || state.Converging || state.AttemptEscalationPending {
		t.Fatalf("non-converging state = %+v, want hard breaker", state)
	}

	base[3].Seat = "tricky"
	base[3].RefusalCount = 1
	base[3].Tokens = 15_000_000
	state = EvaluateCircuitBreaker("item", base, CircuitBreakerReset{}, 4, 15_000_000)
	if !state.Tripped || !state.Converging || state.AttemptEscalationPending || state.TrippedBy != "attempts+tokens" {
		t.Fatalf("token-bounded state = %+v, want attempts+tokens breaker", state)
	}
}

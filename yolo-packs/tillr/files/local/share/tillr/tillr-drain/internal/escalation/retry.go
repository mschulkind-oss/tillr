package escalation

import (
	"fmt"
	"time"

	tillrescalation "github.com/mschulkind-oss/tillr/escalation"
)

// TransientFailure is an orchestrator-classified infrastructure failure that a
// [retry] policy may retry. Anything else is not transient and is not retried.
type TransientFailure string

// The transient failure classes a [retry] policy covers.
const (
	FailureHTTPServerError TransientFailure = "http-5xx"
	FailureIdleTimeout     TransientFailure = "stream-idle-timeout"
	FailureTempFail        TransientFailure = "exit-75"
	FailureLockContention  TransientFailure = "lock-contention"
)

// SoftFail is the on_exhausted target that closes a step with degraded coverage
// instead of escalating it.
const SoftFail = "soft_fail"

// FinalDispositionDegraded is the FinalDisposition of a soft_fail exhaustion: the
// step closes with degraded coverage.
const FinalDispositionDegraded = "degraded"

// RetryAction is what DecideRetry tells the caller to do after a failure.
type RetryAction string

// The RetryAction values.
const (
	RetryAgain        RetryAction = "retry"
	RetryExhausted    RetryAction = "exhausted"
	RetryNotTransient RetryAction = "not-transient"
)

// RetryDecision is the outcome of one failed attempt. Delay is the backoff before
// the next attempt when Action is RetryAgain. OnExhausted is the policy's target
// (escalate:<rung>, hold:<hold_id>, or soft_fail) when Action is RetryExhausted.
// Degraded marks a soft_fail exhaustion. A degraded decision also carries its
// FinalDisposition (FinalDispositionDegraded) and the Policy, Failure and Attempts
// that produced it, so the recorded step says why coverage degraded.
type RetryDecision struct {
	Action           RetryAction
	Delay            time.Duration
	OnExhausted      string
	Degraded         bool
	FinalDisposition string
	Policy           string
	Failure          TransientFailure
	Attempts         int
}

// IsTransient reports whether failure is one of the transient classes.
func IsTransient(failure TransientFailure) bool {
	switch failure {
	case FailureHTTPServerError, FailureIdleTimeout, FailureTempFail, FailureLockContention:
		return true
	}
	return false
}

// DecideRetry evaluates one failed attempt under policy. attempts counts every
// attempt made so far, including the one that just failed, so max_attempts bounds
// the total. A transient failure before the bound retries after the matching
// backoff entry, with the last entry reused past the schedule's end. A non-transient
// failure is never retried. Attempts below 1 and a policy whose MaxAttempts is below
// 1 are errors.
func DecideRetry(policy tillrescalation.CompiledRetry, failure TransientFailure, attempts int) (RetryDecision, error) {
	if attempts < 1 {
		return RetryDecision{}, fmt.Errorf("retry attempts %d must be at least 1", attempts)
	}
	if policy.MaxAttempts < 1 {
		return RetryDecision{}, fmt.Errorf("retry policy %q max_attempts %d must be at least 1", policy.Name, policy.MaxAttempts)
	}
	if !IsTransient(failure) {
		return RetryDecision{Action: RetryNotTransient}, nil
	}
	if attempts < policy.MaxAttempts {
		return RetryDecision{Action: RetryAgain, Delay: backoffFor(policy.BackoffDurations, attempts)}, nil
	}
	degraded := policy.OnExhausted == SoftFail
	decision := RetryDecision{
		Action:      RetryExhausted,
		OnExhausted: policy.OnExhausted,
		Degraded:    degraded,
	}
	if degraded {
		decision.FinalDisposition = FinalDispositionDegraded
		decision.Policy = policy.Name
		decision.Failure = failure
		decision.Attempts = attempts
	}
	return decision, nil
}

func backoffFor(schedule []time.Duration, attempts int) time.Duration {
	if len(schedule) == 0 {
		return 0
	}
	return schedule[min(attempts-1, len(schedule)-1)]
}

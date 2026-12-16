package escalation

import (
	"testing"
	"time"

	tillrescalation "github.com/mschulkind-oss/tillr/escalation"
)

func upstreamRetry(onExhausted string) tillrescalation.CompiledRetry {
	return tillrescalation.CompiledRetry{
		Name:        "upstream_api",
		MaxAttempts: 4,
		BackoffDurations: []time.Duration{
			5 * time.Second, 15 * time.Second, 45 * time.Second, 120 * time.Second,
		},
		OnExhausted: onExhausted,
	}
}

func TestDecideRetryTransientRetriesWithMatchingBackoff(t *testing.T) {
	policy := upstreamRetry("hold:upstream-api-down")
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{1, 5 * time.Second},
		{2, 15 * time.Second},
		{3, 45 * time.Second},
	}
	for _, tc := range cases {
		for _, failure := range []TransientFailure{FailureHTTPServerError, FailureIdleTimeout, FailureTempFail, FailureLockContention} {
			got, err := DecideRetry(policy, failure, tc.attempts)
			if err != nil {
				t.Fatalf("%s attempt %d: %v", failure, tc.attempts, err)
			}
			if got.Action != RetryAgain || got.Delay != tc.want {
				t.Fatalf("%s attempt %d: got %+v, want retry after %v", failure, tc.attempts, got, tc.want)
			}
		}
	}
}

func TestDecideRetryReusesLastBackoffPastSchedule(t *testing.T) {
	short := tillrescalation.CompiledRetry{MaxAttempts: 5, BackoffDurations: []time.Duration{time.Second}}
	got, err := DecideRetry(short, FailureTempFail, 3)
	if err != nil || got.Action != RetryAgain || got.Delay != time.Second {
		t.Fatalf("got %+v, %v; want retry after the last backoff entry", got, err)
	}
}

func TestDecideRetryExhaustsAtMaxAttempts(t *testing.T) {
	got, err := DecideRetry(upstreamRetry("hold:upstream-api-down"), FailureHTTPServerError, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got.Action != RetryExhausted || got.OnExhausted != "hold:upstream-api-down" || got.Degraded {
		t.Fatalf("exhausted: got %+v, want hold target without degraded coverage", got)
	}
}

func TestDecideRetrySoftFailMarksDegradedCoverage(t *testing.T) {
	got, err := DecideRetry(upstreamRetry(SoftFail), FailureIdleTimeout, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got.Action != RetryExhausted || got.OnExhausted != SoftFail || !got.Degraded {
		t.Fatalf("soft_fail: got %+v, want degraded exhaustion", got)
	}
}

func TestDecideRetryNonTransientIsNeverRetried(t *testing.T) {
	for _, failure := range []TransientFailure{"", "exit-1", "review-verdict-fail", "backend-closed"} {
		got, err := DecideRetry(upstreamRetry("escalate:owner"), failure, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got.Action != RetryNotTransient || got.Delay != 0 {
			t.Fatalf("%q: got %+v, want not-transient with no delay", failure, got)
		}
	}
}

func TestDecideRetryRejectsAttemptsBelowOne(t *testing.T) {
	for _, attempts := range []int{0, -1} {
		if _, err := DecideRetry(upstreamRetry("escalate:owner"), FailureTempFail, attempts); err == nil {
			t.Fatalf("attempts %d: want error", attempts)
		}
	}
}

func TestDecideRetryWithoutScheduleRetriesWithoutDelay(t *testing.T) {
	bare := tillrescalation.CompiledRetry{MaxAttempts: 2, OnExhausted: "escalate:owner"}
	got, err := DecideRetry(bare, FailureLockContention, 1)
	if err != nil || got.Action != RetryAgain || got.Delay != 0 {
		t.Fatalf("got %+v, %v; want immediate retry", got, err)
	}
}

func TestDecideRetryRejectsMaxAttemptsBelowOne(t *testing.T) {
	for _, max := range []int{0, -1} {
		policy := upstreamRetry("escalate:owner")
		policy.MaxAttempts = max
		if _, err := DecideRetry(policy, FailureTempFail, 1); err == nil {
			t.Fatalf("max_attempts %d: want error", max)
		}
	}
}

func TestDecideRetrySoftFailCarriesFinalDisposition(t *testing.T) {
	got, err := DecideRetry(upstreamRetry(SoftFail), FailureIdleTimeout, 4)
	if err != nil {
		t.Fatal(err)
	}
	want := RetryDecision{
		Action:           RetryExhausted,
		OnExhausted:      SoftFail,
		Degraded:         true,
		FinalDisposition: FinalDispositionDegraded,
		Policy:           "upstream_api",
		Failure:          FailureIdleTimeout,
		Attempts:         4,
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

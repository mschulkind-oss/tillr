package planner

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWithRetryOriginStampsCandidateAndPassesNil(t *testing.T) {
	t.Parallel()
	if got := withRetryOrigin(nil, RetryOriginOperator); got != nil {
		t.Fatalf("nil candidate: got %+v, want nil", got)
	}
	c := withRetryOrigin(&RetryCandidate{RunID: "run-1", Available: true}, RetryOriginAutomatic)
	if c.Origin != RetryOriginAutomatic {
		t.Fatalf("origin = %q, want %q", c.Origin, RetryOriginAutomatic)
	}
}

func TestRetryCandidateOriginRoundTripsAndOmitsWhenEmpty(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(RetryCandidate{RunID: "run-1", Origin: RetryOriginOperator})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"origin":"operator"`) {
		t.Fatalf("origin not serialized: %s", raw)
	}
	var back RetryCandidate
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Origin != RetryOriginOperator {
		t.Fatalf("round trip origin = %q", back.Origin)
	}
	empty, _ := json.Marshal(RetryCandidate{RunID: "run-1"})
	if strings.Contains(string(empty), "origin") {
		t.Fatalf("empty origin must be omitted: %s", empty)
	}
}

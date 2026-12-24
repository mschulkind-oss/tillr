package holdrules

import "testing"

func TestBaseReasonMapsDetailToCanonicalKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ reason, want string }{
		{"held behind milestone cutoff v0.9", "held behind milestone cutoff"},
		{"retry-circuit-breaker: 0 failed attempts, 16000000 tokens in generation (ceiling: 4 attempts / 15000000 tokens)", "retry-circuit-breaker"},
		{"intake-source-paused: generated", "intake-source-paused"},
		{"staging-failed: lane-1", "staging-failed"},
		{"seat-degraded: seat build unavailable", "seat-degraded"},
		{"owner-only-owed", "owner-only-owed"},
		{"  not-a-rule  ", "not-a-rule"},
		{"", ""},
		{"   ", ""},
	} {
		if got := BaseReason(tc.reason); got != tc.want {
			t.Errorf("BaseReason(%q) = %q, want %q", tc.reason, got, tc.want)
		}
	}
}

// BaseReason and For share one lookup, so a reason's base key always has the rule For returns.
func TestBaseReasonAgreesWithFor(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"held behind milestone cutoff v0.9", "intake-source-paused: x", "staging-failed: lane-1", "owner-only-owed"} {
		base := BaseReason(reason)
		if _, ok := Rules[base]; !ok {
			t.Errorf("BaseReason(%q) = %q, not a Rules key", reason, base)
		}
		// For may name the lane in the mover, so compare the rule's class and where, which
		// are the table's identity for a base key.
		if got := For(reason); got.Class != Rules[base].Class || got.Where != Rules[base].Where {
			t.Errorf("For(%q) = %+v, not Rules[%q]'s class and where", reason, got, base)
		}
	}
}

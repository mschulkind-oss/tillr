package gatespans

import (
	"strings"
	"testing"
)

// TestGatePreconditionErrorClassifiesHeadAndBaseRefusals covers the deterministic exit-4
// binding refusals: a missing or unresolvable HEAD, an unresolvable --base, and the
// existing --head refusals. Signal kills and non-ancestor refusals are never preconditions.
func TestGatePreconditionErrorClassifiesHeadAndBaseRefusals(t *testing.T) {
	t.Parallel()
	for _, stderr := range []string{
		"change-gate: could not judge: --head is not checked out",
		"change-gate: could not judge: --head deadbeef could not be resolved: exit status 128",
		"change-gate: could not judge: HEAD could not be resolved: exit status 128",
		"change-gate: could not judge: --base 1234abcd could not be resolved: exit status 128",
	} {
		if !GatePreconditionError(stderr, "") {
			t.Errorf("GatePreconditionError(%q) = false, want true", stderr)
		}
	}
	for _, tc := range []struct{ stderr, triage string }{
		{"change-gate: could not judge: --head is not checked out\nkilled by a signal: terminated", ""},
		{"", "--head deadbeef could not be resolved\nkilled by a signal"},
		{"change-gate: could not judge: exit status 1", ""},
		{"--base must resolve to an ancestor of --head", ""},
		{"change-gate: could not judge: HEAD could not be resolved\nkilled by a signal", ""},
		{"", "change-gate: could not judge: --base 1234abcd could not be resolved\nkilled by a signal"},
	} {
		if GatePreconditionError(tc.stderr, tc.triage) {
			t.Errorf("GatePreconditionError(%q, %q) = true, want false", tc.stderr, tc.triage)
		}
	}
}

func TestGatePreconditionDetailNamesHeadAndRemedy(t *testing.T) {
	t.Parallel()
	detail := GatePreconditionDetail("baseaaa", "headbbb", "change-gate: could not judge: --head is not checked out", "")
	for _, want := range []string{"headbbb", "baseaaa", "--head is not checked out", "restage", "tillr drain retry"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail %q missing %q", detail, want)
		}
	}
	if IsGateNonAncestorDetail(detail) {
		t.Errorf("precondition detail %q must not read as a non-ancestor detail", detail)
	}
}

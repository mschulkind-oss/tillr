package gatespans

import (
	"strings"
	"testing"
)

func TestGatePreconditionErrorClassifiesHeadRefusals(t *testing.T) {
	for _, stderr := range []string{
		"change-gate: could not judge: --head is not checked out",
		"change-gate: could not judge: --head deadbeef could not be resolved: exit status 128",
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
	} {
		if GatePreconditionError(tc.stderr, tc.triage) {
			t.Errorf("GatePreconditionError(%q, %q) = true, want false", tc.stderr, tc.triage)
		}
	}
}

func TestGatePreconditionDetailNamesHeadAndRemedy(t *testing.T) {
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

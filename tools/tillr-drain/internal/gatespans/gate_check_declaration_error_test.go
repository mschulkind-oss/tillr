package gatespans

import (
	"strings"
	"testing"
)

func TestGateCheckDeclarationError(t *testing.T) {
	t.Parallel()

	declarationLine := "tillr-gate checks: could not judge: check declaration /t/checks/heavy.json: timeout_ms is required for tier heavy"
	cases := []struct {
		name   string
		stderr string
		triage string
		want   bool
	}{
		{name: "stderr refusal", stderr: declarationLine + "\n", want: true},
		{name: "triage refusal", triage: strings.ToUpper(declarationLine) + "\n", want: true},
		{name: "signal kill ignored", stderr: declarationLine + "\nkilled by a signal: terminated\n", want: false},
		{name: "unrelated could-not-judge", stderr: "tillr-gate checks: could not judge: missing --logs argument\n", want: false},
		{name: "empty", want: false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := GateCheckDeclarationError(tc.stderr, tc.triage); got != tc.want {
				t.Fatalf("GateCheckDeclarationError(%q, %q) = %v, want %v", tc.stderr, tc.triage, got, tc.want)
			}
		})
	}
}

func TestGateCheckDeclarationDetailNamesLineHeadAndRemedy(t *testing.T) {
	t.Parallel()

	headSHA := "2222222222222222222222222222222222222222"
	line := "tillr-gate checks: could not judge: check declaration /t/checks/heavy.json: timeout_ms is required for tier heavy"
	got := GateCheckDeclarationDetail(headSHA, "noise\n"+line+"\n", "")
	for _, want := range []string{headSHA, "timeout_ms is required for tier heavy", "rebase", "restage"} {
		if !strings.Contains(got, want) {
			t.Errorf("detail %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "installed-gate") {
		t.Errorf("detail %q must not name an installed-gate fault", got)
	}
}

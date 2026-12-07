package gatespans

import (
	"strings"
	"testing"
)

func TestGateNonAncestorError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		stderr string
		triage string
		want   bool
	}{
		{
			name:   "exact stderr",
			stderr: "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: exit status 1\n",
			want:   true,
		},
		{
			name:   "case insensitive in triage",
			triage: "TILLR-GATE CHECKS: COULD NOT JUDGE: --BASE MUST RESOLVE TO AN ANCESTOR OF --HEAD\n",
			want:   true,
		},
		{
			name:   "signal kill in stderr ignored",
			stderr: "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head\nkilled by a signal: terminated\n",
			want:   false,
		},
		{
			name:   "signal kill in triage ignored",
			stderr: "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head\n",
			triage: "process was Killed By A Signal (SIGKILL)\n",
			want:   false,
		},
		{
			name:   "unrelated error",
			stderr: "the disk is full\n",
			triage: "exit status 4\n",
			want:   false,
		},
		{
			name: "empty",
			want: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := GateNonAncestorError(tc.stderr, tc.triage); got != tc.want {
				t.Fatalf("GateNonAncestorError(%q, %q) = %v, want %v", tc.stderr, tc.triage, got, tc.want)
			}
		})
	}
}

func TestGateNonAncestorDetail(t *testing.T) {
	t.Parallel()

	baseSHA := "1111111111111111111111111111111111111111"
	headSHA := "2222222222222222222222222222222222222222"
	errLine := "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: exit status 1"
	stderr := "some prefix\n" + errLine + "\nsome suffix\n"

	got := GateNonAncestorDetail(baseSHA, headSHA, stderr, "")
	gotAgain := GateNonAncestorDetail(baseSHA, headSHA, stderr, "")
	if got != gotAgain {
		t.Fatalf("GateNonAncestorDetail not deterministic:\n1: %s\n2: %s", got, gotAgain)
	}
	for _, want := range []string{baseSHA, headSHA, errLine, "restage", "tillr drain retry"} {
		if !strings.Contains(got, want) {
			t.Errorf("detail %q missing %q", got, want)
		}
	}
	if !IsGateNonAncestorDetail(got) {
		t.Errorf("IsGateNonAncestorDetail(%q) = false, want true", got)
	}
	if IsGateNonAncestorDetail("the gate program could not start against this candidate: missing") {
		t.Error("IsGateNonAncestorDetail matched unrelated detail")
	}
}

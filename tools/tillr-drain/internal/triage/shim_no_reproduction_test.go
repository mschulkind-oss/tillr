package triage

import "testing"

// TestNoShimReproductionDistinguishesDerivableCommands answers whether a tooling obstacle has no
// shim-compatible reproduction: an unclassified command whose evidence names no failing package
// and that no gate check covers has none, while a command the shim proves safe, or whose evidence
// names a package the shim reproduces, has one.
func TestNoShimReproductionDistinguishesDerivableCommands(t *testing.T) {
	t.Parallel()
	root := unreadScriptFixture(t)
	cases := []struct {
		name     string
		command  string
		evidence string
		want     bool
	}{
		{"external script with no failing package", "./scripts/test.py", "ssh: connect to host timed out", true},
		{"external script whose evidence names a reproducible package", "./scripts/test.py", unreadScriptEvidence, false},
		{"shim-proven command is always reproducible", "ls scripts", "no such file", false},
		{"whole-suite go test files its targeted defect", "go test ./drain/...", "panic: timed out", false},
	}
	for _, c := range cases {
		if got := NoShimReproduction(root, c.command, c.evidence); got != c.want {
			t.Errorf("%s: NoShimReproduction(%q) = %v, want %v", c.name, c.command, got, c.want)
		}
	}
}

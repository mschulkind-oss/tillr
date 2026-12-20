package triage

import (
	"testing"
)

// provenFixture is a ceilingFixture repository with a justfile and a makefile the proven-command
// cases run. The justfile's recipes cover a plain body, a missing dependency, a leftover
// interpolation, and a non-shell shebang; the makefile holds one explicit rule, one `!=` variable,
// and one `$(shell ...)` variable.
func provenFixture(t *testing.T) string {
	t.Helper()
	return ceilingFixture(t, "", map[string]int{"small": 3}, map[string]string{
		"justfile": "check:\n    echo ok\n\n" +
			"deps: missing-dep\n    echo ok\n\n" +
			"interp arg:\n    echo {{arg}} {{missing}}\n\n" +
			"pyshebang:\n    #!/usr/bin/env python3\n    print(1)\n",
		"Makefile": "all:\n\techo ok\n",
		"dyn.mk":   "X != date\nall:\n\techo $(X)\n",
		"shell.mk": "Y := $(shell date)\nall:\n\techo $(Y)\n",
	})
}

// TestClassifyShimCommandProvenPaths checks the shim-proven classification of the paths the
// classifier must not accept, and of the commands that stay proven exactly.
func TestClassifyShimCommandProvenPaths(t *testing.T) {
	t.Parallel()
	root := provenFixture(t)
	cases := []struct {
		name         string
		command      string
		unclassified bool
	}{
		// c1: find is not a proven utility.
		{"find is unclassified", "find . -name '*.go'", true},
		// c2: a command substitution is not known until it runs.
		{"command substitution is unclassified", "echo $(ls)", true},
		{"backtick substitution is unclassified", "echo `ls`", true},
		// c3: go test is proven only in a known directory under root, without -toolexec or a non-true -exec.
		{"targeted go test is proven", "go -C tools/fixmod test ./small", false},
		{"go test with -exec true is proven", "go -C tools/fixmod test -exec true ./small", false},
		{"go test with -toolexec is unclassified", "go -C tools/fixmod test -toolexec x ./small", true},
		{"go test with -exec other than true is unclassified", "go -C tools/fixmod test -exec 'sh -c x' ./small", true},
		{"go test -C outside root is unclassified", "go -C ../outside test ./small", true},
		// c4: just -c, --command, --evaluate, out-of-root -f/-d, unresolved deps, leftover interpolation, non-shell shebang.
		{"just -c is unclassified", "just -c ls", true},
		{"just --command is unclassified", "just --command ls", true},
		{"just --evaluate is unclassified", "just --evaluate", true},
		{"just -f outside root is unclassified", "just -f /etc/justfile check", true},
		{"just -d outside root is unclassified", "just -d /etc check", true},
		{"just with an unresolved dependency is unclassified", "just deps", true},
		{"just with a leftover interpolation is unclassified", "just interp x", true},
		{"just with a non-shell shebang is unclassified", "just pyshebang", true},
		{"just with a plain recipe is proven", "just check", false},
		// c6: make dynamic state and targets without an explicit rule are unclassified.
		{"make with a != variable is unclassified", "make -f dyn.mk all", true},
		{"make with a $(shell) variable is unclassified", "make -f shell.mk all", true},
		{"make target with no explicit rule is unclassified", "make nope", true},
		{"make with an explicit rule is proven", "make all", false},
		// c7: proven-safe commands stay exact.
		{"ls is proven", "ls scripts", false},
		{"echo is proven", "echo hi", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			whole, unclassified := ClassifyShimCommand(root, c.command)
			if whole {
				t.Errorf("ClassifyShimCommand(%q) reports a whole-suite run, want none", c.command)
			}
			if unclassified != c.unclassified {
				t.Errorf("ClassifyShimCommand(%q) unclassified = %v, want %v", c.command, unclassified, c.unclassified)
			}
		})
	}
}

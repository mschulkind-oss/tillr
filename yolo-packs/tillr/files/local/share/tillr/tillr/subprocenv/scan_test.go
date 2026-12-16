package subprocenv

import (
	"os"
	"path/filepath"
	"testing"
)

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func rulesOf(t *testing.T, root string) map[string]int {
	t.Helper()
	findings, err := ScanModule(root)
	if err != nil {
		t.Fatalf("ScanModule: %v", err)
	}
	out := map[string]int{}
	for _, f := range findings {
		out[f.Rule]++
	}
	return out
}

func TestScanFlagsRawEnvironAndAlias(t *testing.T) {
	root := writeModule(t, map[string]string{
		"a/a.go": `package a
import "os"
func f() []string { return append(os.Environ(), "X=1") }
`,
		"b/b.go": `package b
import ambient "os"
func g() []string { return ambient.Environ() }
`,
	})
	got := rulesOf(t, root)
	if got[RuleRawOSEnviron] != 2 {
		t.Fatalf("raw-os-environ findings = %d, want 2", got[RuleRawOSEnviron])
	}
}

func TestScanFlagsCmdEnvAssignAndLiteral(t *testing.T) {
	root := writeModule(t, map[string]string{
		"c/c.go": `package c
import "os/exec"
func f() *exec.Cmd {
	cmd := exec.Command("git")
	cmd.Env = []string{"A=1"}
	return cmd
}
func g() *exec.Cmd { return &exec.Cmd{Path: "x", Env: []string{"A=1"}} }
`,
	})
	got := rulesOf(t, root)
	if got[RuleDirectCmdEnvAssign] != 1 {
		t.Fatalf("assign findings = %d, want 1", got[RuleDirectCmdEnvAssign])
	}
	if got[RuleDirectCmdEnvLiteral] != 1 {
		t.Fatalf("literal findings = %d, want 1", got[RuleDirectCmdEnvLiteral])
	}
}

func TestScanFlagsHelperReturnedCmdInSiblingFile(t *testing.T) {
	root := writeModule(t, map[string]string{
		"d/a.go": `package d
import "os/exec"
func run() error { return exec.Command("true").Run() }
`,
		"d/b.go": `package d
func helper() *exec.Cmd { return nil }
func g() {
	cmd := helper()
	cmd.Env = []string{"A=1"}
}
`,
	})
	if got := rulesOf(t, root); got[RuleDirectCmdEnvAssign] != 1 {
		t.Fatalf("helper-returned assign findings = %d, want 1", got[RuleDirectCmdEnvAssign])
	}
}

func TestScanNegativeControls(t *testing.T) {
	root := writeModule(t, map[string]string{
		// Test files are exempt.
		"n/n_test.go": `package n
import ("os"; "os/exec")
func f() { _ = os.Environ(); c := exec.Command("x"); c.Env = nil }
`,
		// Builder package is exempt.
		"subprocenv/s.go": `package subprocenv
import "os"
func f() []string { return os.Environ() }
`,
		// Non-exec.Cmd struct fields are not findings.
		"n/settings.go": `package n
type Lanes struct{ Env []string }
type Trunk struct{ Env []string }
type Cfg struct{ Lanes Lanes }
func apply(c *Cfg, env []string) {
	c.Lanes.Env = env
}
`,
		"n/trunk.go": `package n
import (
	"os/exec"
	"example.com/land"
)
type Trunk struct{ Env []string }
func use(root string) error {
	trunk, err := land.OpenTrunk(root)
	if err != nil {
		return err
	}
	trunk.Env = []string{"A=1"}
	_ = exec.Command("x")
	return nil
}
`,
	})
	if findings, err := ScanModule(root); err != nil || len(findings) != 0 {
		t.Fatalf("negative controls flagged: %v (err %v)", findings, err)
	}
}

func TestScanReturnsParseErrors(t *testing.T) {
	root := writeModule(t, map[string]string{"bad/bad.go": "package bad\nfunc {"})
	if _, err := ScanModule(root); err == nil {
		t.Fatal("expected parse error, got none")
	}
}

func TestScanFlagsFailOpenCmdEnvSites(t *testing.T) {
	cases := map[string]string{
		"method-returned": `package m
import ("os/exec"; "os")
type S struct{}
func (s *S) stepCommand() *exec.Cmd { return exec.Command("x") }
func (s *S) run() {
	cmd := s.stepCommand()
	cmd.Env = os.Environ()
}
`,
		"var-decl": `package m
import "os/exec"
func run() {
	var cmd *exec.Cmd
	cmd = exec.Command("x")
	cmd.Env = []string{"A=1"}
}
`,
		"address-of-literal": `package m
import "os/exec"
func run() {
	cmd := &exec.Cmd{}
	cmd.Env = []string{"A=1"}
}
`,
		"closure-param": `package m
import "os/exec"
var run = func(cmd *exec.Cmd) { cmd.Env = nil }
`,
		"multi-lhs-not-first": `package m
import "os/exec"
func mk() (int, *exec.Cmd) { return 0, nil }
func run() {
	n, cmd := mk()
	_ = n
	cmd.Env = nil
}
`,
		"package-level-var": `package m
import "os/exec"
var cmd = exec.Command("x")
func run() { cmd.Env = nil }
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			root := writeModule(t, map[string]string{"m/m.go": src})
			if got := rulesOf(t, root); got[RuleDirectCmdEnvAssign] == 0 {
				t.Fatalf("%s: no direct-cmd-env-assign finding (got %v)", name, got)
			}
		})
	}
}

func TestScanAllowsProvenNonCmdBindings(t *testing.T) {
	root := writeModule(t, map[string]string{
		"p/p.go": `package p
import (
	"os/exec"
	"example.com/land"
)
type Request struct{ Env []string }
type gateSpec struct{ Env []string }
func use(root string) error {
	_ = exec.Command("x")
	req := Request{}
	req.Env = nil
	spec := &gateSpec{}
	spec.Env = nil
	trunk, err := land.OpenTrunk(root)
	if err != nil {
		return err
	}
	trunk.Env = nil
	return nil
}
`,
	})
	if findings, err := ScanModule(root); err != nil || len(findings) != 0 {
		t.Fatalf("proven non-Cmd bindings flagged: %v (err %v)", findings, err)
	}
}

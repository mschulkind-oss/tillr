package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTestEnvLintAllowsTestMainAndTSetenvTChdir(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	base := f.git("rev-parse", "HEAD")

	writeRepoTestFile(t, f.repo, "pkg/good_test.go", `package pkg

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	_ = os.Setenv("GLOBAL_KEY", "1")
	_ = os.Unsetenv("OLD_KEY")
	_ = os.Chdir("/tmp")
	os.Exit(m.Run())
}

func TestUsesTestingHelpers(t *testing.T) {
	t.Setenv("SCOPED_KEY", "2")
	t.Chdir(t.TempDir())
	// os.Setenv in a comment must be ignored.
	_ = "os.Unsetenv"
}
`)
	// Production .go files are not *_test.go and must not be linted.
	writeRepoTestFile(t, f.repo, "pkg/prod.go", `package pkg

import "os"

func configure() {
	_ = os.Setenv("PROD", "1")
	_ = os.Chdir("/tmp")
}
`)
	head := f.commit()

	if code, out, errOut := f.check("test-env-lint", base, head); code != 0 {
		t.Fatalf("expected pass (code 0), got %d: out=%s err=%s", code, out, errOut)
	}
}

func TestTestEnvLintRefusesInitTestAndHelperCalls(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	base := f.git("rev-parse", "HEAD")

	writeRepoTestFile(t, f.repo, "pkg/bad_test.go", `package pkg

import (
	"os"
	osalias "os"
	"testing"
)

func init() {
	_ = os.Setenv("INIT_KEY", "1")
}

func init() {
	_ = os.Chdir("/tmp")
}

func helperMutatesEnv() {
	_ = os.Unsetenv("HELPER_KEY")
}

func TestMutatesProcessGlobals(t *testing.T) {
	_ = os.Setenv("TEST_KEY", "2")
	_ = osalias.Unsetenv("ALIAS_KEY")
	_ = os.Chdir("/var/tmp")
	helperMutatesEnv()
}
`)
	head := f.commit()

	code, out, errOut := f.check("test-env-lint", base, head)
	if code != 1 {
		t.Fatalf("expected failure (code 1), got %d: out=%s err=%s", code, out, errOut)
	}

	for _, want := range []string{
		"pkg/bad_test.go",
		"init:",
		"helperMutatesEnv:",
		"TestMutatesProcessGlobals:",
		`os.Setenv("INIT_KEY", "1")`,
		`os.Chdir("/tmp")`,
		`os.Unsetenv("HELPER_KEY")`,
		`os.Setenv("TEST_KEY", "2")`,
		`osalias.Unsetenv("ALIAS_KEY")`,
		`os.Chdir("/var/tmp")`,
		"t.Setenv/t.Chdir",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestTestEnvLintDiffScopingIgnoresUntouchedDebt(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)

	legacySrc := `package pkg

import (
	"os"
	"testing"
)

func init() {
	_ = os.Setenv("LEGACY_INIT", "1")
}

func TestLegacyEnv(t *testing.T) {
	_ = os.Setenv("LEGACY_TEST", "1")
	_ = os.Unsetenv("LEGACY_UNSET")
	_ = os.Chdir("/tmp")
}
`
	writeRepoTestFile(t, f.repo, "pkg/legacy_test.go", legacySrc)
	writeRepoTestFile(t, f.repo, "pkg/untouched_test.go", `package pkg

import (
	"os"
	"testing"
)

func TestUntouchedFile(t *testing.T) {
	_ = os.Setenv("UNTOUCHED", "1")
}
`)
	base := f.commit()

	// Modifying pkg/legacy_test.go to add a clean test must not trip on untouched legacy functions.
	writeRepoTestFile(t, f.repo, "pkg/legacy_test.go", legacySrc+`
func TestCleanAddition(t *testing.T) {
	t.Setenv("CLEAN", "1")
}
`)
	cleanHead := f.commit()
	if code, out, errOut := f.check("test-env-lint", base, cleanHead); code != 0 {
		t.Fatalf("untouched legacy functions should pass: code=%d out=%s err=%s", code, out, errOut)
	}

	// Adding a new offending function in pkg/legacy_test.go flags only the new function.
	writeRepoTestFile(t, f.repo, "pkg/legacy_test.go", legacySrc+`
func TestCleanAddition(t *testing.T) {
	t.Setenv("CLEAN", "1")
}

func TestNewViolation(t *testing.T) {
	_ = os.Setenv("NEW_VIOLATION", "1")
}
`)
	badHead := f.commit()
	code, out, errOut := f.check("test-env-lint", base, badHead)
	if code != 1 {
		t.Fatalf("expected failure on new violation, got %d: out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(out, "TestNewViolation") || !strings.Contains(out, `os.Setenv("NEW_VIOLATION", "1")`) {
		t.Fatalf("expected TestNewViolation in output:\n%s", out)
	}
	for _, untouched := range []string{"LEGACY_INIT", "TestLegacyEnv", "TestUntouchedFile", "TestCleanAddition"} {
		if strings.Contains(out, untouched) {
			t.Fatalf("untouched %q should not be flagged:\n%s", untouched, out)
		}
	}

	// Deleting a file with legacy debt must pass cleanly.
	if err := os.Remove(filepath.Join(f.repo, "pkg", "untouched_test.go")); err != nil {
		t.Fatal(err)
	}
	delHead := f.commit()
	if code, out, errOut := f.check("test-env-lint", badHead, delHead); code != 0 {
		t.Fatalf("deleting a *_test.go file should pass: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestTestEnvLintDeclFastPathAndFallback(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "test-env-lint.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decl struct {
		Command []string `json:"command"`
		Tools   []string `json:"tools"`
	}
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatal(err)
	}
	if len(decl.Command) < 2 {
		t.Fatalf("unexpected test-env-lint command: %v", decl.Command)
	}
	for _, arg := range decl.Command {
		if strings.Contains(arg, "repo-gate") {
			t.Fatalf("test-env-lint command must not invoke repo-gate directly: %v", decl.Command)
		}
	}
	for _, tool := range decl.Tools {
		if tool == "go" {
			t.Fatalf("test-env-lint tools must not require go: %v", decl.Tools)
		}
	}

	// Copy test-env-lint.sh into an isolated directory WITHOUT repo-gate to prove the
	// fast path never invokes repo-gate when no changed *_test.go can violate the rule.
	scriptBytes, err := os.ReadFile(filepath.Join(root, "tools", "gate", "test-env-lint.sh"))
	if err != nil {
		t.Fatal(err)
	}
	isolatedDir := t.TempDir()
	isolatedScript := filepath.Join(isolatedDir, "test-env-lint.sh")
	if err := os.WriteFile(isolatedScript, scriptBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	runIsolated := func(repoDir, base, head string) (int, string, string) {
		t.Helper()
		cmd := exec.Command("sh", isolatedScript, base, head)
		cmd.Dir = repoDir
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("run isolated test-env-lint.sh: %v", err)
			}
		}
		return code, stdout.String(), stderr.String()
	}

	f := newChangeFixture(t, true)
	base := f.git("rev-parse", "HEAD")

	// Non-test Go file, clean *_test.go without Setenv/Unsetenv/Chdir, and excluded paths
	// must all pass on the fast path without repo-gate.
	writeRepoTestFile(t, f.repo, "pkg/prod.go", "package pkg\nimport \"os\"\nfunc f() { _ = os.Setenv(\"A\", \"1\") }\n")
	writeRepoTestFile(t, f.repo, "pkg/clean_test.go", "package pkg\nimport \"testing\"\nfunc TestClean(t *testing.T) {}\n")
	writeRepoTestFile(t, f.repo, ".forks/x/bad_test.go", "package x\nimport \"os\"\nfunc init() { _ = os.Setenv(\"X\", \"1\") }\n")
	writeRepoTestFile(t, f.repo, "yolo-packs/p/files/bad_test.go", "package p\nimport \"os\"\nfunc init() { _ = os.Setenv(\"P\", \"1\") }\n")
	head := f.commit()

	if code, out, errOut := runIsolated(f.repo, base, head); code != 0 {
		t.Fatalf("expected fast-path pass without repo-gate, got %d: out=%s err=%s", code, out, errOut)
	}

	// A test that imports "os" but only calls t.Setenv/t.Chdir cannot hold a raw os call,
	// so it must also pass without building or running repo-gate.
	writeRepoTestFile(t, f.repo, "pkg/tsetenv_test.go", "package pkg\nimport (\n\t\"os\"\n\t\"testing\"\n)\nfunc TestT(t *testing.T) {\n\t_ = os.Getenv(\"A\")\n\tt.Setenv(\"A\", \"1\")\n\tt.Chdir(\".\")\n}\n")
	head = f.commit()
	if code, out, errOut := runIsolated(f.repo, base, head); code != 0 {
		t.Fatalf("expected fast-path pass for t.Setenv with os import, got %d: out=%s err=%s", code, out, errOut)
	}

	// Invalid args must return exit code 4.
	if code, _, _ := runIsolated(f.repo, base, "-bad"); code != 4 {
		t.Fatalf("expected exit 4 on invalid rev, got %d", code)
	}

	// When a changed *_test.go imports "os" and mentions Setenv, the real declaration
	// falls back to repo-gate and catches violations.
	writeRepoTestFile(t, f.repo, "pkg/bad_test.go", `package pkg

import (
	"os"
	"testing"
)

func TestBad(t *testing.T) {
	_ = os.Setenv("BAD", "1")
}
`)
	badHead := f.commit()
	args := append([]string{}, decl.Command...)
	if args[0] == "sh" && len(args) >= 2 && !filepath.IsAbs(args[1]) && args[1] != "-c" {
		args[1] = filepath.Join(root, filepath.FromSlash(args[1]))
	}
	args = append(args, head, badHead)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = f.repo
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 1 {
		t.Fatalf("expected exit 1 on violation via decl, got err=%v out=%s errOut=%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `os.Setenv("BAD", "1")`) {
		t.Fatalf("expected violation in output:\n%s", stdout.String())
	}
}

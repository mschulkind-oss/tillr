package main

import (
	"os"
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

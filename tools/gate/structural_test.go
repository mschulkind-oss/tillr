package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/testbudgets"
)

func writeRepoTestFile(t *testing.T, repo, relPath, content string) {
	t.Helper()
	full := filepath.Join(repo, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStructuralChecksModesAndDiffScoping(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)

	// Base commit has pre-existing debt in TestLegacySleep, TestLegacyBuild, and TestLegacySerial.
	legacySrc := `package pkg

import (
	"os/exec"
	"testing"
	"time"
)

func TestLegacySleep(t *testing.T) {
	time.Sleep(10 * time.Millisecond)
}

func TestLegacyBuild(t *testing.T) {
	_ = exec.Command("go", "build", ".")
}

func TestLegacySerial(t *testing.T) {
	_ = t.Name()
}
`
	writeRepoTestFile(t, f.repo, "pkg/legacy_test.go", legacySrc)
	baseWithDebt := f.commit()

	// 1. off mode: adding new sleep/build/serial in TestNew does not block or report.
	writeRepoTestFile(t, f.repo, "config/tillr/gate-policy.json", `{
		"test_budgets": {
			"structural": {
				"forbid_explicit_sleep": {"mode": "off"},
				"forbid_redundant_builds": {"mode": "off"},
				"require_parallel_tests": {"mode": "off"}
			}
		}
	}`)
	modifiedLegacy := legacySrc + `
func TestNewViolations(t *testing.T) {
	time.Sleep(5 * time.Millisecond)
	<-time.After(5 * time.Millisecond)
	_ = exec.Command("go", "build", ".")
}
`
	writeRepoTestFile(t, f.repo, "pkg/legacy_test.go", modifiedLegacy)
	offHead := f.commit()
	if code, out, errOut := f.check("elapsed-time", baseWithDebt, offHead); code != 0 {
		t.Fatalf("off mode should pass: code=%d out=%s err=%s", code, out, errOut)
	}

	// 2. profile mode: default require_parallel_tests is profile, explicit sleep & build in profile mode do not block.
	writeRepoTestFile(t, f.repo, "config/tillr/gate-policy.json", `{
		"test_budgets": {
			"structural": {
				"forbid_explicit_sleep": {"mode": "profile"},
				"forbid_redundant_builds": {"mode": "profile"}
			}
		}
	}`)
	profileHead := f.commit()
	if code, out, errOut := f.check("elapsed-time", baseWithDebt, profileHead); code != 0 {
		t.Fatalf("profile mode should not block: code=%d out=%s err=%s", code, out, errOut)
	}
	tbProfile, _, err := testbudgets.ReadRepo(f.repo)
	if err != nil {
		t.Fatal(err)
	}
	profFindings, err := structuralFindingsForDiff(f.repo, baseWithDebt, profileHead, tbProfile)
	if err != nil {
		t.Fatal(err)
	}
	if len(profFindings) != 4 {
		t.Fatalf("expected 4 profile findings (2 sleep, 1 build, 1 serial) only on TestNewViolations, got %d: %+v", len(profFindings), profFindings)
	}
	for _, pf := range profFindings {
		if pf.Symbol != "TestNewViolations" {
			t.Fatalf("untouched legacy function %q should be ignored, got %+v", pf.Symbol, pf)
		}
		if pf.Severity != "profile" {
			t.Fatalf("expected severity=profile, got %+v", pf)
		}
	}

	// 3. block mode: blocks only TestNewViolations, ignores untouched TestLegacy*, prints rule, file, symbol, construct, remedy.
	writeRepoTestFile(t, f.repo, "config/tillr/gate-policy.json", `{
		"test_budgets": {
			"structural": {
				"forbid_explicit_sleep": {"mode": "block"},
				"forbid_redundant_builds": {"mode": "block"},
				"require_parallel_tests": {"mode": "block", "packages": ["pkg"]}
			}
		}
	}`)
	blockHead := f.commit()
	code, out, errOut := f.check("elapsed-time", baseWithDebt, blockHead)
	if code != 1 {
		t.Fatalf("block mode should fail: code=%d out=%s err=%s", code, out, errOut)
	}
	for _, want := range []string{
		"forbid_explicit_sleep",
		"forbid_redundant_builds",
		"require_parallel_tests",
		"pkg/legacy_test.go",
		"TestNewViolations",
		"time.Sleep(5 * time.Millisecond)",
		"<-time.After(5 * time.Millisecond)",
		`exec.Command("go", "build", ".")`,
		"missing t.Parallel()",
		"tools/gate-timing-declarations.json",
		"sync.Once",
		"tillr:serial",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("block output missing %q:\n%s", want, out)
		}
	}
	for _, untouched := range []string{"TestLegacySleep", "TestLegacyBuild", "TestLegacySerial"} {
		if strings.Contains(out, untouched) {
			t.Fatalf("untouched function %q should not be flagged:\n%s", untouched, out)
		}
	}
}

func TestStructuralChecksHonorAllowlistSyncOnceTestMainAndOptOut(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	writeRepoTestFile(t, f.repo, "config/tillr/gate-policy.json", `{
		"test_budgets": {
			"structural": {
				"forbid_explicit_sleep": {"mode": "block"},
				"forbid_redundant_builds": {"mode": "block"},
				"require_parallel_tests": {"mode": "block", "packages": ["optedin"], "opt_out_marker": "tillr:serial"}
			}
		}
	}`)

	// optedout package is not in packages: ["optedin"], so serial tests are allowed there.
	writeRepoTestFile(t, f.repo, "optedout/foo_test.go", `package optedout

import "testing"

func TestSerialAllowedOutsidePrefix(t *testing.T) {
	t.Setenv("FOO", "bar")
}
`)

	// optedin package exercises: TestMain build, sync.Once build, declared sleep, tillr:serial, t.Parallel(), and select case <-time.After(hangGuard).
	writeRepoTestFile(t, f.repo, "optedin/ok_test.go", `package optedin

import (
	"os/exec"
	"sync"
	"testing"
	"time"
)

const hangGuard = 5 * time.Minute

var buildOnce sync.Once

func TestMain(m *testing.M) {
	_ = exec.Command("go", "build", ".")
}

// tillr:serial mutates process-wide env
func TestOptedOutSerial(t *testing.T) {
	t.Parallel() // even without this, tillr:serial opts out
	buildOnce.Do(func() {
		_ = exec.Command("go", "test", "-c", ".")
	})
}

// tillr:serial uses shared global
func TestSerialWithMarkerOnly(t *testing.T) {
	ch := make(chan struct{})
	select {
	case <-ch:
	case <-time.After(hangGuard):
		t.Fatal("timeout")
	}
}

func TestDeclaredSleep(t *testing.T) {
	t.Parallel()
	time.Sleep(10 * time.Millisecond)
}
`)
	writeRepoTestFile(t, f.repo, "tools/gate-timing-declarations.json", `{
  "declarations": [
    {
      "file": "optedin/ok_test.go",
      "snippet": "time.Sleep(10 * time.Millisecond)",
      "kind": "liveness",
      "reason": "fixture declared sleep",
      "repair": "replace with channel signal"
    }
  ]
}
`)
	okHead := f.commit()
	if code, out, errOut := f.check("elapsed-time", f.base, okHead); code != 0 {
		t.Fatalf("expected clean pass with allowlist, TestMain, sync.Once, tillr:serial, and package filter: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestElapsedTimeMatchesDeclaredSleepOutsideChangedFunctions(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	writeRepoTestFile(t, f.repo, "config/tillr/gate-policy.json", `{
		"test_budgets": {"structural": {"forbid_explicit_sleep": {"mode": "block"}}}
	}`)
	const file = "pkg/legacy_test.go"
	const legacy = `package pkg
import (
	"testing"
	"time"
)
func TestLegacy(t *testing.T) {
	time.Sleep(25 * time.Millisecond)
	time.Sleep(time.Second)
}
`
	writeRepoTestFile(t, f.repo, file, legacy)
	beforeDeclaration := f.commit()
	writeRepoTestFile(t, f.repo, timingDeclarationsPath, `{"declarations": [{
		"file": "pkg/legacy_test.go", "snippet": "time.Sleep(25 * time.Millisecond)",
		"kind": "backlog", "reason": "legacy poll", "repair": "wait on a channel"
	}]}`)
	base := f.commit()
	if code, out, errOut := f.check("elapsed-time", beforeDeclaration, base); code != 0 {
		t.Fatalf("declaration-only edit: code=%d out=%s err=%s", code, out, errOut)
	}
	const unrelated = `func TestOther(t *testing.T) { t.Parallel() }`
	writeRepoTestFile(t, f.repo, file, legacy+unrelated)
	head := f.commit()
	if code, out, errOut := f.check("elapsed-time", base, head); code != 0 {
		t.Fatalf("unrelated edit: code=%d out=%s err=%s", code, out, errOut)
	}

	// The exact line still exists, but a comment is not a structural hit.
	commented := strings.Replace(legacy, "\ttime.Sleep(25 * time.Millisecond)\n\ttime.Sleep(time.Second)", `/*
	time.Sleep(25 * time.Millisecond)
*/`, 1)
	writeRepoTestFile(t, f.repo, file, commented+unrelated)
	if code, out, errOut := f.check("elapsed-time", head, f.commit()); code != 1 || !strings.Contains(out, staleTimingPrefix) {
		t.Fatalf("commented sleep: code=%d out=%s err=%s", code, out, errOut)
	}
}

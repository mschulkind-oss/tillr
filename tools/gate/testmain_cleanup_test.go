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

func writeTestMainProbeStub(t *testing.T, repo, markerPath string) {
	t.Helper()
	writeRepoTestFile(t, repo, "tests/tillr-testmain_test.go", `package cleanup_test

import (
	"os"
	"testing"
)

func TestRepositoryTestMainCleanup(t *testing.T) {
	if p := os.Getenv("TESTMAIN_MARKER"); p != "" {
		if err := os.WriteFile(p, []byte("ran\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("FAIL_TESTMAIN") == "1" {
		t.Fatal("simulated TestMain cleanup failure")
	}
}
`)
	_ = markerPath
}

func TestTestMainCleanupTriggersOnTestMainAndSelfEdits(t *testing.T) {
	t.Parallel()
	f := newChangeFixture(t, true)
	marker := filepath.Join(t.TempDir(), "ran.marker")
	f.setEnv("TESTMAIN_MARKER", marker)

	writeTestMainProbeStub(t, f.repo, marker)
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/plain_test.go", `package sample

import "testing"

func TestPlain(t *testing.T) {}
`)
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/main_test.go", `package sample

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
`)
	base := f.commit()

	// 1. Editing a *_test.go without TestMain must not run TestRepositoryTestMainCleanup.
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/plain_test.go", `package sample

import "testing"

func TestPlain(t *testing.T) { _ = 1 }
`)
	plainHead := f.commit()
	if code, out, errOut := f.check("testmain-cleanup", base, plainHead); code != 0 {
		t.Fatalf("plain test edit: exit %d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("plain test edit unexpectedly ran TestRepositoryTestMainCleanup")
	}

	// 2. Editing a *_test.go that defines func TestMain must run TestRepositoryTestMainCleanup.
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/main_test.go", `package sample

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	os.Exit(code)
}
`)
	tmHead := f.commit()
	if code, out, errOut := f.check("testmain-cleanup", plainHead, tmHead); code != 0 {
		t.Fatalf("TestMain edit (pass): exit %d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("TestMain edit did not run TestRepositoryTestMainCleanup: %v", err)
	}

	// When TestRepositoryTestMainCleanup fails, testmain-cleanup must fail with exit 1.
	_ = os.Remove(marker)
	f.setEnv("FAIL_TESTMAIN", "1")
	code, out, errOut := f.check("testmain-cleanup", plainHead, tmHead)
	if code != 1 {
		t.Fatalf("TestMain edit (fail): exit %d, want 1; out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(out, "testmain-cleanup: triggered by tools/tillr-sample/main_test.go") {
		t.Fatalf("missing trigger message in output:\n%s", out)
	}
	f.setEnv("FAIL_TESTMAIN", "")

	// 3. Removing TestMain from a *_test.go file must still trigger the check.
	_ = os.Remove(marker)
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/main_test.go", `package sample

import "testing"

func TestNoMoreMain(t *testing.T) {}
`)
	rmHead := f.commit()
	if code, out, errOut := f.check("testmain-cleanup", tmHead, rmHead); code != 0 {
		t.Fatalf("TestMain removal: exit %d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("TestMain removal did not run TestRepositoryTestMainCleanup: %v", err)
	}

	// 4. Editing tests/tillr-testmain_test.go itself must trigger the check.
	_ = os.Remove(marker)
	writeRepoTestFile(t, f.repo, "tests/tillr-testmain_test.go", `package cleanup_test

import (
	"os"
	"testing"
)

func TestRepositoryTestMainCleanup(t *testing.T) {
	if p := os.Getenv("TESTMAIN_MARKER"); p != "" {
		if err := os.WriteFile(p, []byte("self\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
`)
	selfHead := f.commit()
	if code, out, errOut := f.check("testmain-cleanup", rmHead, selfHead); code != 0 {
		t.Fatalf("self edit: exit %d out=%s err=%s", code, out, errOut)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("tests/tillr-testmain_test.go edit did not run TestRepositoryTestMainCleanup: %v", err)
	}
}

func TestTestMainCleanupSelectedInPreGateChangeGate(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	runner := buildTillrGateForTest(t, root)
	f := newChangeFixture(t, true)
	marker := filepath.Join(t.TempDir(), "pregate.marker")

	// Stage the real testmain-cleanup declaration and repo-gate binary in the fixture repo.
	declBytes, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "testmain-cleanup.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeRepoTestFile(t, f.repo, "tools/gate/checks/testmain-cleanup.json", string(declBytes))
	binBytes, err := os.ReadFile(f.gateBin)
	if err != nil {
		t.Fatal(err)
	}
	repoGateDst := filepath.Join(f.repo, "tools", "gate", "repo-gate")
	if err := os.MkdirAll(filepath.Dir(repoGateDst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repoGateDst, binBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestMainProbeStub(t, f.repo, marker)
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/main_test.go", `package sample

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
`)
	base := f.commit()

	runPreGate := func(baseSHA, headSHA string, extraEnv ...string) (int, map[string]string, string) {
		t.Helper()
		logs := t.TempDir()
		cmd := exec.Command(f.gateBin, "change-gate", "--base", baseSHA, "--head", headSHA, "--runner", runner, "--logs", logs)
		cmd.Dir = f.repo
		env := append([]string{}, f.env...)
		env = append(env, "TESTMAIN_MARKER="+marker)
		env = append(env, extraEnv...)
		cmd.Env = env
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				t.Fatalf("change-gate: %v", err)
			}
		}
		var envRec struct {
			Payload struct {
				Checks []struct {
					CheckID string `json:"check_id"`
					Result  string `json:"result"`
				} `json:"checks"`
			} `json:"payload"`
		}
		firstLine := strings.Split(strings.TrimSpace(stdout.String()), "\n")[0]
		if err := json.Unmarshal([]byte(firstLine), &envRec); err != nil {
			t.Fatalf("parse verdict %q: %v (stderr=%s)", stdout.String(), err, stderr.String())
		}
		got := make(map[string]string, len(envRec.Payload.Checks))
		for _, c := range envRec.Payload.Checks {
			got[c.CheckID] = c.Result
		}
		return code, got, stdout.String() + stderr.String()
	}

	// 1. Docs-only change skips testmain-cleanup in pre-gate.
	writeRepoTestFile(t, f.repo, "docs/note.md", "# Note\n")
	docsHead := f.commit()
	code, checks, out := runPreGate(base, docsHead)
	if code != 0 || checks["testmain-cleanup"] != "skipped: no changed path is read" {
		t.Fatalf("docs-only pre-gate: code=%d checks=%v out=%s", code, checks, out)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("docs-only pre-gate should not run TestRepositoryTestMainCleanup")
	}

	// 2. Modifying a TestMain file selects and runs testmain-cleanup in pre-gate.
	writeRepoTestFile(t, f.repo, "tools/tillr-sample/main_test.go", `package sample

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	os.Exit(code)
}
`)
	tmHead := f.commit()

	code, checks, out = runPreGate(docsHead, tmHead, "FAIL_TESTMAIN=1")
	if code != 1 || checks["testmain-cleanup"] != "fail" {
		t.Fatalf("TestMain pre-gate fail: code=%d checks=%v out=%s", code, checks, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("TestMain pre-gate did not execute probe: %v", err)
	}

	_ = os.Remove(marker)
	code, checks, out = runPreGate(docsHead, tmHead)
	if code != 0 || checks["testmain-cleanup"] != "pass" {
		t.Fatalf("TestMain pre-gate pass: code=%d checks=%v out=%s", code, checks, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("TestMain pre-gate pass did not execute probe: %v", err)
	}
}

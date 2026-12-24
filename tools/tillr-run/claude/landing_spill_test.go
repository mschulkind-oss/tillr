package claude

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/tmpspill"
)

func TestOfferCheckChildEnvSpillsGoTmpDirUnderTmpPressure(t *testing.T) {
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return 0, nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })
	parent := t.TempDir()
	t.Setenv(tmpspill.SpillDirEnv, filepath.Join(t.TempDir(), "spill"))

	env, cleanup, err := offerCheckChildEnv(parent)
	if err != nil {
		t.Fatalf("offerCheckChildEnv: %v", err)
	}
	spillRoot := os.Getenv(tmpspill.SpillDirEnv) + string(os.PathSeparator)
	gotGo := envValue(env, "GOTMPDIR")
	if !strings.HasPrefix(gotGo, spillRoot) {
		t.Fatalf("GOTMPDIR=%q, want a directory under %s", gotGo, spillRoot)
	}
	if info, err := os.Stat(gotGo); err != nil || !info.IsDir() {
		t.Fatalf("spill directory %q not created: %v", gotGo, err)
	}
	cleanup()
	if _, err := os.Stat(gotGo); !os.IsNotExist(err) {
		t.Fatalf("spill directory %q survived cleanup (stat err=%v)", gotGo, err)
	}
}

func TestOfferCheckChildEnvKeepsTmpWhenTmpHasRoom(t *testing.T) {
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return tmpspill.MinFreeBytes(), nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })
	parent := t.TempDir()

	env, cleanup, err := offerCheckChildEnv(parent)
	defer cleanup()
	if err != nil {
		t.Fatalf("offerCheckChildEnv: %v", err)
	}
	if got := envValue(env, "GOTMPDIR"); strings.HasPrefix(got, filepath.Join(parent, ".tillr")) {
		t.Fatalf("GOTMPDIR=%q spilled although /tmp has room", got)
	}
	if _, err := os.Stat(filepath.Join(parent, ".tillr")); !os.IsNotExist(err) {
		t.Fatalf("spill parent created although /tmp has room (stat err=%v)", err)
	}
}

// envValue returns the last value env sets for key, or "" when it is unset.
func envValue(env []string, key string) string {
	value := ""
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			value = strings.TrimPrefix(entry, prefix)
		}
	}
	return value
}

func TestOfferCheckRefusesInfraWhenNoTmpRoom(t *testing.T) {
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return 0, nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })
	f := newLandingFixture(t)
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "lint.json"), []byte(`{"id":"lint","label":"lint","scope":"tree","tier":"fast","budget_ms":5000,"command":["true"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "tools/gate/checks/lint.json")
	f.sh("git", "commit", "-qm", "add check")
	head := f.head()

	err := RunOfferChecks(OfferCheckRequest{CWD: f.repo, DurableDir: f.durable, BaseSHA: f.base, HeadSHA: head})
	var refusal *RefusalError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "infrastructure fault") {
		t.Fatalf("RunOfferChecks with no tmp room = %v, want infrastructure RefusalError", err)
	}
	if _, statErr := os.Stat(filepath.Join(f.durable, "offer-checks.jsonl")); !os.IsNotExist(statErr) {
		t.Fatalf("offer-checks.jsonl written although checks never ran (stat err=%v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(f.durable, "landing-state.json")); !os.IsNotExist(statErr) {
		t.Fatalf("infra refusal cached in landing-state.json (stat err=%v)", statErr)
	}
}

func TestOfferCheckGateDiskFullWithConfigEditIsInfraNotCached(t *testing.T) {
	prevFree := tmpspill.FreeSpaceFn
	tmpspill.FreeSpaceFn = func(string) (uint64, error) { return tmpspill.MinFreeBytes(), nil }
	t.Cleanup(func() { tmpspill.FreeSpaceFn = prevFree })
	f := newLandingFixture(t)
	checksDir := filepath.Join(f.repo, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, "lint.json"), []byte(`{"id":"lint","label":"lint","scope":"tree","tier":"fast","budget_ms":5000,"command":["true"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.sh("git", "add", "tools/gate/checks/lint.json")
	f.sh("git", "commit", "-qm", "add check")
	head := f.head()

	stubGate := filepath.Join(t.TempDir(), "tillr-gate")
	if err := os.WriteFile(stubGate, []byte("#!/bin/sh\necho 'write /tmp/x: no space left on device' >&2\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_GATE_BIN", stubGate)

	err := RunOfferChecks(OfferCheckRequest{CWD: f.repo, DurableDir: f.durable, BaseSHA: f.base, HeadSHA: head})
	var refusal *RefusalError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Error(), "infrastructure fault") || strings.Contains(refusal.Error(), "Fix the configuration") {
		t.Fatalf("RunOfferChecks with ENOSPC gate output = %v, want infrastructure RefusalError", err)
	}
	if _, statErr := os.Stat(filepath.Join(f.durable, "landing-state.json")); !os.IsNotExist(statErr) {
		t.Fatalf("ENOSPC gate refusal cached in landing-state.json (stat err=%v)", statErr)
	}
}

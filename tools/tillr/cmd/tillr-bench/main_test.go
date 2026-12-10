package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/bench"
	"github.com/mschulkind-oss/tillr/bench/benchfixture"
)

func runCLI(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestShortlistCommand(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "good"})
	r.AddRun(t, benchfixture.Run{ID: "bad", ExitCode: 2})

	code, out, errs := runCLI("shortlist", "--root", r.Root, "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var rep bench.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("json output: %v\n%s", err, out)
	}
	if len(rep.Admitted) != 1 || rep.Admitted[0].RunID != "good" || len(rep.Rejected) != 1 || rep.Rejected[0].Rule != bench.RuleFinishedOnce {
		t.Errorf("report = %+v", rep)
	}

	code, out, _ = runCLI("shortlist", "--root", r.Root)
	if code != 0 || !strings.Contains(out, "good") || !strings.Contains(out, "kind=coding") || !strings.Contains(out, "model=model-x") ||
		!strings.Contains(out, "rule 1: run.finish exit code is 2") {
		t.Errorf("text output (exit %d):\n%s", code, out)
	}
}

func TestFreezeCommand(t *testing.T) {
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "good"})
	r.AddRun(t, benchfixture.Run{ID: "bad", ExitCode: 2})
	out := t.TempDir()

	if code, so, errs := runCLI("freeze", "--root", r.Root, "--out", out, "good"); code != 0 || !strings.Contains(so, filepath.Join(out, "good")) {
		t.Fatalf("freeze exit %d: %s %s", code, so, errs)
	}
	if _, err := os.Stat(filepath.Join(out, "good", "sealed", "change.patch")); err != nil {
		t.Error(err)
	}
	if code, _, errs := runCLI("freeze", "--root", r.Root, "--out", out, "good"); code != 1 || !strings.Contains(errs, "already exists") {
		t.Errorf("second freeze: exit %d, stderr %q", code, errs)
	}
	if code, _, errs := runCLI("freeze", "--root", r.Root, "--out", out, "bad"); code != 1 || !strings.Contains(errs, "rule 1") {
		t.Errorf("rejected freeze: exit %d, stderr %q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(out, "bad")); err == nil {
		t.Error("a rejected run left a task directory")
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"shortlist"}, {"freeze", "--root", "x"}, {"freeze", "--root", "x", "--out", "y"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("run(%v) = %d, want 2", args, code)
		}
	}
}

// fakeGate is a stand-in tillr-gate: `change`, `plan` and `run` each write their --output,
// and `run` answers the verdict body it is given. It records its working directory and
// GIT_CEILING_DIRECTORIES beside the output.
func fakeGate(t *testing.T, verdictJSON string) string {
	t.Helper()
	dir := t.TempDir()
	body := verdictJSON
	if err := os.WriteFile(filepath.Join(dir, "verdict.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
sub=$1; shift
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = --output ]; then out=$2; fi
  shift
done
case "$sub" in
  run)
    pwd > "$out.cwd"
    printf '%s\n' "$GIT_CEILING_DIRECTORIES" > "$out.ceiling"
    cat "` + filepath.Join(dir, "verdict.json") + `" > "$out"
    exit 1;;
  *) echo '{}' > "$out";;
esac
`
	bin := filepath.Join(dir, "tillr-gate")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func gitIdentity(t *testing.T) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, []byte("[user]\n\tname = Replay Tester\n\temail = replay@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
}

func TestDryRunCommand(t *testing.T) {
	gitIdentity(t)
	r := benchfixture.New(t)
	r.AddRun(t, benchfixture.Run{ID: "good"})
	records := t.TempDir()
	if code, _, errs := runCLI("freeze", "--root", r.Root, "--out", records, "good"); code != 0 {
		t.Fatalf("freeze exit %d: %s", code, errs)
	}
	scratch := t.TempDir()

	pass := `{"kind":"gate.verdict","payload":{"registry_digest":"digest-1","result":"pass","checks":[{"check_id":"scratch","result":"pass"},{"check_id":"documents","result":"unavailable"}]}}`
	code, out, errs := runCLI("dry-run", "--records", records, "--scratch", scratch, "--store-bin", storeBin(t), "--gate-bin", fakeGate(t, pass))
	if code != 0 || !strings.Contains(out, "good\treproduced") || !strings.Contains(out, "check documents: not-run") {
		t.Fatalf("dry-run exit %d\nstdout: %s\nstderr: %s", code, out, errs)
	}
	var rec bench.DryRunRecord
	b, err := os.ReadFile(filepath.Join(records, "good", "dry-run.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &rec); err != nil || rec.Outcome != bench.OutcomeReproduced || !rec.TreeMatch || !rec.RegistryMatch || rec.CandidateTree != r.GatedTree {
		t.Errorf("dry-run.json = %s (%v)", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(scratch, "replay-*")); len(left) != 0 {
		t.Errorf("replay roots left behind: %v", left)
	}

	fail := `{"kind":"gate.verdict","payload":{"registry_digest":"digest-1","result":"fail","checks":[{"check_id":"go-vet","result":"fail"}]}}`
	code, out, errs = runCLI("dry-run", "--records", records, "--scratch", scratch, "--store-bin", storeBin(t), "--gate-bin", fakeGate(t, fail), "good")
	if code != 0 || !strings.Contains(out, "good\tdropped") || !strings.Contains(out, "go-vet") {
		t.Fatalf("failing dry-run exit %d\nstdout: %s\nstderr: %s", code, out, errs)
	}
	if left, _ := filepath.Glob(filepath.Join(scratch, "replay-*")); len(left) != 0 {
		t.Errorf("replay roots left behind: %v", left)
	}
}

func TestDryRunCommandUsage(t *testing.T) {
	if code, _, _ := runCLI("dry-run"); code != 2 {
		t.Errorf("dry-run without --records = %d, want 2", code)
	}
	if code, _, errs := runCLI("dry-run", "--records", filepath.Join(t.TempDir(), "absent")); code != 1 || errs == "" {
		t.Errorf("dry-run over a missing records dir = %d, stderr %q", code, errs)
	}
}

var (
	storeOnce sync.Once
	storePath string
	storeErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if storeDir != "" {
		_ = os.RemoveAll(storeDir)
	}
	os.Exit(code)
}

var storeDir string

func storeBin(t *testing.T) string {
	t.Helper()
	storeOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tillr-store-bin-")
		if err != nil {
			storeErr = err
			return
		}
		storeDir = dir
		storePath = filepath.Join(dir, "tillr-store")
		if out, err := exec.Command("go", "-C", filepath.Join("..", "..", "..", "tillr-store"), "build", "-o", storePath, ".").CombinedOutput(); err != nil {
			storeErr = fmt.Errorf("building tillr-store: %v\n%s", err, out)
		}
	})
	if storeErr != nil {
		t.Fatal(storeErr)
	}
	return storePath
}

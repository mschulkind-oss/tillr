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

func TestClosedLoopCheckFixtureAdmission(t *testing.T) {
	gitIdentity(t)
	t.Setenv("TILLR_BENCH_PROOF_CMD", `["false"]`)
	t.Setenv("TILLR_STORE", "/test/store")
	t.Setenv("TILLR_NON_LANDING", "0")
	records, repo := t.TempDir(), t.TempDir()
	inputs := filepath.Join(records, "fixture", "inputs")
	if err := os.MkdirAll(inputs, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return string(out)
	}
	write := func(dir, file, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "base")
	write(repo, "value", "base\n")
	git("add", "value")
	git("commit", "-qm", "base")
	base := strings.TrimSpace(git("rev-parse", "HEAD"))
	git("bundle", "create", filepath.Join(inputs, "repo.bundle"), "base")
	write(inputs, "base_sha", base+"\n")
	write(inputs, "brief.md", "Make the proof pass.\n")
	write(inputs, "fence.txt", "value\n")
	write(repo, "value", "pass\n")
	write(inputs, "reference.patch", git("diff"))
	write(repo, "value", "negative\n")
	write(inputs, "negative.patch", git("diff"))
	m := bench.ClosedLoopManifest{Version: 1, Records: records, ContractID: "test", Contract: "contract", Model: "model", RunnerID: strings.Repeat("a", 64), ReviewerID: strings.Repeat("b", 64),
		Limits: bench.ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 1, MaxTokens: 100}, SampleRule: "one fixture", Rubric: "passing proof",
		Cases: []bench.ClosedLoopCase{{ID: "fixture", Project: "test", BaseSHA: base}}, Comparisons: []bench.ClosedLoopComparison{{Switch: "spikes", ControlPolicy: "off", TreatmentPolicy: "on"}}, Repetitions: 1}
	for _, tc := range []struct{ name, proof, reference, negative, want string }{
		{"passes controls with isolated environment", `test "${TILLR_BENCH_PROOF_CMD+x}${TILLR_STORE+x}" = "" && test "$TILLR_NON_LANDING" = 1 || exit 124; grep -qx pass value || exit 1; printf '%s\n' '{"Action":"pass","Test":"TestProof"}'`, "reference.patch", "negative.patch", ""},
		{"contradicting reference", `grep -qx pass value || exit 1; printf '%s\n' '{"Action":"pass","Test":"TestProof"}'`, "negative.patch", "", "reference control: expected proof pass, got fail"},
		{"zero tests", `grep -qx pass value || exit 1; printf '%s\n' '{"Action":"pass","Package":"test"}'`, "reference.patch", "", "no passing named tests"},
		{"passing base", `printf '%s\n' '{"Action":"pass","Test":"TestProof"}'`, "reference.patch", "", "base control: expected proof fail, got pass"},
		{"passing negative", `if grep -qx base value; then exit 1; fi; printf '%s\n' '{"Action":"pass","Test":"TestProof"}'`, "reference.patch", "negative.patch", "negative control: expected proof fail, got pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := bench.ClosedLoopAdmission{ProofCmd: []string{"sh", "-c", tc.proof}, ReferencePatch: tc.reference, NegativePatch: tc.negative, GoTestJSON: true}
			digest, err := bench.ClosedLoopAdmissionInputsDigest(inputs, a)
			if err != nil {
				t.Fatal(err)
			}
			m.Cases[0].Admission, m.Cases[0].InputsSHA256 = &a, digest
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(records, "manifest.json")
			write(records, "manifest.json", string(raw))
			code, out, errs := runCLI("closed-loop", "--manifest", path, "--check")
			if tc.want == "" {
				if code != 0 || !strings.Contains(out, "frozen inputs verified") {
					t.Fatalf("exit %d: %s %s", code, out, errs)
				}
			} else if code != 1 || !strings.Contains(errs, "fixture admission refused") || !strings.Contains(errs, tc.want) {
				t.Fatalf("exit %d: %s %s", code, out, errs)
			}
		})
	}
}

func TestClosedLoopCheckCheckpointManifestModes(t *testing.T) {
	checkpoint := func(id, kind string) bench.ClosedLoopCase {
		return bench.ClosedLoopCase{ID: id, Project: "test", Checkpoint: &bench.Case1Checkpoint{Kind: kind}}
	}
	spike := checkpoint("slice-1", "spike")
	pilot := []bench.ClosedLoopCase{checkpoint("tricky", "tricky"), checkpoint("forced-split", "forced-split"), spike}
	witness := bench.PilotWitness{Fixture: "fixture", Verdict: "pass"}
	witnesses := &bench.PilotWitnesses{MissingAuthorization: witness, InvalidSchema: witness, ResumeFault: witness, Case2OfferedLanding: witness}
	badProof := spike
	badProof.Admission = &bench.ClosedLoopAdmission{ProofCmd: []string{" "}, ReferencePatch: "reference.patch"}
	partialPins := spike
	partialPins.BaseSHA = strings.Repeat("a", 40)
	missingProject := spike
	missingProject.Project = ""
	for _, tc := range []struct {
		name, mode string
		cases      []bench.ClosedLoopCase
		witnesses  *bench.PilotWitnesses
		code       int
		want       string
	}{
		{"focused checkpoint without witnesses", "replay", []bench.ClosedLoopCase{spike}, nil, 0, "slice-1: missing-input (no frozen checkpoint pins)"},
		{"focused subset with witnesses", "replay", pilot[1:], witnesses, 0, "forced-split: missing-input (no frozen checkpoint pins)"},
		{"legacy pilot", "", pilot, witnesses, 0, "tricky: missing-input (no frozen checkpoint pins)"},
		{"legacy subset rejected", "", pilot[1:], witnesses, 1, "pilot manifests require exactly the three Case 1 checkpoints"},
		{"legacy pilot without witnesses rejected", "", pilot, nil, 1, "pilot manifests require exactly the three Case 1 checkpoints"},
		{"empty replay rejected", "replay", nil, nil, 1, "cases and comparisons are required"},
		{"duplicate case rejected", "replay", []bench.ClosedLoopCase{spike, spike}, nil, 1, "invalid or duplicate frozen case"},
		{"duplicate checkpoint kind rejected", "replay", []bench.ClosedLoopCase{spike, checkpoint("other", "spike")}, nil, 1, "duplicate Case 1 checkpoint"},
		{"missing project rejected", "replay", []bench.ClosedLoopCase{missingProject}, nil, 1, "invalid or duplicate frozen case"},
		{"partial pins rejected", "replay", []bench.ClosedLoopCase{partialPins}, nil, 1, "incomplete checkpoint pins"},
		{"invalid proof rejected", "replay", []bench.ClosedLoopCase{badProof}, nil, 1, "fixture admission needs proof_cmd and reference_patch"},
		{"incomplete witnesses rejected", "replay", []bench.ClosedLoopCase{spike}, &bench.PilotWitnesses{}, 1, "each pilot witness requires a fixture and verdict"},
		{"unknown mode rejected", "typo", pilot, witnesses, 1, "unknown closed-loop manifest mode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := bench.ClosedLoopManifest{Version: bench.ClosedLoopVersion, Mode: tc.mode, Records: "records", ContractID: "test", Contract: "contract", Model: "model",
				RunnerID: strings.Repeat("a", 64), ReviewerID: strings.Repeat("b", 64),
				Limits: bench.ClosedLoopLimits{TimeoutMS: 10000, MaxAttempts: 1, MaxTokens: 100}, SampleRule: "fixture", Rubric: "passing proof",
				Cases: tc.cases, PilotWitnesses: tc.witnesses, Comparisons: []bench.ClosedLoopComparison{{Switch: "spikes", ControlPolicy: "off", TreatmentPolicy: "on"}}, Repetitions: 1}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "manifest.json")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			code, out, errs := runCLI("closed-loop", "--manifest", path, "--check")
			if code != tc.code || !strings.Contains(out+errs, tc.want) {
				t.Fatalf("exit %d: stdout %q, stderr %q", code, out, errs)
			}
		})
	}
}

func TestClosedLoopSnapshotCommand(t *testing.T) {
	for _, tc := range []struct {
		args     []string
		code     int
		contains string
	}{
		{[]string{"--help"}, 0, "-root"},
		{[]string{"--item", "item-a"}, 2, "requires --item and --out"},
		{[]string{"--item", "item-a", "--out", "bundle", "--root", t.TempDir()}, 1, filepath.Join(".tillr", "state.db") + ": no such file or directory"},
	} {
		code, out, errs := runCLI(append([]string{"closed-loop", "snapshot"}, tc.args...)...)
		if code != tc.code || !strings.Contains(out+errs, tc.contains) {
			t.Errorf("%v: code %d, stdout %q, stderr %q", tc.args, code, out, errs)
		}
	}
}

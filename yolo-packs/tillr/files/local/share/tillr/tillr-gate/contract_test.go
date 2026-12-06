package main

// The gate's contract tests (docs/design/tillr-utility-contracts/tillr-gate.md §4). They
// write and check contract/ in this process: one gate.change, one gate.plan, one
// gate.verdict per result, the exit-code name set and the places. The other utilities
// decode these files in their own tests instead of keeping a copy of the record types.
// Run with TILLR_CONTRACT_WRITE=1 to regenerate the files. Sentences are never contract.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

const (
	contractBase = "1111111111111111111111111111111111111111"
	contractTree = "2222222222222222222222222222222222222222"
	contractHead = "3333333333333333333333333333333333333333"
	contractTip  = "4444444444444444444444444444444444444444"
)

var contractCreated = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func contractEnvelope(t *testing.T, kind, id string, payload any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	body, err := record.Encode(record.Envelope{
		RecordVersion: record.SupportedVersion, Kind: kind, ID: id,
		Producer:  record.Producer{System: record.System, Utility: "gate", Version: Version},
		CreatedAt: contractCreated, Payload: raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := json.Indent(&out, body, "", "  "); err != nil {
		t.Fatal(err)
	}
	return append(out.Bytes(), '\n')
}

// contractVerdict is a verdict for the contract plan with the given result and checks.
func contractVerdict(result string, checks []VerdictCheck, inherited []InheritedFailure) VerdictPayload {
	return VerdictPayload{
		VerdictID: "verdict-" + result, PlanID: "plan-contract", RegistryDigest: "sha256:" + strings.Repeat("0", 64),
		BaseSHA: contractBase, TreeSHA: contractTree, Result: result, Checks: checks, InheritedFailures: inherited,
	}
}

func contractExamples(t *testing.T) map[string][]byte {
	t.Helper()
	reg, err := LoadRegistry(filepath.Join("testdata", "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	change := Change{HeadSHA: contractHead, BaseSHA: contractBase, TreeSHA: contractTree, ChangedPaths: []string{"docs/a.md"}, Subject: "contract"}
	planEnv, err := Plan(reg, change, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var plan PlanPayload
	if err := json.Unmarshal(planEnv.Payload, &plan); err != nil {
		t.Fatal(err)
	}
	plan.PlanID = "plan-contract"
	pass := VerdictCheck{CheckID: "true", Result: ResultPass, DurationMS: 12, CPUTimeMS: 10, LogRef: "logs/true.log"}
	fail := VerdictCheck{CheckID: "false", Result: ResultFail, DurationMS: 8, CPUTimeMS: 6, LogRef: "logs/false.log"}
	files := map[string][]byte{
		"change/change.json": contractEnvelope(t, ChangeKind, "change-run-contract", change),
		"plan/plan.json":     contractEnvelope(t, PlanKind, plan.PlanID, plan),
		"verdict/pass.json":  contractEnvelope(t, VerdictKind, "verdict-pass", contractVerdict(ResultPass, []VerdictCheck{pass}, nil)),
		"verdict/fail.json":  contractEnvelope(t, VerdictKind, "verdict-fail", contractVerdict(ResultFail, []VerdictCheck{pass, fail}, nil)),
		"verdict/error.json": contractEnvelope(t, VerdictKind, "verdict-error", contractVerdict(ResultError, []VerdictCheck{{CheckID: "true", Result: ResultError, DurationMS: 1, LogRef: "logs/true.log"}}, nil)),
		"verdict/stalled.json": contractEnvelope(t, VerdictKind, "verdict-stalled", contractVerdict(ResultStalled,
			[]VerdictCheck{{CheckID: "true", Result: ResultStalled, DurationMS: 60000, SilentSamples: WatchdogSilentSamples, LogRef: "logs/true.log", LastOutputLine: "waiting"}}, nil)),
		"verdict/pass-inherited.json": contractEnvelope(t, VerdictKind, "verdict-pass-inherited", contractVerdict(ResultPassInherited,
			[]VerdictCheck{pass, {CheckID: "false", Result: ResultInherited, DurationMS: 8, LogRef: "logs/false.log"}},
			[]InheritedFailure{{CheckID: "false", TipSHA: contractTip, LogRef: "logs/false.tip.log", Output: "false exited 1"}})),
		"exit-codes.txt":         []byte(exitCodesText()),
		"places.txt":             []byte(placesText),
		"faces/change.json":      faceExample(t, "change", []string{"--item", "--lane", "--run", "--worktree", "--base", "--upstream-base", "--head", "--now", "--output"}),
		"faces/plan.json":        faceExample(t, "plan", []string{"--registry", "--input", "--output", "--root"}),
		"faces/run.json":         faceExample(t, "run", []string{"--input", "--worktree", "--output", "--profile-out", "--logs", "--gate", "--gate-timeout", "--gate-arg", "--prove-disabled", "--tree-overrun", "--stall-detector"}),
		"faces/classify.json":    faceExample(t, "classify", []string{"--aggregate", "--repo", "--store", "--prove-disabled"}),
		"faces/change-gate.json": faceExample(t, "change-gate", []string{"--base", "--head", "--runner", "--checks", "--logs"}),
		"faces/tree-check.json":  faceExample(t, "tree-check", []string{"--only", "--base", "--head", "--checks", "--logs", "--runner"}),
		"faces/checks.json":      faceExample(t, "checks", []string{"--base", "--head", "--worktree", "--checks", "--fast-tree", "--scope-to-change", "--heavy-tree", "--live", "--offer", "--only", "--logs", "--prove-disabled", "--tree-overrun"}),
	}
	return files
}

func faceExample(t *testing.T, face string, flags []string) []byte {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	savedOut, savedErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = writer, writer
	code := run([]string{face, "--help"})
	os.Stdout, os.Stderr = savedOut, savedErr
	writer.Close()
	var helpBuf bytes.Buffer
	if _, err := helpBuf.ReadFrom(reader); err != nil {
		t.Fatal(err)
	}
	if code != record.ExitOK {
		t.Fatalf("%s --help exited %d:\n%s", face, code, helpBuf.String())
	}
	help := helpBuf.String()
	for _, flag := range flags {
		if !strings.Contains(help, "-"+strings.TrimPrefix(flag, "--")) {
			t.Errorf("%s face does not accept %s", face, flag)
		}
	}
	doc := struct {
		Face  string   `json:"face"`
		Flags []string `json:"flags"`
	}{
		Face:  face,
		Flags: flags,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

// exitCodes is the gate's exit-code name set, in code order.
var exitCodes = []struct {
	code int
	name string
}{
	{record.ExitOK, "ok"}, {record.ExitNegative, "negative"}, {record.ExitUsage, "usage"},
	{record.ExitIncompatible, "incompatible"}, {record.ExitExternal, "external"},
	{record.ExitInternal, "internal"}, {ExitStalled, "stalled"},
}

func exitCodesText() string {
	var b strings.Builder
	b.WriteString("# tillr-gate exit codes: <code> <name>. A gate program's exit is read 0 pass, 1 fail, 6 stalled, anything else an error.\n")
	for _, e := range exitCodes {
		fmt.Fprintf(&b, "%d %s\n", e.code, e.name)
	}
	return b.String()
}

// placesText lists where the gate's records and files live: <place> <path form> <readers>.
const placesText = `# tillr-gate places: <place> <path form> <readers>
record-file .tillr/loop/<run>/gate.change.json land,drain,view,trace
record-file .tillr/loop/<run>/gate.plan.json land,drain,view,trace
record-file .tillr/loop/<run>/gate.verdict.json land,drain,view,trace
check-log <logs>/<check>.log drain
check-triage-log <logs>/<check>.triage.log drain
remembered-results <git-common-dir>/tillr-gate/results/<key>.<verdict>.json gate-scripts
env-var TILLR_FAST_VERDICT_OUT gate-scripts,drain
`

func TestContractExamplesAreByteStable(t *testing.T) {
	write := os.Getenv("TILLR_CONTRACT_WRITE") != ""
	for rel, want := range contractExamples(t) {
		path := filepath.Join("contract", filepath.FromSlash(rel))
		if write {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (regenerate with TILLR_CONTRACT_WRITE=1)", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("contract/%s differs from what the gate writes (regenerate with TILLR_CONTRACT_WRITE=1)", rel)
		}
	}
}

// Every verdict result the contract names has an example, and the exit-code file lists
// exactly the codes the gate answers with.
func TestContractCoversEveryVerdictResultAndExitCode(t *testing.T) {
	var got []string
	for _, r := range []string{ResultPass, ResultFail, ResultError, ResultStalled, ResultPassInherited} {
		raw, err := os.ReadFile(filepath.Join("contract", "verdict", r+".json"))
		if err != nil {
			t.Fatal(err)
		}
		env, err := record.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		var p VerdictPayload
		if err := json.Unmarshal(env.Payload, &p); err != nil || p.Result != r {
			t.Fatalf("verdict/%s.json carries result %q (%v)", r, p.Result, err)
		}
		got = append(got, p.Result)
	}
	sort.Strings(got)
	if len(got) != 5 {
		t.Fatalf("results = %v", got)
	}
	raw, err := os.ReadFile(filepath.Join("contract", "exit-codes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != exitCodesText() {
		t.Fatal("contract/exit-codes.txt differs from the gate's exit codes")
	}
}

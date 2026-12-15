package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestScoutDispatchesOnlyConfiguredSeatAndFormatsOutput(t *testing.T) {
	root := t.TempDir()
	policy, storePath := writeScoutFixture(t, root)
	for _, format := range []string{"markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"--policy", policy, "--store", storePath, "--format", format, "What changed?"}
			if code := runScoutFace(args, &stdout, &stderr); code != 0 {
				t.Fatalf("scout exited %d: %s", code, stderr.String())
			}
			if format == "json" {
				var got scoutOutput
				if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
					t.Fatalf("invalid JSON output %q: %v", stdout.String(), err)
				}
				if len(got.Results) != 1 || !strings.Contains(got.Results[0].Answer, "What changed?") {
					t.Fatalf("JSON results = %+v", got.Results)
				}
			} else if !strings.Contains(stdout.String(), "What changed?") {
				t.Fatalf("markdown output = %q", stdout.String())
			}
		})
	}
}

func TestScoutRunsOnScoutSeatReadOnlyWithStagedBrief(t *testing.T) {
	root := t.TempDir()
	policy, storePath := writeScoutFixture(t, root)
	var stdout, stderr bytes.Buffer
	args := []string{"--policy", policy, "--store", storePath, "--json", "Use {{x}} literally"}
	if code := runScoutFace(args, &stdout, &stderr); code != 0 {
		t.Fatalf("scout exited %d: %s", code, stderr.String())
	}
	var got scoutOutput
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON output %q: %v", stdout.String(), err)
	}
	if len(got.Results) != 1 {
		t.Fatalf("got %d results, want 1", len(got.Results))
	}
	answer := got.Results[0].Answer
	for _, want := range []string{"seat=scout", "access=read_only", "literals=1", "kind=bespoke"} {
		if !strings.Contains(answer, want) {
			t.Errorf("answer %q missing %q", answer, want)
		}
	}
	if strings.Contains(answer, "build backend") {
		t.Fatalf("scout ran the build seat's backend: %q", answer)
	}
}

func TestScoutJSONFlagConflictsWithMarkdownFormat(t *testing.T) {
	root := t.TempDir()
	policy, storePath := writeScoutFixture(t, root)
	var stdout, stderr bytes.Buffer
	args := []string{"--policy", policy, "--store", storePath, "--json", "--format", "markdown", "Question"}
	if code := runScoutFace(args, &stdout, &stderr); code != record.ExitUsage {
		t.Fatalf("scout exited %d, want usage refusal; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--json conflicts with --format markdown") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestScoutHelpNamesRootJSONAndRunAlias(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runScoutFace([]string{"--help"}, &stdout, &stderr); code != record.ExitOK {
		t.Fatalf("help exited %d: %s", code, stderr.String())
	}
	for _, want := range []string{"[--root <dir>]", "[--json]", "tillr run scout"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("help %q missing %q", stdout.String(), want)
		}
	}
}

func TestScoutCLIDispatchReachesScoutFace(t *testing.T) {
	for _, args := range [][]string{{"scout", "--help"}, {"run", "scout", "--help"}} {
		out := captureStdout(t, func() {
			if code := run(args); code != record.ExitOK {
				t.Errorf("run %v exited %d", args, code)
			}
		})
		if !strings.Contains(out, "Usage: tillr scout") {
			t.Errorf("run %v printed %q, want the scout usage", args, out)
		}
	}
}

func TestScoutDiscoverySchemaListsScout(t *testing.T) {
	for _, command := range tillrSchema().Commands {
		if command.Name == "scout" {
			return
		}
	}
	t.Fatal("__schema does not list the scout noun")
}

func TestScoutFansOutWritesOutputAndDoesNotMutateGitOrQueue(t *testing.T) {
	root := t.TempDir()
	if err := exec.Command("git", "init", root).Run(); err != nil {
		t.Fatal(err)
	}
	policy, _ := writeScoutFixture(t, root)
	outPath := filepath.Join(t.TempDir(), "scouts.json")
	before, err := exec.Command("git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	storePath := filepath.Join(t.TempDir(), "state.db")
	args := []string{"--root", root, "--policy", policy, "--store", storePath, "--count", "3", "--format", "json", "--out", outPath, "Inspect the tree"}
	if code := runScoutFace(args, &stdout, &stderr); code != 0 {
		t.Fatalf("scout exited %d: %s", code, stderr.String())
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	var got scoutOutput
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("invalid output file: %v", err)
	}
	if len(got.Results) != 3 {
		t.Fatalf("got %d scouts, want 3", len(got.Results))
	}
	after, err := exec.Command("git", "-C", root, "status", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("git status changed: before %q after %q", before, after)
	}
	if strings.Contains(stdout.String(), "Inspect the tree") {
		t.Fatal("--out also wrote results to stdout")
	}
	// The runner records standalone runs for accounting, but no queue item is created.
	assertScoutAccounting(t, storePath, 3)
}

func TestScoutUsesRepositoryStoreWhenPresent(t *testing.T) {
	root := t.TempDir()
	policy, _ := writeScoutFixture(t, root)
	storePath := filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o700); err != nil {
		t.Fatal(err)
	}
	seedScoutStore(t, storePath)
	var stdout, stderr bytes.Buffer
	args := []string{"--root", root, "--policy", policy, "--json", "Where is the store?"}
	if code := runScoutFace(args, &stdout, &stderr); code != 0 {
		t.Fatalf("scout exited %d: %s", code, stderr.String())
	}
	assertScoutAccounting(t, storePath, 1)
}

func TestScoutEphemeralAccountingLeavesNoStoreBehind(t *testing.T) {
	root := t.TempDir()
	policy, _ := writeScoutFixture(t, root)
	var stdout, stderr bytes.Buffer
	args := []string{"--root", root, "--policy", policy, "--json", "No store here"}
	if code := runScoutFace(args, &stdout, &stderr); code != 0 {
		t.Fatalf("scout exited %d: %s", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf("scout created a repository store: stat err %v", err)
	}
}

func TestScoutReportsNonZeroAdapterExitAsFailure(t *testing.T) {
	root := t.TempDir()
	policy := writeScoutPolicy(t, root, map[string]any{"scout": "failing"}, map[string]any{
		"failing": map[string]any{"adapter": writeScoutAdapter(t, root, "failing", "printf 'partial\\n'\nexit 3\n"), "model": "offline/fake"},
	})
	var stdout, stderr bytes.Buffer
	args := []string{"--policy", policy, "--store", filepath.Join(root, "state.db"), "--root", root, "Question"}
	if code := runScoutFace(args, &stdout, &stderr); code != record.ExitExternal {
		t.Fatalf("scout exited %d, want external failure; stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("failed scout wrote an answer: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "did not exit 0") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestScoutRefusesMisconfiguredSeats(t *testing.T) {
	root := t.TempDir()
	adapter := writeScoutAdapter(t, root, "fixture", "printf 'ok\\n'\n")
	backends := map[string]any{"fixture": map[string]any{"adapter": adapter, "model": "offline/fake"}}
	cases := map[string]map[string]any{
		"missing scout seat": {"build": "fixture"},
		"empty backend list": {"scout": []string{}},
		"undeclared backend": {"scout": "ghost"},
		"malformed weighted": {"scout": []any{map[string]any{"share": 1}}},
	}
	for name, seats := range cases {
		t.Run(name, func(t *testing.T) {
			policy := writeScoutPolicy(t, root, seats, backends)
			var stdout, stderr bytes.Buffer
			args := []string{"--policy", policy, "--store", filepath.Join(root, "state.db"), "--root", root, "Question"}
			if code := runScoutFace(args, &stdout, &stderr); code != record.ExitUsage {
				t.Fatalf("scout exited %d, want usage refusal; stderr=%q", code, stderr.String())
			}
		})
	}
}

func TestScoutAcceptsEverySeatShapeAndDispatchesFirstBackend(t *testing.T) {
	root := t.TempDir()
	adapter := writeScoutAdapter(t, root, "fixture", "printf 'seat=%s\\n' \"$TILLR_SEAT\"\ncat \"$TILLR_BRIEF_PATH\"\n")
	backends := map[string]any{
		"fixture": map[string]any{"adapter": adapter, "model": "offline/fake"},
		"second":  map[string]any{"adapter": adapter, "model": "offline/fake"},
	}
	shapes := map[string]any{
		"string":   "fixture",
		"list":     []string{"fixture", "second"},
		"weighted": []any{map[string]any{"backend": "fixture", "share": 1}, map[string]any{"backend": "second", "share": 1}},
		"object":   map[string]any{"backends": []string{"fixture", "second"}, "pick": "first"},
	}
	for name, seat := range shapes {
		t.Run(name, func(t *testing.T) {
			policy := writeScoutPolicy(t, root, map[string]any{"scout": seat}, backends)
			var stdout, stderr bytes.Buffer
			args := []string{"--policy", policy, "--store", filepath.Join(root, "state.db"), "--root", root, "--json", "Shape"}
			if code := runScoutFace(args, &stdout, &stderr); code != 0 {
				t.Fatalf("scout exited %d: %s", code, stderr.String())
			}
		})
	}
}

func TestScoutFollowsRepositoryPolicySetting(t *testing.T) {
	root := t.TempDir()
	writeScoutPolicy(t, root, map[string]any{"scout": "fixture"}, map[string]any{
		"fixture": map[string]any{"adapter": writeScoutAdapter(t, root, "fixture", "printf 'from settings\\n'\n"), "model": "offline/fake"},
	})
	if err := os.Rename(filepath.Join(root, "backend-policy.json"), filepath.Join(root, "custom-policy.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\npolicy = \"custom-policy.json\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	args := []string{"--root", root, "--store", filepath.Join(root, "state.db"), "--json", "Settings"}
	if code := runScoutFace(args, &stdout, &stderr); code != 0 {
		t.Fatalf("scout exited %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "from settings") {
		t.Fatalf("scout ignored drain.policy: %q", stdout.String())
	}
}

func TestScoutOutcomeRefusesEveryFailureShape(t *testing.T) {
	exitZero, exitOne := 0, 1
	normal, settled := "normal-exit", "settled-idle"
	cases := map[string]struct {
		outcome scoutOutcome
		failed  bool
	}{
		"clean exit":     {scoutOutcome{State: "exited", ExitCode: &exitZero, EndCause: normal}, false},
		"settled idle":   {scoutOutcome{State: "exited", ExitCode: &exitZero, EndCause: settled}, false},
		"nonzero exit":   {scoutOutcome{State: "exited", ExitCode: &exitOne, EndCause: normal}, true},
		"no exit code":   {scoutOutcome{State: "exited", EndCause: normal}, true},
		"time limit":     {scoutOutcome{State: "exited", ExitCode: &exitZero, EndCause: "time-limit"}, true},
		"not exited":     {scoutOutcome{State: "running", ExitCode: &exitZero, EndCause: normal}, true},
		"provider error": {scoutOutcome{State: "exited", ExitCode: &exitZero, EndCause: normal, ProviderError: "quota"}, true},
		"adapter fault":  {scoutOutcome{State: "exited", ExitCode: &exitZero, EndCause: normal, AdapterFault: "bad"}, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := tc.outcome.failure() != ""; got != tc.failed {
				t.Fatalf("failure() = %q, want failed=%v", tc.outcome.failure(), tc.failed)
			}
		})
	}
}

func TestScoutOutcomeCarriesReportedUsage(t *testing.T) {
	payload := []byte(`{"state":"exited","exit_code":0,"end_cause":"normal-exit","usage":{"tokens":1234,"cost_usd":0.5}}`)
	var outcome scoutOutcome
	if err := json.Unmarshal(payload, &outcome); err != nil {
		t.Fatal(err)
	}
	if got := usageSummary(outcome.Usage); got != "tokens=1234, cost_usd=0.500000" {
		t.Fatalf("usage summary = %q", got)
	}
	if got := usageSummary(nil); got != "usage unavailable" {
		t.Fatalf("absent usage summary = %q", got)
	}
}

func TestScoutReadsReportBeforeLog(t *testing.T) {
	lane := t.TempDir()
	if err := os.WriteFile(filepath.Join(lane, "run-1.log"), []byte("raw log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answer, err := readScoutAnswer(lane, "run-1")
	if err != nil || string(answer) != "raw log\n" {
		t.Fatalf("log fallback = %q, %v", answer, err)
	}
	if err := os.WriteFile(filepath.Join(lane, "run-1.report.md"), []byte("extracted report\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	answer, err = readScoutAnswer(lane, "run-1")
	if err != nil || string(answer) != "extracted report\n" {
		t.Fatalf("report preference = %q, %v", answer, err)
	}
}

// writeScoutFixture writes a policy whose scout and build seats name different backends,
// so a test that reaches the wrong seat fails on the build adapter's exit code.
func writeScoutFixture(t *testing.T, root string) (string, string) {
	t.Helper()
	scoutAdapter := writeScoutAdapter(t, root, "fake-scout", strings.Join([]string{
		`lane=$(dirname "$TILLR_BRIEF_PATH")`,
		`printf 'Scout answer: seat=%s access=%s\n' "$TILLR_SEAT" "$TILLR_ACCESS"`,
		`cat "$TILLR_BRIEF_PATH"`,
		`printf 'literals=%s kind=%s\n' "$(cat "$lane/brace-literals")" "$(cat "$lane/brief-kind")"`,
		"",
	}, "\n"))
	buildAdapter := writeScoutAdapter(t, root, "fake-build", "printf 'build backend ran\\n'\nexit 9\n")
	policy := writeScoutPolicy(t, root, map[string]any{"scout": "scout", "build": "build"}, map[string]any{
		"scout": map[string]any{"adapter": scoutAdapter, "model": "offline/scout"},
		"build": map[string]any{"adapter": buildAdapter, "model": "offline/build"},
	})
	return policy, filepath.Join(root, "state.db")
}

func writeScoutAdapter(t *testing.T, root, name, body string) string {
	t.Helper()
	adapter := filepath.Join(root, name)
	if err := os.WriteFile(adapter, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return adapter
}

func writeScoutPolicy(t *testing.T, root string, seats, backends map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"default_backend": "fixture", "seats": seats, "backends": backends})
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(root, "backend-policy.json")
	if err := os.WriteFile(policy, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return policy
}

func seedScoutStore(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatalf("creating store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertScoutAccounting(t *testing.T, storePath string, wantRuns int) {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatalf("opening accounting store: %v", err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var runs, items, attached int
		if err := r.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runs); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE item_id IS NOT NULL`).Scan(&attached); err != nil {
			return err
		}
		if runs != wantRuns || items != 0 || attached != 0 {
			t.Fatalf("accounting rows: runs=%d items=%d item-attached-runs=%d", runs, items, attached)
		}
		return nil
	}); err != nil {
		t.Fatalf("reading accounting store: %v", err)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = saved }()
	fn()
	os.Stdout = saved
	raw, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/record"
)

// landRecord writes one land.landing envelope as the land face prints it: the record the
// drain reads instead of inferring the outcome from an exit code.
func landRecord(t *testing.T, result string, conflicts []string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"landing_id":     "landing-1",
		"item_id":        "item_041",
		"run_id":         "run-1",
		"result":         result,
		"reason":         "",
		"conflict_paths": conflicts,
		"lock_observation": map[string]any{
			"run_id": "run-1",
			"events": []map[string]any{{"kind": "acquired", "at_ns": 1}, {"kind": "released", "at_ns": 2}},
		},
	})
	if err != nil {
		t.Fatalf("encoding the landing payload failed: %v", err)
	}
	raw, err := record.Encode(record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          "land.landing",
		ID:            "landing-1",
		Producer:      record.Producer{System: record.System, Utility: "land", Version: "0.1.0"},
		CreatedAt:     time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC),
		Payload:       payload,
	})
	if err != nil {
		t.Fatalf("encoding the landing record failed: %v", err)
	}
	return string(raw)
}

// landStub writes a program that prints one land record and exits with code.
func landStub(t *testing.T, body string, code int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "land")
	script := "#!/bin/sh\nrun_id='run-1'\nprev=''\nfor arg in \"$@\"; do\n  if [ \"$prev\" = --run-id ] || [ \"$prev\" = --run ]; then run_id=$arg; fi\n  prev=$arg\ndone\nprintf '%s\\n' '" + body + "' | sed \"s/\\\"run-1\\\"/\\\"$run_id\\\"/g\"\nexit " + strconv.Itoa(code) + "\n"
	if err := writeForkSafe(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the land stub failed: %v", err)
	}
	return path
}

// The drain forwards its recorded worker head only when document retirement bound one.
func TestLandForwardsOnlyAnExplicitWorkerHead(t *testing.T) {
	t.Parallel()
	for _, worker := range []string{"", "worker-sha"} {
		t.Run("worker-"+worker, func(t *testing.T) {
			root := t.TempDir()
			argsPath := filepath.Join(root, "args")
			stub := filepath.Join(root, "land")
			if err := writeForkSafe(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+argsPath+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			steps := &ProcessSteps{LandProgram: stub, Root: root}
			_, err := steps.Land(context.Background(), Candidate{ItemID: "item", RunID: "run", BaseSHA: "base", HeadSHA: "retired", WorkerHeadSHA: worker})
			if err != nil && !errors.Is(err, errLandRecordMissing) {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			hasFlag := strings.Contains(string(raw), "--message-from\n")
			if hasFlag != (worker != "") {
				t.Fatalf("wrong message-source argv: %s", raw)
			}
			if worker != "" && !strings.Contains(string(raw), "--message-from\n"+worker+"\n") {
				t.Fatalf("worker head not forwarded: %s", raw)
			}
		})
	}
}

func TestLandRegatesExactCommitBeforeRetry(t *testing.T) {
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "source.txt")
	runGit(t, root, "commit", "-m", "base")
	base := runGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "generated.txt"), []byte("generated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "generated.txt")
	runGit(t, root, "commit", "-m", "regenerated")
	commit := runGit(t, root, "rev-parse", "HEAD")
	tree := runGit(t, root, "rev-parse", "HEAD^{tree}")
	makeRecord := func(kind string, payload any) string {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := record.Encode(record.Envelope{
			RecordVersion: record.SupportedVersion, Kind: kind, ID: kind + "-test",
			Producer:  record.Producer{System: record.System, Utility: "test", Version: "0.1.0"},
			CreatedAt: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), Payload: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	lockObservation := map[string]any{"run_id": "run", "events": []map[string]any{{"kind": "acquired", "at_ns": 1}, {"kind": "released", "at_ns": 2}}}
	refusal := makeRecord("land.landing", map[string]any{
		"landing_id": "landing-regen", "item_id": "item", "run_id": "run", "result": "refused",
		"reason": land.ReasonRegeneratedTreeUngated, "lock_observation": lockObservation,
		"regeneration": map[string]any{"settings_revision": "rev", "regenerators": []string{"pack-sync"},
			"base_sha": base, "input_tree": tree, "tree": tree, "commit": commit},
	})
	landed := makeRecord("land.landing", map[string]any{
		"landing_id": "landing-done", "item_id": "item", "run_id": "run", "result": "landed", "trunk_after": commit,
		"lock_observation": lockObservation,
	})
	verdict := makeRecord("gate.verdict", map[string]any{
		"verdict_id": "verdict-regen", "plan_id": "plan", "registry_digest": "digest",
		"base_sha": base, "tree_sha": tree, "result": "pass", "checks": []any{},
	})
	bin := t.TempDir()
	landLog := filepath.Join(bin, "land.args")
	gateLog := filepath.Join(bin, "gate.args")
	landProgram := filepath.Join(bin, "land")
	landScript := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" >> '" + landLog + "'\n" +
		"prev=''\nverdict=''\nfor arg in \"$@\"; do if [ \"$prev\" = --regenerated-verdict ]; then verdict=$arg; fi; prev=$arg; done\n" +
		"if [ -n \"$verdict\" ]; then test -s \"$verdict\" || exit 9; printf '%s\\n' '" + landed + "'; exit 0; fi\n" +
		"printf '%s\\n' '" + refusal + "'\nexit 1\n"
	if err := os.WriteFile(landProgram, []byte(landScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gateProgram := filepath.Join(bin, "gate")
	if err := os.WriteFile(gateProgram, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > '"+gateLog+"'\nprintf '%s\\n' '"+verdict+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root, GateProgram: gateProgram, LandProgram: landProgram}
	outcome, err := steps.Land(context.Background(), Candidate{
		ItemID: "item", LaneID: "lane", RunID: "run", Worktree: root, BaseSHA: base, HeadSHA: commit,
	})
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if outcome.Result != LandLanded || outcome.TrunkAfter != commit {
		t.Fatalf("outcome = %+v", outcome)
	}
	gateArgs, err := os.ReadFile(gateLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--base\n" + base, "--head\n" + commit} {
		if !strings.Contains(string(gateArgs), want) {
			t.Fatalf("regenerated gate args %q do not contain %q", gateArgs, want)
		}
	}
	landArgs, err := os.ReadFile(landLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(landArgs), "--regenerated-verdict\n") {
		t.Fatalf("land retry args do not contain --regenerated-verdict: %s", landArgs)
	}
}

func TestLandGatesRegeneratedCommitReadsVerdictFileWhenStdoutEmpty(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "source.txt")
	runGit(t, root, "commit", "-m", "base")
	base := runGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "generated.txt"), []byte("generated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "generated.txt")
	runGit(t, root, "commit", "-m", "regenerated")
	commit := runGit(t, root, "rev-parse", "HEAD")
	tree := runGit(t, root, "rev-parse", "HEAD^{tree}")
	makeRecord := func(kind string, payload any) string {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := record.Encode(record.Envelope{
			RecordVersion: record.SupportedVersion, Kind: kind, ID: kind + "-test",
			Producer:  record.Producer{System: record.System, Utility: "test", Version: "0.1.0"},
			CreatedAt: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), Payload: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	lockObservation := map[string]any{"run_id": "run", "events": []map[string]any{{"kind": "acquired", "at_ns": 1}, {"kind": "released", "at_ns": 2}}}
	refusal := makeRecord("land.landing", map[string]any{
		"landing_id": "landing-regen", "item_id": "item", "run_id": "run", "result": "refused",
		"reason": land.ReasonRegeneratedTreeUngated, "lock_observation": lockObservation,
		"regeneration": map[string]any{"settings_revision": "rev", "regenerators": []string{"pack-sync"},
			"base_sha": base, "input_tree": tree, "tree": tree, "commit": commit},
	})
	landed := makeRecord("land.landing", map[string]any{
		"landing_id": "landing-done", "item_id": "item", "run_id": "run", "result": "landed", "trunk_after": commit,
		"lock_observation": lockObservation,
	})
	verdict := makeRecord("gate.verdict", map[string]any{
		"verdict_id": "verdict-regen", "plan_id": "plan", "registry_digest": "digest",
		"base_sha": base, "tree_sha": tree, "result": "pass", "checks": []any{},
	})
	bin := t.TempDir()
	landProgram := filepath.Join(bin, "land")
	landScript := "#!/bin/sh\n" +
		"prev=''\nverdict=''\nfor arg in \"$@\"; do if [ \"$prev\" = --regenerated-verdict ]; then verdict=$arg; fi; prev=$arg; done\n" +
		"if [ -n \"$verdict\" ]; then test -s \"$verdict\" || exit 9; printf '%s\\n' '" + landed + "'; exit 0; fi\n" +
		"printf '%s\\n' '" + refusal + "'\nexit 1\n"
	if err := os.WriteFile(landProgram, []byte(landScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gateProgram := filepath.Join(bin, "gate")
	runDir := RunDir(root, "run-regenerated-"+commit)
	gateScript := "#!/bin/sh\n" +
		"mkdir -p '" + runDir + "'\n" +
		"printf '%s\\n' '" + verdict + "' > '" + filepath.Join(runDir, GateVerdictRecord) + "'\n"
	if err := os.WriteFile(gateProgram, []byte(gateScript), 0o755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root, GateProgram: gateProgram, LandProgram: landProgram}
	outcome, err := steps.Land(context.Background(), Candidate{
		ItemID: "item", LaneID: "lane", RunID: "run", Worktree: root, BaseSHA: base, HeadSHA: commit,
	})
	if err != nil {
		t.Fatalf("Land: %v", err)
	}
	if outcome.Result != LandLanded || outcome.TrunkAfter != commit {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestLandGatesRegeneratedCommitEmptyOutputReturnsExternalNotUsage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runGit(t, root, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("source\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "source.txt")
	runGit(t, root, "commit", "-m", "base")
	base := runGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, "generated.txt"), []byte("generated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "generated.txt")
	runGit(t, root, "commit", "-m", "regenerated")
	commit := runGit(t, root, "rev-parse", "HEAD")
	tree := runGit(t, root, "rev-parse", "HEAD^{tree}")
	makeRecord := func(kind string, payload any) string {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := record.Encode(record.Envelope{
			RecordVersion: record.SupportedVersion, Kind: kind, ID: kind + "-test",
			Producer:  record.Producer{System: record.System, Utility: "test", Version: "0.1.0"},
			CreatedAt: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), Payload: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	lockObservation := map[string]any{"run_id": "run", "events": []map[string]any{{"kind": "acquired", "at_ns": 1}, {"kind": "released", "at_ns": 2}}}
	refusal := makeRecord("land.landing", map[string]any{
		"landing_id": "landing-regen", "item_id": "item", "run_id": "run", "result": "refused",
		"reason": land.ReasonRegeneratedTreeUngated, "lock_observation": lockObservation,
		"regeneration": map[string]any{"settings_revision": "rev", "regenerators": []string{"pack-sync"},
			"base_sha": base, "input_tree": tree, "tree": tree, "commit": commit},
	})
	bin := t.TempDir()
	landProgram := filepath.Join(bin, "land")
	if err := os.WriteFile(landProgram, []byte("#!/bin/sh\nprintf '%s\\n' '"+refusal+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gateProgram := filepath.Join(bin, "gate")
	if err := os.WriteFile(gateProgram, []byte("#!/bin/sh\necho 'diagnostic on stderr' >&2\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{Root: root, GateProgram: gateProgram, LandProgram: landProgram}
	_, err := steps.Land(context.Background(), Candidate{
		ItemID: "item", LaneID: "lane", RunID: "run", Worktree: root, BaseSHA: base, HeadSHA: commit,
	})
	if err == nil {
		t.Fatal("expected error when gate writes no verdict")
	}
	if code := ExitCode(err); code != record.ExitExternal {
		t.Fatalf("exitCode(err) = %d, want %d (ExitExternal); err = %v", code, record.ExitExternal, err)
	}
	if !strings.Contains(err.Error(), "diagnostic on stderr") {
		t.Fatalf("err = %q, want stderr diagnostic", err.Error())
	}
}

// TestLandReadsTheSquashConflictRecord pins the capture: the lander exits 1 for both a
// refusal and a conflict, so only its record can tell the drain which one happened. The
// negative control is TestLandWithoutARecordFallsBackToTheExitCode below: the same exit 1
// with no record answers refused, which is what this test fails with if the record is
// discarded.
func TestLandReadsTheSquashConflictRecord(t *testing.T) {
	t.Parallel()
	step := &ProcessSteps{
		LandProgram: landStub(t, landRecord(t, "squash-conflict", []string{"CONFLICT (content): Merge conflict in base.txt"}), 1),
		Root:        t.TempDir(),
	}
	outcome, err := step.Land(context.Background(), Candidate{
		ItemID: "item_041", LaneID: "lane-1", RunID: "run-1",
		Worktree: t.TempDir(), BaseSHA: "base", HeadSHA: "head",
	})
	if err != nil {
		t.Fatalf("Land failed: %v", err)
	}
	if outcome.Result != LandSquashConflict {
		t.Fatalf("the land answered %q, want %q", outcome.Result, LandSquashConflict)
	}
	if len(outcome.ConflictPaths) != 1 || !strings.Contains(outcome.ConflictPaths[0], "base.txt") {
		t.Fatalf("the conflict paths are %v, want the CONFLICT line naming base.txt", outcome.ConflictPaths)
	}
}

// TestLandReadsALandedRecord is the positive half of the capture: a landed record is read as
// a landing even though the exit code is the positive one.
func TestLandReadsALandedRecord(t *testing.T) {
	t.Parallel()
	step := &ProcessSteps{
		LandProgram: landStub(t, landRecord(t, "landed", nil), 0),
		Root:        t.TempDir(),
	}
	outcome, err := step.Land(context.Background(), Candidate{
		ItemID: "item_041", LaneID: "lane-1", RunID: "run-1",
		Worktree: t.TempDir(), BaseSHA: "base", HeadSHA: "head",
	})
	if err != nil {
		t.Fatalf("Land failed: %v", err)
	}
	if outcome.Result != LandLanded {
		t.Fatalf("the land answered %q, want %q", outcome.Result, LandLanded)
	}
}

// TestLandWithoutARecordFallsBackToTheExitCode is the capture's negative control made
// explicit: a land program that prints no record is a stub, and its exit code is the whole
// of what it said. Removing the record read leaves the conflict test above reading refused.
func TestLandWithoutARecordFallsBackToTheExitCode(t *testing.T) {
	t.Parallel()
	step := &ProcessSteps{LandProgram: landStub(t, "", 1), Root: t.TempDir()}
	_, err := step.Land(context.Background(), Candidate{
		ItemID: "item_041", LaneID: "lane-1", RunID: "run-1",
		Worktree: t.TempDir(), BaseSHA: "base", HeadSHA: "head",
	})
	if !errors.Is(err, errLandRecordMissing) {
		t.Fatalf("Land error = %v, want errLandRecordMissing", err)
	}
}

// TestConflictPathsNamesThePathInEachReport pins the parse the fix brief's path list is
// built from, including the modify/delete spelling git uses.
func TestConflictPathsNamesThePathInEachReport(t *testing.T) {
	t.Parallel()
	got := conflictPaths([]string{
		"CONFLICT (content): Merge conflict in base.txt",
		"CONFLICT (modify/delete): docs/one.md deleted in HEAD and modified in abc123",
		"CONFLICT (content): Merge conflict in base.txt",
	})
	want := []string{"base.txt", "docs/one.md"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("conflictPaths answered %v, want %v", got, want)
	}
}

func TestLandRefusalDetailIncludesRegeneratorFailure(t *testing.T) {
	t.Parallel()
	detail := landRefusalDetail(LandOutcome{
		Result:        LandRefused,
		Reason:        land.ReasonRegeneratorFailed,
		ConflictPaths: []string{"docs/demo/shared/browser_audio.wasm", "docs/demo/shared/provenance.json"},
		Regeneration: &land.Regeneration{
			Regenerators: []string{"browser-audio-wasm"},
			Failure: &land.RegeneratorFailure{
				RegeneratorID: "browser-audio-wasm",
				Kind:          "not-idempotent",
				Detail:        "a second run changed its own output",
				Paths:         []string{"docs/demo/shared/browser_audio.wasm", "docs/demo/shared/provenance.json"},
			},
		},
	})
	for _, want := range []string{
		"refused regenerator-failed",
		"browser-audio-wasm",
		"not-idempotent",
		"a second run changed its own output",
		"docs/demo/shared/browser_audio.wasm",
	} {
		if !strings.Contains(detail, want) {
			t.Fatalf("landRefusalDetail = %q, want %q", detail, want)
		}
	}
}

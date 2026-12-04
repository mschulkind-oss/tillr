package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr/store"
)

func activeAlarmKinds(t *testing.T, storePath string) map[string]alarms.Alarm {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var list []alarms.Alarm
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		list, err = alarms.Read(r, time.Now(), nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]alarms.Alarm, len(list))
	for _, a := range list {
		out[a.Kind] = a
	}
	return out
}

func TestTrunkProofAlarms_RevertMachineryError(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-1")
	tip := strings.TrimSpace(runGitOut(t, f.root, "rev-parse", "HEAD"))
	// Record a landing for tip so revertLanding proceeds to buildRevert, where a file at
	// LaneRoot causes a revert machinery error (distinct from a merge conflict).
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, base_sha, head_sha, trunk_before, trunk_after, result, event_seq) VALUES ('l-1', 'item-1', 'run-1', 'v-1', 'b-1', 'h-1', 't-0', ?, 'landed', 1)`, tip)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	badLaneRoot := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badLaneRoot, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.cfg.LaneRoot = badLaneRoot
	l.cfg.Steps = &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: badLaneRoot, ReplayProgram: executable(t, "exit 0\n"), Now: time.Now}
	_, err = l.revertFromGateReplay(ctx, Candidate{ItemID: "item-1", LaneID: "lane-1"}, l.cfg.Steps.(ReplayStep), tip, tip, []string{"unit"}, GateOutcome{})
	if err == nil {
		t.Fatal("revertFromGateReplay succeeded with file LaneRoot, want machinery error")
	}
	got := activeAlarmKinds(t, f.storePath)
	if _, ok := got[alarms.RevertMachineryFailed]; !ok {
		t.Fatalf("alarms = %+v, want %s", got, alarms.RevertMachineryFailed)
	}
}

func TestTrunkProofAlarms_RollingUnknownAndRedUnfiled(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	steps := &ProcessSteps{
		Root:           f.root,
		Store:          f.storePath,
		LaneRoot:       f.laneRoot,
		RollingProgram: executable(t, "echo 'no verdict' >&2\nexit 2\n"),
		Now:            time.Now,
	}
	l.cfg.Steps = steps
	tip := strings.TrimSpace(runGitOut(t, f.root, "rev-parse", "HEAD"))

	if err := l.maybeRolling(ctx, tip, true, &LoopResult{}); err != nil {
		t.Fatalf("maybeRolling (unknown): %v", err)
	}
	got := activeAlarmKinds(t, f.storePath)
	if _, ok := got[alarms.RollingUnknown]; !ok {
		t.Fatalf("alarms after unknown rolling = %+v, want %s", got, alarms.RollingUnknown)
	}

	// Now make rolling fail with a named check, and seed a malformed open fixer row so filing fails (red-unfiled).
	steps.RollingProgram = executable(t, `python3 -c '
import json, os, sys
spans = os.environ["TILLR_GATE_SPANS_OUT"]
with open(spans, "w") as f:
    json.dump({"check_spans": [{"check_id": "unit", "status": "FAIL"}]}, f)
sys.exit(1)
'`)
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, rank, allowed_paths, updated_at) VALUES ('fixer-main-000000000000', 'bad', 'in-queue', 1, 'not-json', 1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES ('fixer-main-000000000000', 'trunk-green', 'the full gate is green at 000000000000 (red: unit)', 'not-done')`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	// Reset LastTipSHA so force=true runs again on tip.
	if err := l.saveRollingState(ctx, rollingState{WatermarkSHA: ""}); err != nil {
		t.Fatal(err)
	}
	if err := l.maybeRolling(ctx, tip, true, &LoopResult{}); err != nil {
		t.Fatalf("maybeRolling (red-unfiled): %v", err)
	}
	got = activeAlarmKinds(t, f.storePath)
	if _, ok := got[alarms.RollingRedUnfiled]; !ok {
		t.Fatalf("alarms after red-unfiled = %+v, want %s", got, alarms.RollingRedUnfiled)
	}
	if _, ok := got[alarms.RollingUnknown]; ok {
		t.Fatalf("rolling-unknown alarm should clear after red rolling judgment: %+v", got)
	}
}

func TestTrunkProofAlarms_BumpLandingsError(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)
	// Force bumpLandings to fail on revParse by using after-merge with an invalid Root.
	l.gatePolicy.LandingStrategy = "after-merge"
	l.cfg.Root = t.TempDir()
	if err := l.bumpLandings(ctx); err == nil {
		t.Fatal("bumpLandings succeeded on non-git root, want error")
	}
	got := activeAlarmKinds(t, f.storePath)
	if _, ok := got[alarms.BumpLandingsFailed]; !ok {
		t.Fatalf("alarms = %+v, want %s", got, alarms.BumpLandingsFailed)
	}
}

func TestTrunkProofAlarms_BaseReplayUnjudged(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-d17")
	l.cfg.Steps = &ProcessSteps{
		Root:          f.root,
		Store:         f.storePath,
		LaneRoot:      f.laneRoot,
		ReplayProgram: executable(t, "echo 'replay broke' >&2\nexit 2\n"),
		Now:           time.Now,
	}

	base := strings.TrimSpace(runGitOut(t, f.root, "rev-parse", "HEAD"))
	cand := Candidate{
		ItemID:  "item-d17",
		LaneID:  "lane-1",
		RunID:   "run-d17",
		BaseSHA: base,
		HeadSHA: base,
	}
	gate := GateOutcome{
		Outcome:       GateFailed,
		FailingChecks: []string{"unit"},
	}
	_, held, err := l.settleTrunkAlreadyRed(ctx, &cand, gate, &LoopResult{})
	if err != nil {
		t.Fatalf("settleTrunkAlreadyRed: %v", err)
	}
	if held {
		t.Fatal("settleTrunkAlreadyRed held candidate, want refusal")
	}
	if !strings.Contains(cand.RefusalDetail, "trunk replay could not judge") {
		t.Fatalf("RefusalDetail = %q, want 'trunk replay could not judge'", cand.RefusalDetail)
	}
	got := activeAlarmKinds(t, f.storePath)
	if _, ok := got[alarms.TrunkReplayUnknown]; !ok {
		t.Fatalf("alarms = %+v, want %s", got, alarms.TrunkReplayUnknown)
	}
}

func TestTrunkProofAlarms_GateFailureContextMalformedOrMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	gateProg := executable(t, "exit 1\n")
	steps := &ProcessSteps{
		Root:        root,
		Store:       filepath.Join(root, "absent.db"),
		GateProgram: gateProg,
		Now:         time.Now,
	}

	writeRunFile := func(runID, name, body string) string {
		p := filepath.Join(RunDir(root, runID), name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. Malformed gate.verdict.json -> gateFailureContextChecked returns error naming the file.
	badVerdict := writeRunFile("run-bad-verdict", GateVerdictRecord, "{not-json")
	if _, _, _, ferr := steps.gateFailureContextChecked(Candidate{ItemID: "item-1", LaneID: "lane-1", RunID: "run-bad-verdict", Worktree: root}, false); ferr == nil || !strings.Contains(ferr.Error(), badVerdict) {
		t.Fatalf("gateFailureContextChecked(bad verdict) err = %v, want error naming %s", ferr, badVerdict)
	}

	// 2. Malformed gate-spans.jsonl written by gate program -> GateErrored naming the file.
	badSpansSteps := &ProcessSteps{
		Root:  root,
		Store: filepath.Join(root, "absent.db"),
		GateProgram: executable(t, `printf '{not-json' > "$TILLR_GATE_SPANS_OUT"
exit 1
`),
		Now: time.Now,
	}
	badSpans := filepath.Join(RunDir(root, "run-bad-spans"), GateSpansFile)
	out, err := badSpansSteps.Gate(ctx, Candidate{ItemID: "item-1", LaneID: "lane-1", RunID: "run-bad-spans", Worktree: root})
	if err != nil {
		t.Fatalf("Gate(bad spans) err = %v", err)
	}
	if out.Outcome != GateErrored || !strings.Contains(out.ErrorDetail, badSpans) {
		t.Fatalf("Gate(bad spans) = (%s, %q), want (%s, naming %s)", out.Outcome, out.ErrorDetail, GateErrored, badSpans)
	}

	// 3. Missing gate.plan.json when gate.verdict.json exists -> GateErrored naming gate.plan.json.
	verdictEnvelope, _ := json.Marshal(map[string]any{
		"record_version": 1,
		"kind":           "gate.verdict",
		"id":             "v-1",
		"producer":       map[string]any{"system": "tillr", "utility": "tillr-gate", "version": "0.1.0"},
		"created_at":     "2026-12-01T00:00:00Z",
		"payload":        map[string]any{"checks": []any{}},
	})
	writeRunFile("run-missing-plan", GateVerdictRecord, string(verdictEnvelope))
	out, err = steps.Gate(ctx, Candidate{ItemID: "item-1", LaneID: "lane-1", RunID: "run-missing-plan", Worktree: root})
	if err != nil {
		t.Fatalf("Gate(missing plan) err = %v", err)
	}
	if out.Outcome != GateErrored || !strings.Contains(out.ErrorDetail, GatePlanRecord) {
		t.Fatalf("Gate(missing plan) = (%s, %q), want (%s, naming %s)", out.Outcome, out.ErrorDetail, GateErrored, GatePlanRecord)
	}

	// 4. Missing gate.spans.json when gate.verdict.json and gate.plan.json exist -> allowed even with requireRecords=true
	// (tillr-loop gate writes gate.verdict.json and gate.plan.json, never gate.spans.json).
	verdictFailEnvelope, _ := json.Marshal(map[string]any{
		"record_version": 1,
		"kind":           "gate.verdict",
		"id":             "v-fail",
		"producer":       map[string]any{"system": "tillr", "utility": "tillr-gate", "version": "0.1.0"},
		"created_at":     "2026-12-01T00:00:00Z",
		"payload": map[string]any{
			"checks": []map[string]any{{"check_id": "unit", "result": "fail"}},
		},
	})
	planEnvelope, _ := json.Marshal(map[string]any{
		"record_version": 1,
		"kind":           "gate.plan",
		"id":             "p-1",
		"producer":       map[string]any{"system": "tillr", "utility": "tillr-gate", "version": "0.1.0"},
		"created_at":     "2026-12-01T00:00:00Z",
		"payload": map[string]any{
			"checks": []map[string]any{{"check_id": "unit", "reads": []string{"a.go"}, "writes": []string{}}},
		},
	})
	writeRunFile("run-no-spans", GateVerdictRecord, string(verdictFailEnvelope))
	writeRunFile("run-no-spans", GatePlanRecord, string(planEnvelope))
	failing, _, watches, ferr := steps.gateFailureContextChecked(Candidate{ItemID: "item-1", LaneID: "lane-1", RunID: "run-no-spans", Worktree: root}, true)
	if ferr != nil {
		t.Fatalf("gateFailureContextChecked(no spans, requireRecords=true) err = %v, want nil", ferr)
	}
	if len(failing) != 1 || failing[0] != "unit" {
		t.Fatalf("failing checks = %v, want [unit]", failing)
	}
	if len(watches["unit"]) != 1 || watches["unit"][0] != "a.go" {
		t.Fatalf("watches[unit] = %v, want [a.go]", watches["unit"])
	}
}

func TestTrunkProofAlarms_CleanupErrors(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t)

	// 1. Rolling fails when stale gate-spans.jsonl cannot be removed (e.g. non-empty directory).
	laneRoot := t.TempDir()
	spansDir := filepath.Join(laneRoot, ".rolling", GateSpansFile)
	if err := os.MkdirAll(filepath.Join(spansDir, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spansDir, "nested", "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ps := &ProcessSteps{
		Root:           f.root,
		LaneRoot:       laneRoot,
		RollingProgram: "true",
		Now:            time.Now,
	}
	tip := strings.TrimSpace(runGitOut(t, f.root, "rev-parse", "HEAD"))
	if _, err := ps.Rolling(ctx, "", tip); err == nil {
		t.Fatal("Rolling succeeded despite unremovable stale spans directory, want error")
	}

	// 2. removeRevertTree returns error when work cannot be removed (read-only parent).
	roParent := filepath.Join(t.TempDir(), "ro")
	work := filepath.Join(roParent, "worktree")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roParent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roParent, 0o755) })
	if os.Geteuid() != 0 {
		if err := l.removeRevertTree(work); err == nil {
			t.Fatal("removeRevertTree succeeded on read-only parent, want error")
		}
	}

	// 3. PipelineCloseGraph returns error on malformed pipeline.jsonl.
	pipeRoot := t.TempDir()
	pipePath := filepath.Join(RunDir(pipeRoot, "run-bad-pipe"), "pipeline.jsonl")
	if err := os.MkdirAll(filepath.Dir(pipePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pipePath, []byte("{not-json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pipelineCloseGraph(pipeRoot, "run-bad-pipe"); err == nil {
		t.Fatal("pipelineCloseGraph succeeded on malformed pipeline.jsonl, want error")
	}
}

func TestTrunkProofAlarms_StartupRefusals(t *testing.T) {
	// D28: CheckPrograms refuses when FixerGateProgram is unset.
	root := t.TempDir()
	prog := executable(t, "echo tillr-step-argv-check-v1 >&2\nexit 0\n")
	steps := &ProcessSteps{
		Root:           root,
		Store:          filepath.Join(root, "absent.db"),
		GateProgram:    prog,
		LandProgram:    prog,
		VerdictProgram: prog,
	}
	var report bytes.Buffer
	err := steps.CheckPrograms(context.Background(), &report)
	if err == nil || !strings.Contains(err.Error(), "fixer gate") {
		t.Fatalf("CheckPrograms without FixerGateProgram = %v, want error naming fixer gate", err)
	}

	// D34: NewLoop refuses when executable digest is unavailable.
	f := newRefusalLoopFixture(t)
	origDigest := readBuildDigest
	readBuildDigest = func(string) string { return "" }
	t.Cleanup(func() { readBuildDigest = origDigest })

	_, err = NewLoop(LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Policy:   &Policy{Backends: map[string]Backend{"fixture": {Adapter: "fixture"}}},
		Steps:    &recordingSteps{},
		Stage:    &itemContentStager{},
		Now:      time.Now,
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "digest") {
		t.Fatalf("NewLoop without build digest = %v, want error naming digest", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected context.Canceled: %v", err)
	}
}

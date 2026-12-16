package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPlanPromptShowsExactDeliveryObjectShape(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		`{"kind": "repo", "write_paths": ["<file>"]}`,
		`{"kind": "fork", "fork": "<name>"}`,
		`{"kind": "both", "fork": "<name>", "write_paths": ["<file>"]}`,
		"JSON object",
	} {
		if !strings.Contains(deliveryPrompt, want) {
			t.Errorf("deliveryPrompt missing %q:\n%s", want, deliveryPrompt)
		}
	}

	raw, err := os.ReadFile("../../../config/tillr/workflows/planned-build@v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var w Workflow
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	planned := planDelivery(&w, "planned-build@v1", itemRow{ItemID: "item-a"}, map[string]bool{"pi": true}, false, false, false)
	if len(planned.Stages) == 0 || !strings.Contains(planned.Stages[0].Prompt, `{"kind": "repo", "write_paths": ["<file>"]}`) {
		t.Fatalf("planned-build plan stage prompt missing exact delivery object shape:\n%s", planned.Stages[0].Prompt)
	}
}

func TestClassifyDeliveryRejectsBareRepoString(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
	path := filepath.Join(t.TempDir(), deliveryOutput)
	writeForkFile(t, path, `"repo"`)

	d, err := classifyDelivery(root, []nodeArtifact{{Name: deliveryOutput, Type: "json", Location: path}}, true)
	if err == nil || d != nil {
		t.Fatalf("bare string \"repo\" must be refused, got decision=%+v err=%v", d, err)
	}
	var parseErr deliveryParseError
	if !errors.As(err, &parseErr) {
		t.Fatalf("want deliveryParseError, got %T: %v", err, err)
	}
	const wantErr = "json: cannot unmarshal string into Go value of type boundary.DeliveryDecision"
	if err.Error() != wantErr {
		t.Fatalf("parse error = %q, want %q", err.Error(), wantErr)
	}
}

type malformedDeliveryPlanSteps struct {
	*workflowSteps
	requests     []run.Request
	sessions     []string
	firstOutput  string
	commitSHA    string
	landedHeads  []string
	sawPreserved bool
}

func (s *malformedDeliveryPlanSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.requests = append(s.requests, req)
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	sess, err := ReadSessionID(laneDir)
	if err != nil {
		return run.Record{}, "", err
	}
	s.sessions = append(s.sessions, sess)

	target := filepath.Join(laneDir, WorktreeDir)
	outDir := nodeOutputsDir(s.f.root, req.RunID)
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return run.Record{}, "", err
	}

	if len(s.requests) == 1 {
		// Turn 1: the read-only planner commits nothing and writes the bare JSON
		// string "repo" as its delivery output.
		s.commitSHA = strings.TrimSpace(runGit(s.t, target, "rev-parse", "HEAD"))
		firstOutput := s.firstOutput
		if firstOutput == "" {
			firstOutput = `"repo"`
		}
		writeForkFile(s.t, filepath.Join(outDir, deliveryOutput), firstOutput)
	} else {
		// Turn 2: same session resumes on the unchanged HEAD, then writes the
		// corrected delivery JSON object.
		head := strings.TrimSpace(runGit(s.t, target, "rev-parse", "HEAD"))
		if head != s.commitSHA {
			s.t.Errorf("resumed planner HEAD = %s, want unchanged %s", head, s.commitSHA)
		}
		s.sawPreserved = true
		writeForkFile(s.t, filepath.Join(outDir, deliveryOutput), `{"kind": "repo", "write_paths": ["a.txt"]}`)
	}

	report := "RESULT: done\n"
	reportPath := filepath.Join(laneDir, "report.md")
	writeForkFile(s.t, reportPath, report)
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-11-22T12:39:00Z",
		FinishedAt:   "2026-11-22T12:39:05Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, nil
}

func (s *malformedDeliveryPlanSteps) Gate(context.Context, Candidate) (GateOutcome, error) {
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *malformedDeliveryPlanSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.landedHeads = append(s.landedHeads, c.HeadSHA)
	return s.workflowSteps.Land(ctx, c)
}

func TestClassifyNoDecisionRecordsDistinctNonAlertingStep(t *testing.T) {
	f, l, baseSteps := workflowLoopFixture(t, "")
	declareWorkerResumeFixture(t, l)
	l.cfg.Policy.Seats["plan"] = "fixture"
	l.cfg.Policy.Seats["verify"] = "fixture"
	l.cfg.Policy.Seats["build"] = "fixture"

	raw, err := os.ReadFile("../../../config/tillr/workflows/planned-build@v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"config/tillr/workflows", "bin"} {
		if err := os.MkdirAll(filepath.Join(f.root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/planned-build@v1.json"), string(raw))
	writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".forks/\n")
	runGit(t, f.root, "add", "config/tillr/workflows/planned-build@v1.json", "bin/pi-forks.list", ".gitignore")
	runGit(t, f.root, "commit", "-qm", "add workflow and fork catalog")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='planned-build@v1', seat='build', allowed_paths='["tools/item-a/"]' WHERE item_id='item-a'`)
		return err
	})

	steps := &malformedDeliveryPlanSteps{workflowSteps: baseSteps, firstOutput: `{"outcome":"no-decision","reason":"cross-package ambiguity"}`}
	l.cfg.Steps = steps
	var result LoopResult
	graphPass(t, l, &result)
	graphPass(t, l, &result)
	if result.RefusedSteps[RefusalClassifyNoDecision] != 1 || result.RefusedSteps[RefusalPlanOutput] != 0 {
		t.Fatalf("no-decision refusal steps = %+v, want only %s", result.RefusedSteps, RefusalClassifyNoDecision)
	}
	var recordedStep string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.Reader().QueryRow(`SELECT json_extract(payload,'$.step') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, RefusalKind).Scan(&recordedStep)
	})
	if recordedStep != RefusalClassifyNoDecision {
		t.Fatalf("recorded refusal step = %q, want %q", recordedStep, RefusalClassifyNoDecision)
	}

	// The no-decision turn returns to the same planner session, not a run-link-missing hold.
	var next *Decision
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" {
			d := p.decision
			next = &d
			break
		}
	}
	if next == nil {
		t.Fatal("missing next plan decision for item-a")
	}
	if next.Action != ActionDispatch || next.Reason != ReasonReturned || next.Returned == nil || next.Returned.Cause != RefusalClassifyNoDecision {
		t.Fatalf("no-decision item must return to planner: action=%s reason=%s returned=%+v", next.Action, next.Reason, next.Returned)
	}
	if next.RunRequest == nil || !next.RunRequest.SessionTurn || next.WorkerSessionReason != "resumed-worker" {
		t.Fatalf("expected resumed planner session turn, got sessionTurn=%v reason=%q", next.RunRequest != nil && next.RunRequest.SessionTurn, next.WorkerSessionReason)
	}
	if want := filepath.Join(nodeOutputsDir(f.root, next.RunRequest.RunID), deliveryOutput); !strings.Contains(next.RunRequest.ResumePrompt, want) {
		t.Fatalf("resume prompt missing delivery output %q:\n%s", want, next.RunRequest.ResumePrompt)
	}

	// Pass 2 settles the resumed planner's corrected delivery without a new refusal.
	var secondResult LoopResult
	graphPass(t, l, &secondResult)
	graphPass(t, l, &secondResult)
	if len(steps.requests) != 2 || !steps.requests[1].SessionTurn {
		t.Fatalf("want a resumed second planner turn, got %d requests", len(steps.requests))
	}
	if secondResult.RefusedSteps[RefusalClassifyNoDecision] != 0 || secondResult.RefusedSteps[RefusalPlanOutput] != 0 {
		t.Fatalf("resumed pass must settle cleanly, got refusals %+v", secondResult.RefusedSteps)
	}
}

func TestPlanOutputMalformedDeliveryReturnsToSameSession(t *testing.T) {
	f, l, baseSteps := workflowLoopFixture(t, "")
	declareWorkerResumeFixture(t, l)
	l.cfg.Policy.Seats["plan"] = "fixture"
	l.cfg.Policy.Seats["verify"] = "fixture"
	l.cfg.Policy.Seats["build"] = "fixture"

	raw, err := os.ReadFile("../../../config/tillr/workflows/planned-build@v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/planned-build@v1.json"), string(raw))
	writeForkFile(t, filepath.Join(f.root, "bin/pi-forks.list"), "upstream/pi patch/pi\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".forks/\n")
	runGit(t, f.root, "add", "config/tillr/workflows/planned-build@v1.json", "bin/pi-forks.list", ".gitignore")
	runGit(t, f.root, "commit", "-qm", "add workflow and fork catalog")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='planned-build@v1', seat='build', allowed_paths='["tools/item-a/"]' WHERE item_id='item-a'`)
		return err
	})

	steps := &malformedDeliveryPlanSteps{workflowSteps: baseSteps}
	l.cfg.Steps = steps

	// Pass 1: planner runs, writes bare "repo"; next pass settles it with RefusalPlanOutput.
	var firstResult LoopResult
	graphPass(t, l, &firstResult)
	graphPass(t, l, &firstResult)
	if firstResult.RefusedSteps[RefusalPlanOutput] != 1 {
		t.Fatalf("want 1 %s refusal, got %+v", RefusalPlanOutput, firstResult.RefusedSteps)
	}
	if firstResult.RefusedSteps[RefusalNodeOutput] != 0 {
		t.Fatalf("unparseable delivery output must not use %s, got %+v", RefusalNodeOutput, firstResult.RefusedSteps)
	}

	const wantParseErr = "json: cannot unmarshal string into Go value of type boundary.DeliveryDecision"
	var recordedStep, recordedDetail string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return tx.Reader().QueryRow(
			`SELECT json_extract(payload,'$.step'), json_extract(payload,'$.detail') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`,
			RefusalKind,
		).Scan(&recordedStep, &recordedDetail)
	})
	if recordedStep != RefusalPlanOutput || recordedDetail != wantParseErr {
		t.Fatalf("recorded refusal = (%q, %q), want (%q, %q)", recordedStep, recordedDetail, RefusalPlanOutput, wantParseErr)
	}

	// Inspect the next plan: item must NOT be held for the operator; it must resume the same planner session.
	plans := mustPlan(t, l)
	var next *Decision
	for i := range plans {
		if plans[i].decision.ItemID == "item-a" {
			d := plans[i].decision
			next = &d
			break
		}
	}
	if next == nil {
		t.Fatal("missing next plan decision for item-a")
	}
	if next.Action != ActionDispatch || next.Reason != ReasonReturned {
		t.Fatalf("item must return to planner, not hold: action=%s reason=%s", next.Action, next.Reason)
	}
	if next.RunRequest == nil || !next.RunRequest.SessionTurn || next.WorkerSessionReason != "resumed-worker" {
		t.Fatalf("expected resumed planner session turn, got sessionTurn=%v reason=%q", next.RunRequest != nil && next.RunRequest.SessionTurn, next.WorkerSessionReason)
	}
	if next.LaneID != steps.requests[0].LaneID {
		t.Fatalf("resumed on lane %s, want %s", next.LaneID, steps.requests[0].LaneID)
	}
	for _, want := range []string{
		wantParseErr,
		`{"kind": "repo", "write_paths": ["<file>"]}`,
		`{"kind": "fork", "fork": "<name>"}`,
		`{"kind": "both", "fork": "<name>", "write_paths": ["<file>"]}`,
		filepath.Join(nodeOutputsDir(f.root, next.RunRequest.RunID), deliveryOutput),
	} {
		if !strings.Contains(next.RunRequest.ResumePrompt, want) {
			t.Errorf("resume prompt missing %q:\n%s", want, next.RunRequest.ResumePrompt)
		}
	}

	// Pass 2: resumed planner writes {"kind": "repo"}; next pass settles the plan node.
	var secondResult LoopResult
	graphPass(t, l, &secondResult)
	graphPass(t, l, &secondResult)
	if len(steps.requests) != 2 {
		t.Fatalf("want 2 planner runs, got %d", len(steps.requests))
	}
	if !steps.requests[1].SessionTurn {
		t.Fatal("second planner run was not a resumed SessionTurn")
	}
	if steps.sessions[0] == "" || steps.sessions[1] != steps.sessions[0] {
		t.Fatalf("planner session changed: first=%q second=%q", steps.sessions[0], steps.sessions[1])
	}
	if !steps.sawPreserved {
		t.Fatal("resumed planner did not receive its session HEAD")
	}
	if len(steps.landedHeads) != 0 {
		t.Fatalf("read-only plan must not land a candidate: landed heads = %v", steps.landedHeads)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var outcome string
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id='item-a' AND node_id='plan' ORDER BY rowid DESC LIMIT 1`).Scan(&outcome); err != nil {
			return err
		}
		if outcome != "passed" {
			t.Fatalf("plan outcome = %q, want passed; secondResult=%+v", outcome, secondResult)
		}
		return nil
	})
}

package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type zeroOQSteps struct {
	recordingSteps
	t         *testing.T
	f         refusalLoopFixture
	gateCalls int
	sessions  []string
	briefs    []string
	onRun     func(call int, req run.Request, target string)
}

func (s *zeroOQSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	dir := filepath.Join(s.f.laneRoot, req.LaneID)
	session, err := ReadSessionID(dir)
	if err != nil {
		return run.Record{}, "", err
	}
	s.sessions = append(s.sessions, session)
	raw, err := os.ReadFile(filepath.Join(dir, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	s.briefs = append(s.briefs, string(raw))
	target := filepath.Join(dir, WorktreeDir)
	call := len(s.sessions)
	if s.onRun != nil {
		s.onRun(call, req, target)
	}
	durable := run.DurableDir(dir, req.RunID)
	if err := os.MkdirAll(durable, 0o755); err != nil {
		return run.Record{}, "", err
	}
	log := filepath.Join(durable, "stream.jsonl")
	transcript := filepath.Join(durable, "transcript.jsonl")
	stream := fmt.Sprintf(`{"type":"session","id":%q,"transcript":%q}
{"type":"turn_end","message":{"role":"assistant","model":"fixture-model","timestamp":1794700800000,"usage":{"input":10,"cacheRead":50,"cacheWrite":20,"output":5,"cacheLifetimeSeconds":3600}}}
`, session, transcript)
	writeForkFile(s.t, transcript, stream)
	writeForkFile(s.t, log, stream)
	report := filepath.Join(durable, "report.md")
	writeForkFile(s.t, report, "Done.\nRESULT: done\n")
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID,
		Backend: req.Backend, Route: "fixture-model",
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: log}, {Kind: "report", Ref: report}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "Done.\nRESULT: done\n", nil
}

func (s *zeroOQSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.gateCalls++
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *zeroOQSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land candidate")
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, c.ItemID, c.RunID, runGit(s.t, s.f.root, "rev-parse", "HEAD"), 1); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, c.ItemID)
		return err
	})
	return LandOutcome{Result: LandLanded}, nil
}

func TestZeroOQStageMismatchRefusedAndReturnedToWarmDesigner(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-other")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DESIGN\nstatus: in-review\n---\n# Example\n")
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial design")

	indexFile := filepath.Join(t.TempDir(), "index-stub.json")
	writeIndex := func(stage, status string) {
		payload := map[string]any{
			"index": map[string]any{
				"config": map[string]any{
					"stages": map[string]string{
						"SKETCH":  "open",
						"DESIGN":  "open",
						"DECIDED": "ready",
						"BUILT":   "built",
					},
				},
				"documents": []map[string]any{
					{
						"path":      "docs/design/example.md",
						"stage":     stage,
						"status":    status,
						"questions": []any{},
					},
				},
			},
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(indexFile, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeIndex("DESIGN", "in-review")

	var steps *zeroOQSteps
	steps = &zeroOQSteps{
		t: t,
		f: f,
		onRun: func(call int, req run.Request, target string) {
			if call == 1 {
				writeForkFile(t, filepath.Join(target, "docs/design/example.md"), "---\ntitle: Example\nstage: DESIGN\nstatus: in-review\n---\n# Example\n\nStill open with zero OQ.\n")
				runGit(t, target, "add", "docs/design/example.md")
				runGit(t, target, "commit", "-qm", "design: zero oq open stage")
				return
			}
			writeForkFile(t, filepath.Join(target, "docs/design/example.md"), "---\ntitle: Example\nstage: DECIDED\nstatus: accepted\n---\n# Example\n\nReady to plan.\n")
			writeIndex("DECIDED", "accepted")
			runGit(t, target, "add", "docs/design/example.md")
			runGit(t, target, "commit", "-qm", "design: stamp decided")
		},
	}

	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{"design": "fixture", "build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	setDesignFence(t, f, "item-other", "docs/design/example.md")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='design', design_doc='docs/design/example.md', body_ref='' WHERE item_id='item-other'`)
		return err
	})

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	result, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("l.Run: %v", err)
	}
	if result.RefusedSteps[RefusalDesignZeroOQStageMismatch] != 1 {
		t.Fatalf("RefusedSteps[%s] = %d, want 1 (all=%+v)", RefusalDesignZeroOQStageMismatch, result.RefusedSteps[RefusalDesignZeroOQStageMismatch], result.RefusedSteps)
	}
	if result.Landed != 1 {
		t.Fatalf("Landed = %d, want 1", result.Landed)
	}
	if steps.gateCalls != 1 {
		t.Fatalf("gateCalls = %d, want 1 (refused candidate must not reach gate)", steps.gateCalls)
	}
	if len(steps.sessions) != 2 || steps.sessions[0] == "" || steps.sessions[0] != steps.sessions[1] {
		t.Fatalf("expected second run to resume warm designer session %q, got sessions=%v", steps.sessions[0], steps.sessions)
	}
	if !strings.Contains(steps.briefs[1], "zero unanswered question directives") {
		t.Fatalf("expected second brief to mention zero unanswered question directives, got:\n%s", steps.briefs[1])
	}
}

func TestZeroOQStageMismatchAllowsNonDesignAndCompanionPlan(t *testing.T) {
	indexCmd := []string{"sh", "-c", `printf '%s\n' '{"index":{"config":{"stages":{"SKETCH":"open","DESIGN":"open","DECIDED":"ready"}},"documents":[{"path":"docs/design/example.md","stage":"DESIGN","status":"in-review","questions":[]},{"path":"docs/design/example-plan.md","stage":"SKETCH","status":"draft","questions":[]}]}}'`}

	t.Run("non-design build seat allowed", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-other")
		if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "---\ntitle: Example\nstage: DESIGN\nstatus: in-review\n---\n# Example\n")
		writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "docs: initial design")

		steps := &zeroOQSteps{
			t: t,
			f: f,
			onRun: func(call int, req run.Request, target string) {
				writeForkFile(t, filepath.Join(target, "docs/design/example.md"), "---\ntitle: Example\nstage: DESIGN\nstatus: in-review\n---\n# Example\n\nBuild edit.\n")
				runGit(t, target, "add", "docs/design/example.md")
				runGit(t, target, "commit", "-qm", "build: touch design")
			},
		}
		stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		l := f.loop(t, steps, stage)
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.QuestionsCmd = indexCmd
		l.cfg.Policy.Seats = map[string]string{"design": "fixture", "build": "fixture"}
		l.cfg.Policy.Backends["fixture"] = Backend{Adapter: fixtureAdapterPath(t), Model: "fixture-model"}
		holdWALKeeper(t, f.storePath)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='build', design_doc='', body_ref='', allowed_paths='["docs/design/"]' WHERE item_id='item-other'`)
			return err
		})
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		result, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("l.Run: %v", err)
		}
		if result.RefusedSteps[RefusalDesignZeroOQStageMismatch] != 0 || result.Landed != 1 {
			t.Fatalf("unexpected refusal for build seat: %+v", result)
		}
	})

	t.Run("companion plan file allowed for design seat", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-other")
		writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "init")

		steps := &zeroOQSteps{
			t: t,
			f: f,
			onRun: func(call int, req run.Request, target string) {
				if err := os.MkdirAll(filepath.Join(target, "docs/design"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeForkFile(t, filepath.Join(target, "docs/design/example-plan.md"), "---\ntitle: Example plan\nstage: SKETCH\nstatus: draft\n---\n# Plan\n")
				runGit(t, target, "add", "docs/design/example-plan.md")
				runGit(t, target, "commit", "-qm", "design: add plan")
			},
		}
		stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		l := f.loop(t, steps, stage)
		l.cfg.QuestionsCmd = indexCmd
		l.cfg.Policy.Seats = map[string]string{"design": "fixture", "build": "fixture"}
		l.cfg.Policy.Backends["fixture"] = Backend{Adapter: fixtureAdapterPath(t), Model: "fixture-model"}
		holdWALKeeper(t, f.storePath)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='design', design_doc='', body_ref='', allowed_paths='["docs/design/"]' WHERE item_id='item-other'`)
			return err
		})
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		result, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("l.Run: %v", err)
		}
		if result.RefusedSteps[RefusalDesignZeroOQStageMismatch] != 0 || result.Landed != 1 {
			t.Fatalf("unexpected refusal for companion plan: %+v", result)
		}
	})
}

func TestSeatDesignColdBriefStatesZeroOQStageRule(t *testing.T) {
	ctx := context.Background()
	template, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"))
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"When zero unanswered questions remain",
		"`status: accepted`",
		"`stage: DECIDED`",
		"keep an open question directive",
		"design-zero-oq-stage-mismatch",
	} {
		if !strings.Contains(DesignOpenQuestionRule, want) {
			t.Fatalf("DesignOpenQuestionRule missing %q: %q", want, DesignOpenQuestionRule)
		}
	}

	t.Run("item seat=design cold brief", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-a")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET seat='design' WHERE item_id='item-a'`)
			return err
		})
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		stager := &LaneStager{
			Root:     f.root,
			LaneRoot: f.laneRoot,
			Store:    f.storePath,
			Template: template,
		}
		spec := StageSpec{
			LaneID:     "lane-cold-design",
			ItemID:     "item-a",
			RunID:      "run-cold-design",
			Backend:    "fixture",
			BaseSHA:    base,
			WorkingDir: WorktreeDir,
		}
		if err := stager.Stage(ctx, spec); err != nil {
			t.Fatalf("Stage: %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-cold-design", BriefFile))
		if err != nil {
			t.Fatalf("ReadFile: %v", err)
		}
		brief := string(raw)
		if !strings.Contains(brief, DesignOpenQuestionRule) {
			t.Fatalf("cold seat=design brief missing DesignOpenQuestionRule:\n%s", brief)
		}
		for _, want := range []string{"`status: accepted`", "`stage: DECIDED`", "open question directive", "design-zero-oq-stage-mismatch"} {
			if !strings.Contains(brief, want) {
				t.Fatalf("cold seat=design brief missing %q:\n%s", want, brief)
			}
		}
	})

	t.Run("workflow node seat=design cold brief", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-a")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		stager := &LaneStager{
			Root:     f.root,
			LaneRoot: f.laneRoot,
			Store:    f.storePath,
			Template: template,
		}
		for i, tc := range []struct {
			seat string
			want bool
		}{
			{seat: "design", want: true},
			{seat: "build", want: false},
		} {
			spec := StageSpec{
				LaneID:     "lane-node-cold",
				ItemID:     "item-a",
				RunID:      "run-node-" + tc.seat,
				Backend:    "fixture",
				BaseSHA:    base,
				WorkingDir: WorktreeDir,
				Node:       &WorkflowStage{ID: "step-" + tc.seat, Kind: "agent", Seat: tc.seat, Access: "write"},
			}
			if i > 0 {
				spec.Continue = true
			}
			if err := stager.Stage(ctx, spec); err != nil {
				t.Fatalf("Stage(%s): %v", tc.seat, err)
			}
			raw, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-node-cold", BriefFile))
			if err != nil {
				t.Fatalf("ReadFile(%s): %v", tc.seat, err)
			}
			if got := strings.Contains(string(raw), "design-zero-oq-stage-mismatch"); got != tc.want {
				t.Fatalf("Stage(%s): cold brief contains zero-OQ stage rule = %v, want %v", tc.seat, got, tc.want)
			}
		}
	})
}

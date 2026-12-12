package drain

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // git blob identity
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func testBlobSHA(text string) string {
	h := sha1.New() //nolint:gosec
	fmt.Fprintf(h, "blob %d\x00", len(text))
	h.Write([]byte(text))
	return fmt.Sprintf("%x", h.Sum(nil))
}

type zeroOQTransitionSteps struct {
	zeroOQSteps
	syncSteps *ProcessSteps
	noChange  func(call int, req run.Request, target string) bool
	runs      []run.Request
}

func (s *zeroOQTransitionSteps) Sync(ctx context.Context) (SyncOutcome, error) {
	return s.syncSteps.Sync(ctx)
}

func (s *zeroOQTransitionSteps) ItemState(ctx context.Context, itemID, runID, state string, wait ...item.WaitingOn) error {
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID)
		return err
	})
	return nil
}

func (s *zeroOQTransitionSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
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
	if req.NodeID == "verify" {
		head := runGit(s.t, target, "rev-parse", "HEAD")
		tree := runGit(s.t, target, "rev-parse", head+"^{tree}")
		var verdicts []item.JudgeEntry
		fixtureRead(s.t, s.f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT criterion_id,text,claim_class FROM item_criteria WHERE item_id=? ORDER BY criterion_id`, req.ItemID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, text, class string
				if err := rows.Scan(&id, &text, &class); err != nil {
					return err
				}
				verdicts = append(verdicts, item.JudgeEntry{
					CriterionID:   id,
					CriterionHash: item.CriterionHash(text),
					Verdict:       item.VerdictDone,
					ClaimClass:    class,
					Reason:        "verified",
					Evidence:      []string{"node:verify"},
				})
			}
			return rows.Err()
		})
		rawEval, err := json.Marshal(item.JudgeOutput{
			EvaluatedHead: head,
			EvaluatedTree: tree,
			Outcome:       "pass",
			Verdicts:      verdicts,
		})
		if err != nil {
			s.t.Fatal(err)
		}
		writeZeroOQFile(s.t, filepath.Join(run.DurableDir(dir, req.RunID), "eval.output"), string(rawEval))
	}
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
	reportText := "Done.\nRESULT: done\n"
	if s.noChange != nil && s.noChange(call, req, target) {
		reportText = "CAUSE: already built\nEVIDENCE: HEAD satisfies design\nWHY_NO_CHANGE: all pieces landed\nRESULT: no_change\n"
	}
	reportPath := filepath.Join(durable, "report.md")
	writeZeroOQFile(s.t, reportPath, reportText)
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID,
		Backend: req.Backend, Route: "fixture-model",
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: log}, {Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, reportText, nil
}

func (s *zeroOQTransitionSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land candidate "+c.ItemID)
	tip := runGit(s.t, s.f.root, "rev-parse", "HEAD")
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		if err := appendEffect(tx, land.LandingKind, c.RunID, map[string]string{"item_id": c.ItemID, "result": "landed"}, time.Now()); err != nil {
			return err
		}
		var seq int
		if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
			return err
		}
		return recordFixtureLanding(tx, c.ItemID, c.RunID, tip, seq)
	})
	return LandOutcome{Result: LandLanded, TrunkAfter: tip}, nil
}

func writeZeroOQFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, path, content)
}

func TestZeroOQWaitsOnPieces(t *testing.T) {
	root := t.TempDir()
	designText := "---\ntitle: D\nstage: DECIDED\nstatus: accepted\n---\n# D\n"
	writeZeroOQFile(t, filepath.Join(root, "docs/design/d.md"), designText)

	def, _ := definition.GitLanding()
	p := &planner{
		DocumentRoot: root,
		Definition:   &def,
		Questions: &stubDesignQuestionSource{
			present:    true,
			unanswered: nil,
		},
	}
	designItem := itemRow{ItemID: "item-design-design-d", DesignDoc: "docs/design/d.md", State: StateInQueue, Seat: "plan"}

	t.Run("no companion plan clears hold for plan dispatch", func(t *testing.T) {
		p.Items = []itemRow{designItem}
		if got := p.QuestionState(designItem); got.Reason != "" {
			t.Fatalf("questionState without plan = %+v, want empty", got)
		}
	})

	t.Run("current plan with unfinished piece holds on waits-on-pieces", func(t *testing.T) {
		planText := "---\nstage: DECIDED\nplanning-actions: none\n---\n# Plan\n**Design stamped at:** `" + testBlobSHA(designText) + "`\n## Tasks\n"
		writeZeroOQFile(t, filepath.Join(root, "docs/design/d-plan.md"), planText)
		p.Items = []itemRow{
			designItem,
			{ItemID: "item-d-t1", DesignDoc: "docs/design/d.md", State: StateInQueue, Seat: "build"},
		}
		if got := p.QuestionState(designItem); got.Reason != ReasonWaitsOnPieces {
			t.Fatalf("questionState with unfinished piece = %+v, want %q", got, ReasonWaitsOnPieces)
		}
	})

	t.Run("all companion pieces finished clears waits-on-pieces", func(t *testing.T) {
		p.Items = []itemRow{
			designItem,
			{ItemID: "item-d-t1", DesignDoc: "docs/design/d.md", State: StateLanded, Seat: "build"},
			{ItemID: "item-d-t2", DesignDoc: "docs/design/d.md", State: "resolved-elsewhere", Seat: "build"},
		}
		if got := p.QuestionState(designItem); got.Reason != "" {
			t.Fatalf("questionState with all pieces finished = %+v, want empty", got)
		}
	})
}

type stubDesignQuestionSource struct {
	present    bool
	unanswered []Question
}

func (s *stubDesignQuestionSource) Document(string) (DocumentQuestions, error) {
	return DocumentQuestions{Present: s.present, Questions: s.unanswered}, nil
}

func (s *stubDesignQuestionSource) DesignUnansweredQuestions(string) ([]Question, error) {
	return s.unanswered, nil
}

func TestZeroOQCompletionBuiltStampsDesignAndPlan(t *testing.T) {
	f, l, base, id := setupMirroredAcceptedDesignFixture(t, "complete-built")
	planPath := "docs/design/complete-built-plan.md"
	designBytes, err := os.ReadFile(filepath.Join(f.root, "docs/design/complete-built.md"))
	if err != nil {
		t.Fatal(err)
	}
	planText := "---\nstatus: accepted\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - complete-built.md\n---\n\n# Plan\n\n**Design stamped at:** `" + testBlobSHA(string(designBytes)) + "`\n\n## Tasks\n"
	writeForkFile(t, filepath.Join(f.root, planPath), planText)
	runGit(t, f.root, "add", planPath)
	runGit(t, f.root, "commit", "-qm", "add companion plan")

	steps := &mirroredPlanSteps{workflowSteps: base, mode: "no-change"}
	l.cfg.Steps = steps

	result := &LoopResult{}
	for i := 0; i < 20 && itemStateInStore(t, f, id) == "in-queue"; i++ {
		graphPass(t, l, result)
	}

	docBytes, err := os.ReadFile(filepath.Join(f.root, "docs/design/complete-built.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docBytes), "stage: BUILT") {
		t.Fatalf("design doc not stamped stage: BUILT:\n%s", string(docBytes))
	}
	planBytes, err := os.ReadFile(filepath.Join(f.root, planPath))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(planBytes), "stage: BUILT") {
		t.Fatalf("companion plan not stamped stage: BUILT:\n%s", string(planBytes))
	}
}

func TestZeroOQTransitionEndToEndMirrored(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-seed-roadmap")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	writeForkFile(t, filepath.Join(f.root, "docs/roadmap.md"), "# Roadmap\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "initial repo")

	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeIndex := func(docStage, docStatus, planStage string) {
		docs := []map[string]any{}
		if docStage != "" {
			docs = append(docs, map[string]any{
				"path":      "docs/design/feat.md",
				"stage":     docStage,
				"status":    docStatus,
				"questions": []any{},
			})
		}
		if planStage != "" {
			docs = append(docs, map[string]any{
				"path":      "docs/design/feat-plan.md",
				"stage":     planStage,
				"status":    "accepted",
				"questions": []any{},
			})
		}
		raw, err := json.Marshal(map[string]any{
			"index": map[string]any{
				"config": map[string]any{
					"stages": map[string]string{
						"SKETCH":    "open",
						"DESIGN":    "open",
						"DECIDED":   "ready",
						"BUILT":     "built",
						"GRADUATED": "done",
					},
				},
				"documents": docs,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, indexFile, string(raw))
	}
	writeIndex("", "", "")

	designContent := "---\ntitle: Feature\nstatus: accepted\nstage: DECIDED\n---\n# Feature\n"
	designBlob := testBlobSHA(designContent)
	planContent := fmt.Sprintf(`---
title: Feature Plan
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - feat.md
---

# Feature Plan

**Design stamped at:** %s

## Tasks

### Task t1: First piece
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Create part one.

### Task t2: Second piece
- **After:** t1
- **Seat:** build
- **Criteria:**
  - **c1:** Create part two.
`, "`"+designBlob+"`")

	itemBin := buildTillrItemForTest(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	questionsCmd := []string{"cat", indexFile}
	syncSteps := &ProcessSteps{
		Root:         f.root,
		Store:        f.storePath,
		ItemBin:      itemBin,
		QuestionsCmd: questionsCmd,
		Now:          func() time.Time { return now },
	}

	var steps *zeroOQTransitionSteps
	steps = &zeroOQTransitionSteps{
		syncSteps: syncSteps,
		zeroOQSteps: zeroOQSteps{
			t: t,
			f: f,
			onRun: func(call int, req run.Request, target string) {
				switch req.ItemID {
				case "item-seed-roadmap":
					writeZeroOQFile(t, filepath.Join(target, "docs/roadmap.md"), "# Roadmap\n- [Feature](design/feat.md)\n")
					writeZeroOQFile(t, filepath.Join(target, "docs/design/feat.md"), designContent)
					writeIndex("DECIDED", "accepted", "")
					runGit(t, target, "add", "docs/roadmap.md", "docs/design/feat.md")
					runGit(t, target, "commit", "-qm", "docs: add decided feature design")
				case "item-design-design-feat":
					if req.NodeID != "work" {
						return
					}
					if _, err := os.Stat(filepath.Join(target, "docs/design/feat-plan.md")); os.IsNotExist(err) {
						writeZeroOQFile(t, filepath.Join(target, "docs/design/feat-plan.md"), planContent)
						writeIndex("DECIDED", "accepted", "DECIDED")
						runGit(t, target, "add", "docs/design/feat-plan.md")
						runGit(t, target, "commit", "-qm", "plan: write feat-plan.md")
						return
					}
					// Completion plan pass after all pieces finish.
					builtDesign := strings.Replace(designContent, "stage: DECIDED", "stage: BUILT", 1)
					builtPlan := strings.Replace(planContent, "stage: DECIDED", "stage: BUILT", 1)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/feat.md"), builtDesign)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/feat-plan.md"), builtPlan)
					writeIndex("BUILT", "accepted", "BUILT")
					runGit(t, target, "add", "docs/design/feat.md", "docs/design/feat-plan.md")
					runGit(t, target, "commit", "-qm", "docs: mark feat built")
				case "item-feat-t1":
					writeZeroOQFile(t, filepath.Join(target, "part1.txt"), "one\n")
					runGit(t, target, "add", "part1.txt")
					runGit(t, target, "commit", "-qm", "feat: part 1")
				case "item-feat-t2":
					writeZeroOQFile(t, filepath.Join(target, "part2.txt"), "two\n")
					runGit(t, target, "add", "part2.txt")
					runGit(t, target, "commit", "-qm", "feat: part 2")
				case "item-graduate-design-feat":
					gradDesign := strings.Replace(designContent, "stage: DECIDED", "stage: GRADUATED", 1)
					gradPlan := strings.Replace(planContent, "stage: DECIDED", "stage: GRADUATED", 1)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/feat.md"), gradDesign)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/feat-plan.md"), gradPlan)
					writeIndex("GRADUATED", "accepted", "GRADUATED")
					runGit(t, target, "add", "docs/design/feat.md", "docs/design/feat-plan.md")
					runGit(t, target, "commit", "-qm", "docs: graduate feat")
				default:
					t.Fatalf("unexpected run for item %s", req.ItemID)
				}
			},
		},
	}

	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.QuestionsCmd = questionsCmd
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "design": "fixture", "build": "fixture", "verify": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	var logBuf bytes.Buffer
	l.cfg.Report = &logBuf
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	res, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("loop.Run: %v\nlog:\n%s", err, logBuf.String())
	}
	if res.Stop != StopQueueDrained {
		t.Fatalf("stop = %s (%s), want %s\nlog:\n%s", res.Stop, res.Detail, StopQueueDrained, logBuf.String())
	}

	// Verify order of runs: seed -> design-feat (plan) -> t1 -> t2 -> design-feat (completion BUILT) -> graduate-design-feat.
	var gotOrder []string
	for _, r := range steps.runs {
		if r.ItemID == "item-graduate-design-feat" && len(gotOrder) > 0 && gotOrder[len(gotOrder)-1] == "item-graduate-design-feat" {
			continue
		}
		gotOrder = append(gotOrder, r.ItemID)
	}
	wantOrder := []string{
		"item-seed-roadmap",
		"item-design-design-feat", "item-design-design-feat", "item-design-design-feat",
		"item-feat-t1", "item-feat-t2",
		"item-design-design-feat", "item-design-design-feat", "item-design-design-feat",
		"item-graduate-design-feat",
	}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		var evs string
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT kind, COALESCE(object_id,''), payload FROM events WHERE kind IN ('drain.refusal','drain.item-fault') ORDER BY seq`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var k, o, p string
				_ = rows.Scan(&k, &o, &p)
				evs += k + "(" + o + ")=" + p + "\n"
			}
			return nil
		})
		t.Fatalf("run order = %v, want %v\nevents:\n%s\nlog:\n%s", gotOrder, wantOrder, evs, logBuf.String())
	}

	// Verify blocked_by edge on t2 and final BUILT stage on both docs.
	var blockedBy string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COALESCE(GROUP_CONCAT(blocked_by, ','), '') FROM item_edges WHERE item_id = 'item-feat-t2' AND COALESCE(NULLIF(kind, ''), 'blocked_by') = 'blocked_by'`).Scan(&blockedBy)
	})
	if blockedBy != "item-feat-t1" {
		t.Fatalf("t2 blocked_by = %q, want item-feat-t1", blockedBy)
	}
	docRaw, _ := os.ReadFile(filepath.Join(f.root, "docs/design/feat.md"))
	planRaw, _ := os.ReadFile(filepath.Join(f.root, "docs/design/feat-plan.md"))
	if !strings.Contains(string(docRaw), "stage: GRADUATED") || !strings.Contains(string(planRaw), "stage: GRADUATED") {
		t.Fatalf("expected stage: GRADUATED on both feat.md and feat-plan.md:\n%s\n---\n%s", docRaw, planRaw)
	}
}

func TestZeroOQTransitionEndToEndStandalone(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	f := newRefusalLoopFixture(t, "item-req-standalone")
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "initial repo")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET seat = 'design' WHERE item_id = 'item-req-standalone'`)
		return err
	})

	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeIndex := func(docStage, planStage string) {
		docs := []map[string]any{}
		if docStage != "" {
			docs = append(docs, map[string]any{
				"path":      "docs/design/standalone.md",
				"stage":     docStage,
				"status":    "accepted",
				"questions": []any{},
			})
		}
		if planStage != "" {
			docs = append(docs, map[string]any{
				"path":      "docs/design/standalone-plan.md",
				"stage":     planStage,
				"status":    "accepted",
				"questions": []any{},
			})
		}
		raw, err := json.Marshal(map[string]any{
			"index": map[string]any{
				"config": map[string]any{
					"stages": map[string]string{
						"SKETCH":    "open",
						"DESIGN":    "open",
						"DECIDED":   "ready",
						"BUILT":     "built",
						"GRADUATED": "done",
					},
				},
				"documents": docs,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, indexFile, string(raw))
	}
	writeIndex("", "")

	designContent := "---\ntitle: Standalone\nstatus: accepted\nstage: DECIDED\n---\n# Standalone\n"
	designBlob := testBlobSHA(designContent)
	planContent := fmt.Sprintf(`---
title: Standalone Plan
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - standalone.md
---

# Standalone Plan

**Design stamped at:** %s

## Tasks

### Task t1: Implement standalone
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Create standalone.txt.
`, "`"+designBlob+"`")

	itemBin := buildTillrItemForTest(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	questionsCmd := []string{"cat", indexFile}
	syncSteps := &ProcessSteps{
		Root:         f.root,
		Store:        f.storePath,
		ItemBin:      itemBin,
		QuestionsCmd: questionsCmd,
		Now:          func() time.Time { return now },
	}

	var steps *zeroOQTransitionSteps
	steps = &zeroOQTransitionSteps{
		syncSteps: syncSteps,
		zeroOQSteps: zeroOQSteps{
			t: t,
			f: f,
			onRun: func(call int, req run.Request, target string) {
				switch req.ItemID {
				case "item-req-standalone":
					writeZeroOQFile(t, filepath.Join(target, "docs/design/standalone.md"), designContent)
					writeIndex("DECIDED", "")
					runGit(t, target, "add", "docs/design/standalone.md")
					runGit(t, target, "commit", "-qm", "docs: standalone decided design")
				case "item-design-design-standalone":
					if req.NodeID != "work" {
						return
					}
					if _, err := os.Stat(filepath.Join(target, "docs/design/standalone-plan.md")); os.IsNotExist(err) {
						writeZeroOQFile(t, filepath.Join(target, "docs/design/standalone-plan.md"), planContent)
						writeIndex("DECIDED", "DECIDED")
						runGit(t, target, "add", "docs/design/standalone-plan.md")
						runGit(t, target, "commit", "-qm", "plan: write standalone-plan.md")
						return
					}
					builtDesign := strings.Replace(designContent, "stage: DECIDED", "stage: BUILT", 1)
					builtPlan := strings.Replace(planContent, "stage: DECIDED", "stage: BUILT", 1)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/standalone.md"), builtDesign)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/standalone-plan.md"), builtPlan)
					writeIndex("BUILT", "BUILT")
					runGit(t, target, "add", "docs/design/standalone.md", "docs/design/standalone-plan.md")
					runGit(t, target, "commit", "-qm", "docs: mark standalone built")
				case "item-standalone-t1":
					writeZeroOQFile(t, filepath.Join(target, "standalone.txt"), "done\n")
					runGit(t, target, "add", "standalone.txt")
					runGit(t, target, "commit", "-qm", "feat: standalone piece")
				case "item-graduate-design-standalone":
					gradDesign := strings.Replace(designContent, "stage: DECIDED", "stage: GRADUATED", 1)
					gradPlan := strings.Replace(planContent, "stage: DECIDED", "stage: GRADUATED", 1)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/standalone.md"), gradDesign)
					writeZeroOQFile(t, filepath.Join(target, "docs/design/standalone-plan.md"), gradPlan)
					writeIndex("GRADUATED", "GRADUATED")
					runGit(t, target, "add", "docs/design/standalone.md", "docs/design/standalone-plan.md")
					runGit(t, target, "commit", "-qm", "docs: graduate standalone")
				default:
					t.Fatalf("unexpected run for item %s", req.ItemID)
				}
			},
		},
	}

	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.QuestionsCmd = questionsCmd
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "design": "fixture", "build": "fixture", "verify": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)

	var logBuf bytes.Buffer
	l.cfg.Report = &logBuf
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	res, err := l.Run(ctx)
	if err != nil {
		t.Fatalf("loop.Run: %v\nlog:\n%s", err, logBuf.String())
	}
	if res.Stop != StopQueueDrained {
		t.Fatalf("stop = %s (%s), want %s\nlog:\n%s", res.Stop, res.Detail, StopQueueDrained, logBuf.String())
	}

	var gotOrder []string
	for _, r := range steps.runs {
		if r.ItemID == "item-graduate-design-standalone" && len(gotOrder) > 0 && gotOrder[len(gotOrder)-1] == "item-graduate-design-standalone" {
			continue
		}
		gotOrder = append(gotOrder, r.ItemID)
	}
	wantOrder := []string{
		"item-req-standalone",
		"item-design-design-standalone", "item-design-design-standalone", "item-design-design-standalone",
		"item-standalone-t1",
		"item-design-design-standalone", "item-design-design-standalone", "item-design-design-standalone",
		"item-graduate-design-standalone",
	}
	if strings.Join(gotOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("run order = %v, want %v\nlog:\n%s", gotOrder, wantOrder, logBuf.String())
	}

	docRaw, _ := os.ReadFile(filepath.Join(f.root, "docs/design/standalone.md"))
	planRaw, _ := os.ReadFile(filepath.Join(f.root, "docs/design/standalone-plan.md"))
	if !strings.Contains(string(docRaw), "stage: GRADUATED") || !strings.Contains(string(planRaw), "stage: GRADUATED") {
		t.Fatalf("expected stage: GRADUATED on both standalone.md and standalone-plan.md:\n%s\n---\n%s", docRaw, planRaw)
	}
}

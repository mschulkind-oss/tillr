package drain

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type designAuditPreGateSteps struct {
	recordingSteps
	t             *testing.T
	f             refusalLoopFixture
	gated         []Candidate
	landed        []Candidate
	preAmendHeads []string
	onRun         func(req run.Request, target string)
}

func (s *designAuditPreGateSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	dir := filepath.Join(s.f.laneRoot, req.LaneID)
	session, err := ReadSessionID(dir)
	if err != nil {
		return run.Record{}, "", err
	}
	target := filepath.Join(dir, WorktreeDir)
	if s.onRun != nil {
		s.onRun(req, target)
	}
	s.preAmendHeads = append(s.preAmendHeads, runGit(s.t, target, "rev-parse", "HEAD"))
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

func (s *designAuditPreGateSteps) Gate(_ context.Context, c Candidate) (GateOutcome, error) {
	s.gated = append(s.gated, c)
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *designAuditPreGateSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	s.landed = append(s.landed, c)
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land candidate "+c.ItemID)
	tip := runGit(s.t, s.f.root, "rev-parse", "HEAD")
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, c.ItemID, c.RunID, tip, 1); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, c.ItemID)
		return err
	})
	return LandOutcome{Result: LandLanded, TrunkAfter: tip}, nil
}

func TestVerifyStepOnceDesignAuditPreGate(t *testing.T) {
	t.Run("stamps open-role design candidate pre-gate and passes amended HeadSHA to gate and land", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-design-ex")
		if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
		writeForkFile(t, filepath.Join(f.root, "docs/design/ex.md"), "---\ntitle: Example\nstage: SKETCH\nstatus: draft\n---\n# Example\n")
		runGit(t, f.root, "add", ".gitignore", "docs/design/ex.md")
		runGit(t, f.root, "commit", "-qm", "docs: initial sketch")

		steps := &designAuditPreGateSteps{
			t: t,
			f: f,
			onRun: func(_ run.Request, target string) {
				doc := "---\ntitle: Example\nstage: DESIGN\nstatus: in-review\n---\n\n# Example\n\n## Open Questions\n\n1. **OQ-1: Which way?**\n\n   <!-- vantage: question id=OQ-1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
				writeForkFile(t, filepath.Join(target, "docs/design/ex.md"), doc)
				runGit(t, target, "add", "docs/design/ex.md")
				runGit(t, target, "commit", "-qm", "docs: open design")
			},
		}

		adapterDir := t.TempDir()
		writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
		writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
		stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		l := f.loop(t, steps, stage)
		var logBuf bytes.Buffer
		l.cfg.Report = &logBuf
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
		l.cfg.Policy.Seats = map[string]string{"design": "fixture", "build": "fixture"}
		l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
		holdWALKeeper(t, f.storePath)

		setDesignFence(t, f, "item-design-ex", "docs/design/ex.md")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='design', design_doc='docs/design/ex.md', body_ref='' WHERE item_id='item-design-ex'`)
			return err
		})

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		result, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("l.Run: %v", err)
		}
		if result.Landed != 1 {
			t.Fatalf("Landed = %d, want 1 (result=%+v)\nlog:\n%s", result.Landed, result, logBuf.String())
		}
		if len(steps.preAmendHeads) != 1 || len(steps.gated) != 1 || len(steps.landed) != 1 {
			t.Fatalf("counts preAmend=%d gated=%d landed=%d, want 1 each", len(steps.preAmendHeads), len(steps.gated), len(steps.landed))
		}
		preHead := steps.preAmendHeads[0]
		gatedHead := steps.gated[0].HeadSHA
		if gatedHead == preHead {
			t.Fatalf("expected Gate HeadSHA to be amended from pre-gate head %s", preHead)
		}
		if steps.landed[0].HeadSHA != gatedHead {
			t.Fatalf("Land HeadSHA = %s, want Gate HeadSHA %s", steps.landed[0].HeadSHA, gatedHead)
		}
		raw, err := os.ReadFile(filepath.Join(f.root, "docs/design/ex.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "design-audit:") || !strings.Contains(string(raw), "OQ-1") {
			t.Fatalf("expected design-audit stamp in landed doc:\n%s", raw)
		}
		if strings.Contains(string(raw), "waiting-on-owner") {
			t.Fatalf("default waiting-on-owner must be omitted:\n%s", raw)
		}
	})

	t.Run("clears design-audit on settled design candidate pre-gate at zero unanswered OQs", func(t *testing.T) {
		f := newRefusalLoopFixture(t, "item-design-settled")
		if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
		initialDoc := "---\ntitle: Settled\nstage: DESIGN\nstatus: in-review\ndesign-audit:\n  unanswered-oqs:\n    - OQ-C1\n---\n\n# Settled\n\n## Open Questions\n\n1. **OQ-C1: Confirm?**\n\n   <!-- vantage: question id=OQ-C1 -->\n\n   **Answer:**\n   > _(empty — fill in when decided)_\n"
		writeForkFile(t, filepath.Join(f.root, "docs/design/settled.md"), initialDoc)
		runGit(t, f.root, "add", ".gitignore", "docs/design/settled.md")
		runGit(t, f.root, "commit", "-qm", "docs: initial stamped design")

		steps := &designAuditPreGateSteps{
			t: t,
			f: f,
			onRun: func(_ run.Request, target string) {
				settledDoc := "---\ntitle: Settled\nstage: DECIDED\nstatus: accepted\ndesign-audit:\n  unanswered-oqs:\n    - OQ-C1\n---\n\n# Settled\n\n## Open Questions\n\n1. **OQ-C1: Confirm?**\n\n   <!-- vantage: question id=OQ-C1 -->\n\n   **Answer:**\n   Settled.\n"
				writeForkFile(t, filepath.Join(target, "docs/design/settled.md"), settledDoc)
				runGit(t, target, "add", "docs/design/settled.md")
				runGit(t, target, "commit", "-qm", "docs: answer OQ and mark DECIDED")
			},
		}

		adapterDir := t.TempDir()
		writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
		writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
		stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		l := f.loop(t, steps, stage)
		l.cfg.Lanes = []string{"lane-1"}
		l.cfg.Comments = &settings.Comments{Paths: []string{"docs/design/"}, MaxRunning: 3}
		l.cfg.Policy.Seats = map[string]string{"design": "fixture", "build": "fixture"}
		l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
		holdWALKeeper(t, f.storePath)

		setDesignFence(t, f, "item-design-settled", "docs/design/settled.md")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='in-queue', seat='design', design_doc='docs/design/settled.md', body_ref='' WHERE item_id='item-design-settled'`)
			return err
		})

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		result, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("l.Run: %v", err)
		}
		if result.Landed != 1 {
			t.Fatalf("Landed = %d, want 1", result.Landed)
		}
		if len(steps.preAmendHeads) != 1 || len(steps.gated) != 1 || len(steps.landed) != 1 {
			t.Fatalf("counts preAmend=%d gated=%d landed=%d, want 1 each", len(steps.preAmendHeads), len(steps.gated), len(steps.landed))
		}
		if steps.gated[0].HeadSHA == steps.preAmendHeads[0] {
			t.Fatalf("expected Gate HeadSHA to be amended from pre-gate head %s", steps.preAmendHeads[0])
		}
		if steps.landed[0].HeadSHA != steps.gated[0].HeadSHA {
			t.Fatalf("Land HeadSHA = %s, want Gate HeadSHA %s", steps.landed[0].HeadSHA, steps.gated[0].HeadSHA)
		}
		raw, err := os.ReadFile(filepath.Join(f.root, "docs/design/settled.md"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "design-audit:") {
			t.Fatalf("expected design-audit cleared in landed doc:\n%s", raw)
		}
	})
}

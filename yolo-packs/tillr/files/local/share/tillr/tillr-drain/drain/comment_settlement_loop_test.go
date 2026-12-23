package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type commentSettleSteps struct {
	recordingSteps
	t        *testing.T
	f        refusalLoopFixture
	requests []run.Request
	briefs   []string
	sessions []string
	onRun    func(call int, req run.Request, dir, target, durable string) (report string, noCommit bool)
}

func (s *commentSettleSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	dir := filepath.Join(s.f.laneRoot, req.LaneID)
	session, err := ReadSessionID(dir)
	if err != nil {
		return run.Record{}, "", err
	}
	s.sessions = append(s.sessions, session)
	s.requests = append(s.requests, req)
	raw, err := os.ReadFile(filepath.Join(dir, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	s.briefs = append(s.briefs, string(raw))
	target := filepath.Join(dir, WorktreeDir)
	durable := run.DurableDir(dir, req.RunID)
	if err := os.MkdirAll(durable, 0o755); err != nil {
		return run.Record{}, "", err
	}
	call := len(s.requests)
	report := "Done.\nRESULT: done\n"
	if s.onRun != nil {
		r, _ := s.onRun(call, req, dir, target, durable)
		if r != "" {
			report = r
		}
	}
	reportPath := filepath.Join(durable, "report.md")
	writeForkFile(s.t, reportPath, report)
	log := filepath.Join(durable, "stream.jsonl")
	transcript := filepath.Join(durable, "transcript.jsonl")
	stream := fmt.Sprintf(`{"type":"session","id":%q,"transcript":%q}
{"type":"turn_end","message":{"role":"assistant","model":"fixture-model","timestamp":1794700800000,"usage":{"input":10,"cacheRead":50,"cacheWrite":20,"output":5,"cacheLifetimeSeconds":3600}}}
`, session, transcript)
	writeForkFile(s.t, transcript, stream)
	writeForkFile(s.t, log, stream)
	rec := run.Record{
		RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID,
		Backend: req.Backend, Route: "fixture-model",
		State: run.StateExited, ExitCode: countPtr(0),
		StartedAt: "2026-12-01T00:00:00Z", FinishedAt: "2026-12-01T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: log}, {Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, nil
}

func (s *commentSettleSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *commentSettleSteps) ItemState(ctx context.Context, itemID, runID, state string, wait ...item.WaitingOn) error {
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, itemID)
		return err
	})
	return s.recordingSteps.ItemState(ctx, itemID, runID, state, wait...)
}

func (s *commentSettleSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land "+c.ItemID)
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, c.ItemID, c.RunID, runGit(s.t, s.f.root, "rev-parse", "HEAD"), 1)
	})
	return LandOutcome{Result: LandLanded, TrunkAfter: runGit(s.t, s.f.root, "rev-parse", "HEAD")}, nil
}

func writeStubIndex(t *testing.T, indexFile string, docs []map[string]any) {
	t.Helper()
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
			"documents": docs,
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

func setupCommentSettleLoop(t *testing.T, indexFile string, steps *commentSettleSteps) (refusalLoopFixture, *Loop) {
	t.Helper()
	f := newRefusalLoopFixture(t, "item-seed-unused")
	installDocumentPathsDefinition(t, f)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id = 'item-seed-unused'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`DROP TRIGGER IF EXISTS items_sm_delete`); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM items WHERE item_id = 'item-seed-unused'`)
		return err
	})
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, ".gitignore"), ".tillr/\n.vantage/\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DESIGN\nstatus: in-review\n---\n\n# Feat\n\n1. 💬 **OQ-1: Choose?**\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: initial design")

	steps.f = f
	steps.t = t
	adapterDir := t.TempDir()
	writeForkFile(t, filepath.Join(adapterDir, "pause-kind"), run.PauseAtGap+"\n")
	writeForkFile(t, filepath.Join(adapterDir, "ending-capability"), "footer\n")
	stage := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stage)
	// Context compaction is a separate background actor, not a comment reply.
	l.cfg.CompactionScout = &stubCompactionScout{body: "Fixture context digest."}
	l.cfg.Report = os.Stdout
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.QuestionsCmd = []string{"cat", indexFile}
	l.cfg.Policy.Seats = map[string]string{
		"design": "fixture", "build": "fixture", "plan": "fixture", "scout": "fixture",
		"verify": "fixture", "review": "fixture", "edit": "fixture", "test-write": "fixture", "test-run": "fixture", "docs": "fixture",
	}
	l.cfg.Policy.ReadOnlySeats = []string{"scout"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: filepath.Join(adapterDir, "run"), Model: "fixture-model"}
	holdWALKeeper(t, f.storePath)
	return f, l
}

func insertCommentItem(t *testing.T, f refusalLoopFixture, docPath, commentID string) string {
	t.Helper()
	var id string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		id, err = item.TakeComments(context.Background(), tx, f.root, docPath, []item.ReviewComment{{
			ID:        commentID,
			Heading:   "Feat",
			Comment:   "Please clarify.",
			Reactions: nil,
		}}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
		return err
	})
	return id
}

func writeReplies(t *testing.T, durable, commentID, summary string) {
	t.Helper()
	b, _ := json.Marshal(commentReply{ID: commentID, Round: 0, Summary: summary})
	writeForkFile(t, filepath.Join(durable, commentRepliesFile), string(b)+"\n")
}

func TestCommentOutcome1And2ValidationAndAnswerWithoutCommit(t *testing.T) {
	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeStubIndex(t, indexFile, []map[string]any{{
		"path":      "docs/design/feat.md",
		"stage":     "DESIGN",
		"status":    "in-review",
		"questions": []map[string]any{{"id": "OQ-1", "state": "open"}},
	}})

	t.Run("refuses invalid answerCommentWithoutCommit and returns to warm desk", func(t *testing.T) {
		steps := &commentSettleSteps{}
		f, l := setupCommentSettleLoop(t, indexFile, steps)
		steps.onRun = func(call int, req run.Request, dir, target, durable string) (string, bool) {
			if call == 1 {
				// Invalid: missing OQ-1 and "nothing is built" in reply summary on answerCommentWithoutCommit.
				writeReplies(t, durable, "c-1", "Clarified in prose.")
				return "Done.\nRESULT: done\n", true
			}
			// Second attempt on the same warm desk session fixes the disclosure.
			writeReplies(t, durable, "c-1", "OQ-1 remains open for owner decision; nothing is built.")
			return "Done.\nRESULT: done\n", true
		}
		cid := insertCommentItem(t, f, "docs/design/feat.md", "c-1")

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		res, err := l.Run(ctx)
		if err != nil {
			t.Fatalf("loop: %+v %v", res, err)
		}
		if res.RefusedSteps[RefusalFence] != 1 {
			t.Fatalf("RefusedSteps[RefusalFence] = %d, want 1 (all=%+v)", res.RefusedSteps[RefusalFence], res.RefusedSteps)
		}
		if len(steps.sessions) != 2 || steps.sessions[0] != steps.sessions[1] {
			t.Fatalf("expected 2 runs on same warm desk session, got %v", steps.sessions)
		}
		var mover, moverTarget string
		st, _ := store.OpenRead(ctx, f.storePath)
		defer st.Close()
		_ = st.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT mover, mover_target FROM comment_runs WHERE item_id=? ORDER BY run_id DESC LIMIT 1`, cid).Scan(&mover, &moverTarget)
		})
		if mover != "owner" || moverTarget != "docs/design/feat.md" {
			t.Fatalf("mover=%q target=%q, want owner / docs/design/feat.md", mover, moverTarget)
		}
	})

	t.Run("outcome 1 owner on dep-doc#OQ-*", func(t *testing.T) {
		steps := &commentSettleSteps{}
		f, l := setupCommentSettleLoop(t, indexFile, steps)
		writeForkFile(t, filepath.Join(f.root, "docs/design/upstream.md"), "---\ntitle: Upstream\nstage: DESIGN\nstatus: in-review\n---\n\n# Upstream\n\n## Open Questions\n\n1. 💬 **OQ-UP1: Upstream choice?**\n   <!-- vantage: question id=OQ-UP1 -->\n")
		writeForkFile(t, filepath.Join(f.root, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DESIGN\nstatus: in-review\ndepends-on:\n  - upstream.md#OQ-UP1\n---\n\n# Feat\n\n## Open Questions\n\n1. 🔒 **OQ-1: Depends on upstream.**\n   <!-- vantage: question id=OQ-1 -->\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "docs: add upstream dep")
		writeStubIndex(t, indexFile, []map[string]any{
			{
				"path":      "docs/design/feat.md",
				"stage":     "DESIGN",
				"status":    "in-review",
				"dependsOn": []map[string]any{{"raw": "upstream.md#OQ-UP1", "target": "docs/design/upstream.md", "fragment": "OQ-UP1"}},
				"questions": []map[string]any{{"id": "OQ-1", "state": "open"}},
			},
			{
				"path":      "docs/design/upstream.md",
				"stage":     "DESIGN",
				"status":    "in-review",
				"questions": []map[string]any{{"id": "OQ-UP1", "state": "open"}},
			},
		})
		steps.onRun = func(call int, req run.Request, dir, target, durable string) (string, bool) {
			writeForkFile(t, filepath.Join(target, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DESIGN\nstatus: in-review\ndepends-on:\n  - upstream.md#OQ-UP1\n---\n\n# Feat\n\nUpdated.\n\n## Open Questions\n\n1. 🔒 **OQ-1: Depends on upstream.**\n   <!-- vantage: question id=OQ-1 -->\n")
			runGit(t, target, "add", "docs/design/feat.md")
			runGit(t, target, "commit", "-qm", "docs: update feat")
			writeReplies(t, durable, "c-1", "OQ-1 depends on upstream OQ-UP1; nothing is built.")
			return "Done.\nRESULT: done\n", false
		}
		cid := insertCommentItem(t, f, "docs/design/feat.md", "c-1")

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				default:
				}
				var mover string
				st, err := store.OpenRead(ctx, f.storePath)
				if err == nil {
					_ = st.ReadTx(ctx, func(r *store.Reader) error {
						return r.QueryRow(`SELECT mover FROM comment_runs WHERE item_id=? ORDER BY run_id DESC LIMIT 1`, cid).Scan(&mover)
					})
					st.Close()
				}
				if mover != "" {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		_, _ = l.Run(ctx)
		var mover, moverTarget string
		st, _ := store.OpenRead(context.Background(), f.storePath)
		defer st.Close()
		_ = st.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT mover, mover_target FROM comment_runs WHERE item_id=? ORDER BY run_id DESC LIMIT 1`, cid).Scan(&mover, &moverTarget)
		})
		if mover != "owner" || moverTarget != "docs/design/upstream.md#OQ-UP1" {
			t.Fatalf("mover=%q target=%q, want owner / docs/design/upstream.md#OQ-UP1", mover, moverTarget)
		}
	})
}

func TestCommentNeedsHelpDeduplicationAndResume(t *testing.T) {
	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeStubIndex(t, indexFile, []map[string]any{{
		"path":      "docs/design/feat.md",
		"stage":     "DESIGN",
		"status":    "in-review",
		"questions": []map[string]any{{"id": "OQ-1", "state": "open"}},
	}})

	steps := &commentSettleSteps{}
	f, l := setupCommentSettleLoop(t, indexFile, steps)
	writeForkFile(t, filepath.Join(f.root, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DESIGN\nstatus: in-review\n---\n\n# Feat\n\n1. 🔒 **OQ-1: Benchmark parser.**\n\n   <!-- vantage: question id=OQ-1 -->\n")
	runGit(t, f.root, "add", "docs/design/feat.md")
	runGit(t, f.root, "commit", "-qm", "docs: locked OQ")

	steps.onRun = func(call int, req run.Request, dir, target, durable string) (string, bool) {
		switch {
		case item.IsCommentItem(req.ItemID):
			writeForkFile(t, filepath.Join(target, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DESIGN\nstatus: in-review\n---\n\n# Feat\n\nClarified scope.\n\n1. 🔒 **OQ-1: Benchmark parser.**\n\n   <!-- vantage: question id=OQ-1 -->\n")
			runGit(t, target, "add", "docs/design/feat.md")
			runGit(t, target, "commit", "-qm", "docs: clarify")
			writeReplies(t, durable, "c-1", "OQ-1 needs benchmark investigation; nothing is built.")
			nh := `{"kind":"investigation","question_id":"OQ-1","title":"Benchmark parser","prompt":"Measure parser throughput"}`
			writeForkFile(t, filepath.Join(durable, "needs_help.json"), nh)
			return "Done.\nRESULT: done\n", false
		case strings.HasPrefix(req.ItemID, "item-help-"):
			return "Measured 1.2 GB/s.\nRESULT: done\n", true
		case req.ItemID == "item-design-design-feat":
			writeForkFile(t, filepath.Join(target, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DECIDED\nstatus: accepted\n---\n\n# Feat\n\n1.2 GB/s confirmed.\n")
			runGit(t, target, "add", "docs/design/feat.md")
			runGit(t, target, "commit", "-qm", "docs: accept after investigation")
			writeStubIndex(t, indexFile, []map[string]any{{
				"path":      "docs/design/feat.md",
				"stage":     "DECIDED",
				"status":    "accepted",
				"questions": []any{},
			}})
			return "Done.\nRESULT: done\n", false
		}
		return "Done.\nRESULT: done\n", true
	}

	cid := insertCommentItem(t, f, "docs/design/feat.md", "c-1")
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	// Run until comment lands, help item runs, and item-design-design-feat wakes on design and lands DECIDED.
	_, _ = l.Run(ctx)

	// Verify deduplication: a second call with the same needs_help spec reuses the same help item.
	if err := l.fileCommentNeedsHelp(context.Background(), Candidate{ItemID: cid, RunID: "run-dedup"}, "docs/design/feat.md", commentOutcome{
		Outcome: 1,
		Mover:   "drain",
		NeedsHelp: &needsHelpSpec{
			Kind:       "investigation",
			QuestionID: "OQ-1",
			Title:      "Benchmark parser",
			Prompt:     "Measure parser throughput",
		},
	}); err != nil {
		t.Fatalf("dedup fileCommentNeedsHelp: %v", err)
	}

	// Verify mover = drain, 1 help item filed, and item-design-design-feat brief carried the finding.
	st, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var mover, helpID string
	var helpCount int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT mover, needs_help_item FROM comment_runs WHERE item_id=?`, cid).Scan(&mover, &helpID); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM comment_needs_help`).Scan(&helpCount)
	}); err != nil {
		t.Fatal(err)
	}
	if mover != "drain" || helpID == "" || helpCount != 1 {
		t.Fatalf("mover=%q helpID=%q helpCount=%d", mover, helpID, helpCount)
	}
	foundFindingInBrief := false
	for i, req := range steps.requests {
		if req.ItemID == "item-design-design-feat" && strings.Contains(steps.briefs[i], "Measured 1.2 GB/s.") {
			foundFindingInBrief = true
			break
		}
	}
	if !foundFindingInBrief {
		t.Fatalf("item-design-design-feat brief did not stage needs_help finding; requests=%+v", steps.requests)
	}
}

func TestCommentReplanVsFastRelease(t *testing.T) {
	t.Run("requirement-change demotes plan to SKETCH, closes unstarted pieces, dispatches plan", func(t *testing.T) {
		indexFile := filepath.Join(t.TempDir(), "index.json")
		writeStubIndex(t, indexFile, []map[string]any{{
			"path":      "docs/design/feat.md",
			"stage":     "DECIDED",
			"status":    "accepted",
			"questions": []any{},
		}})
		steps := &commentSettleSteps{}
		f, l := setupCommentSettleLoop(t, indexFile, steps)
		writeForkFile(t, filepath.Join(f.root, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DECIDED\nstatus: accepted\n---\n\n# Feat\n\nV1.\n")
		writeForkFile(t, filepath.Join(f.root, "docs/design/feat-plan.md"), "---\ntitle: Feat plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - feat.md\n---\n\n# Plan\n")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "docs: initial decided")

		fixtureWrite(t, f, func(tx *store.Tx) error {
			for _, row := range []struct{ id, state, seat string }{
				{"item-design-design-feat", "in-queue", "plan"},
				{"item-feat-t1", "landed", "build"},
				{"item-feat-t2", "in-queue", "build"},
				{"item-feat-t3", "blocked", "build"},
			} {
				payload, _ := json.Marshal(map[string]any{
					"item_id": row.id, "title": row.id, "state": row.state,
					"design_doc": "docs/design/feat.md", "allowed_paths": []string{"a.txt"},
					"seat": row.seat, "blocked_by": []string{},
					"criteria": []map[string]string{{"criterion_id": "c1", "text": "Do " + row.id, "state": ""}},
				})
				env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: item.RecordKind, ID: "item-" + row.id, Producer: record.Producer{System: record.System, Utility: "test", Version: "1"}, CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Payload: payload}
				if _, err := item.ApplyFiledBy(context.Background(), tx, env, "test"); err != nil {
					return err
				}
			}
			return nil
		})
		insertCommentItem(t, f, "docs/design/feat.md", "c-1")

		steps.onRun = func(call int, req run.Request, dir, target, durable string) (string, bool) {
			if item.IsCommentItem(req.ItemID) {
				writeForkFile(t, filepath.Join(target, "docs/design/feat.md"), "---\ntitle: Feat\nstage: DECIDED\nstatus: accepted\n---\n\n# Feat\n\nV2 changed requirement.\n")
				writeForkFile(t, filepath.Join(target, "docs/design/feat-plan.md"), "---\ntitle: Feat plan\nstage: SKETCH\nstatus: draft\nplanning-actions: none\ndepends-on:\n  - feat.md\n---\n\n# Plan\n")
				runGit(t, target, "add", "docs/design/feat.md", "docs/design/feat-plan.md")
				runGit(t, target, "commit", "-qm", "docs: update req and demote plan")
				writeReplies(t, durable, "c-1", "Updated requirements. Zero open questions remain; moved to planning; code is not built yet.")
				return "Done.\nRESULT: done\n", false
			}
			return "Done.\nRESULT: no_change\n", true
		}

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		prevOnRun := steps.onRun
		steps.onRun = func(call int, req run.Request, dir, target, durable string) (string, bool) {
			r, nc := prevOnRun(call, req, dir, target, durable)
			if req.ItemID == "item-design-design-feat" {
				cancel()
			}
			return r, nc
		}
		_, _ = l.Run(ctx)

		st, _ := store.OpenRead(context.Background(), f.storePath)
		defer st.Close()
		var t1State, t2State, t2Reason, t3State, t3Reason string
		_ = st.ReadTx(context.Background(), func(r *store.Reader) error {
			_ = r.QueryRow(`SELECT state FROM items WHERE item_id='item-feat-t1'`).Scan(&t1State)
			_ = r.QueryRow(`SELECT state, COALESCE(close_reason,'') FROM items WHERE item_id='item-feat-t2'`).Scan(&t2State, &t2Reason)
			_ = r.QueryRow(`SELECT state, COALESCE(close_reason,'') FROM items WHERE item_id='item-feat-t3'`).Scan(&t3State, &t3Reason)
			return nil
		})
		if t1State != "landed" {
			t.Fatalf("t1State = %q, want landed", t1State)
		}
		if t2State != "closed" || t2Reason != "superseded by comment re-plan" {
			t.Fatalf("t2 = (%q, %q), want closed / superseded by comment re-plan", t2State, t2Reason)
		}
		if t3State != "closed" || t3Reason != "superseded by comment re-plan" {
			t.Fatalf("t3 = (%q, %q), want closed / superseded by comment re-plan", t3State, t3Reason)
		}
		dispatchedPlan := false
		for _, req := range steps.requests {
			if req.ItemID == "item-design-design-feat" {
				dispatchedPlan = true
				break
			}
		}
		if !dispatchedPlan {
			t.Fatalf("expected item-design-design-feat plan run to dispatch on same pass, requests=%+v", steps.requests)
		}
	})

	t.Run("prose-clarification answerCommentWithoutCommit releases waiting pieces with zero plan run", func(t *testing.T) {
		indexFile := filepath.Join(t.TempDir(), "index.json")
		writeStubIndex(t, indexFile, []map[string]any{{
			"path":      "docs/design/feat.md",
			"stage":     "DECIDED",
			"status":    "accepted",
			"questions": []any{},
		}})
		steps := &commentSettleSteps{}
		f, l := setupCommentSettleLoop(t, indexFile, steps)
		docText := "---\ntitle: Feat\nstage: DECIDED\nstatus: accepted\n---\n\n# Feat\n\nV1.\n"
		writeForkFile(t, filepath.Join(f.root, "docs/design/feat.md"), docText)
		runGit(t, f.root, "add", "docs/design/feat.md")
		runGit(t, f.root, "commit", "-qm", "docs: decided")
		blob := runGit(t, f.root, "hash-object", "docs/design/feat.md")
		writeForkFile(t, filepath.Join(f.root, "docs/design/feat-plan.md"), fmt.Sprintf("---\ntitle: Feat plan\nstage: DECIDED\nstatus: accepted\nplanning-actions: none\ndepends-on:\n  - feat.md\n---\n\n**Design stamped at:** `%s`\n\n# Plan\n", blob))
		runGit(t, f.root, "add", "docs/design/feat-plan.md")
		runGit(t, f.root, "commit", "-qm", "docs: stamped plan")

		fixtureWrite(t, f, func(tx *store.Tx) error {
			for _, row := range []struct{ id, seat string }{
				{"item-design-design-feat", "plan"},
				{"item-feat-t1", "build"},
			} {
				payload, _ := json.Marshal(map[string]any{
					"item_id": row.id, "title": row.id, "state": "in-queue",
					"design_doc": "docs/design/feat.md", "allowed_paths": []string{"a.txt"},
					"seat": row.seat, "blocked_by": []string{},
					"criteria": []map[string]string{{"criterion_id": "c1", "text": "Do " + row.id, "state": ""}},
				})
				env := record.Envelope{RecordVersion: record.SupportedVersion, Kind: item.RecordKind, ID: "item-" + row.id, Producer: record.Producer{System: record.System, Utility: "test", Version: "1"}, CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Payload: payload}
				if _, err := item.ApplyFiledBy(context.Background(), tx, env, "test"); err != nil {
					return err
				}
			}
			return nil
		})
		insertCommentItem(t, f, "docs/design/feat.md", "c-1")

		steps.onRun = func(call int, req run.Request, dir, target, durable string) (string, bool) {
			if item.IsCommentItem(req.ItemID) {
				writeReplies(t, durable, "c-1", "Already answered in Feat. Zero open questions remain; moved to planning; code is not built yet.")
				return "Done.\nRESULT: done\n", true
			}
			if req.ItemID == "item-feat-t1" {
				writeForkFile(t, filepath.Join(target, "a.txt"), "built\n")
				runGit(t, target, "add", "a.txt")
				runGit(t, target, "commit", "-qm", "feat: build t1")
			}
			return "Done.\nRESULT: done\n", false
		}

		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				default:
				}
				var state string
				st, err := store.OpenRead(ctx, f.storePath)
				if err == nil {
					_ = st.ReadTx(ctx, func(r *store.Reader) error {
						return r.QueryRow(`SELECT state FROM items WHERE item_id='item-feat-t1'`).Scan(&state)
					})
					st.Close()
				}
				if state == StateLanded {
					cancel()
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		_, _ = l.Run(ctx)

		for _, req := range steps.requests {
			if req.ItemID == "item-design-design-feat" {
				t.Fatalf("expected zero plan runs for stamped DECIDED plan, got %+v", steps.requests)
			}
		}
		dispatchedPiece := false
		for _, req := range steps.requests {
			if req.ItemID == "item-feat-t1" {
				dispatchedPiece = true
				break
			}
		}
		if !dispatchedPiece {
			t.Fatalf("expected item-feat-t1 to release and dispatch, requests=%+v", steps.requests)
		}
	})
}

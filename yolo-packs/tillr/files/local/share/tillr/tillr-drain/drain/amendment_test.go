package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func recordTestRewriteCall(t *testing.T, l *Loop, itemID, caller string, flaws []string, evidence string) item.RewriteCall {
	t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	var call item.RewriteCall
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var rerr error
		call, rerr = item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID:   itemID,
			Caller:   caller,
			Flaws:    flaws,
			Evidence: evidence,
			At:       time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		})
		return rerr
	}); err != nil {
		t.Fatalf("RecordRewriteCall: %v", err)
	}
	return call
}

func planDecisionForTestItem(t *testing.T, l *Loop, itemID string, policy *Policy) Decision {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	def, defErr := definition.GitLanding()
	if defErr != nil {
		t.Fatal(defErr)
	}
	var out Decision
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := planWithDetails(r, Pass{
			Now:            l.cfg.Now().Format(time.RFC3339Nano),
			AvailableLanes: &[]string{"lane-1"},
			ItemWorktrees:  true,
		}, policy, nil, def, nil)
		if err != nil {
			return err
		}
		for _, env := range envs {
			var dec Decision
			if err := json.Unmarshal(env.Payload, &dec); err != nil {
				return err
			}
			if dec.ItemID == itemID {
				out = dec
				return nil
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRewriteCallPlanningWaitsForInFlightRunAndRoutesToDesign(t *testing.T) {
	_, l, itemID := splitFixture(t)
	ctx := context.Background()
	call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "c5 asks for unrecorded cause")
	l.cfg.Policy = splitTestDesignPolicy(t, "designer")

	// 1. With no in-flight worker run, planner dispatches ReasonRewriteCallDesign on design seat.
	d := decisionFor(t, l, itemID).decision
	if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonRewriteCallDesign || d.RewriteCall == nil || d.RewriteCall.CallID != call.CallID {
		t.Fatalf("expected design dispatch for rewrite call, got %+v", d)
	}

	// 2. When a worker run is in flight (Done=false), planning waits for it to finish first (§7.1).
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		w := pendingWork{
			Decision: Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: &run.Request{ItemID: itemID, RunID: "run-worker-inflight", Backend: "builder"}},
		}
		return appendEffect(tx, dispatchStartedKind, "run-worker-inflight", w, time.Date(2026, 12, 1, 9, 55, 0, 0, time.UTC))
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	d = decisionFor(t, l, itemID).decision
	if d.RewriteCall != nil || d.Reason == ReasonRewriteCallDesign {
		t.Fatalf("expected planner to wait for in-flight worker run, got %+v", d)
	}
}

func TestRewriteCallSettleAllFourAnswersAndMalformedReturn(t *testing.T) {
	ctx := context.Background()

	// 1. Malformed amendment statement -> rejected, call stays pending, rejection reason recorded for next design brief.
	t.Run("malformed-returns-to-design", func(t *testing.T) {
		_, l, itemID := splitFixture(t)
		call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "ev")
		d := Decision{ItemID: itemID, LaneID: "lane-1", Seat: "design", Action: ActionDispatch, Reason: ReasonRewriteCallDesign, RewriteCall: &call, RunRequest: &run.Request{ItemID: itemID, RunID: "run-design-bad", Backend: "designer"}}
		laneDir := l.laneDirPath("lane-1")
		durableDir := run.DurableDir(laneDir, "run-design-bad")
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		badStmt := `{"reasons":[{"flaw":"F2","evidence":"ev"}],"readings":[{"quote":"nonexistent quote","reading":"x"}]}`
		if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), []byte(badStmt), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: "run-design-bad", State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleRewriteCallRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleRewriteCallRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			p, err := item.PendingRewriteCall(r, itemID)
			if err != nil {
				return err
			}
			if p == nil || p.CallID != call.CallID {
				t.Fatalf("expected call to stay pending after malformed statement, got %+v", p)
			}
			rej, err := readRewriteLastRejection(r, call.CallID)
			if err != nil {
				return err
			}
			if !strings.Contains(rej, "quote") {
				t.Fatalf("expected rejection reason mentioning quote, got %q", rej)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// 2. Valid amendment-statement.json -> recorded via item.RecordAmendment.
	t.Run("amendment-statement", func(t *testing.T) {
		_, l, itemID := splitFixture(t)
		call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "ev")
		d := Decision{ItemID: itemID, LaneID: "lane-1", Seat: "design", Action: ActionDispatch, Reason: ReasonRewriteCallDesign, RewriteCall: &call, RunRequest: &run.Request{ItemID: itemID, RunID: "run-design-ok", Backend: "designer"}}
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), "run-design-ok")
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stmt := `{"reasons":[{"flaw":"F2","evidence":"ev"}],"scope":["Deliver only what the tree establishes."],"criteria":{"c5":{"action":"replace","new_text":"State what the code establishes","reason":"F2"},"c6":{"action":"keep"}}}`
		if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), []byte(stmt), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: "run-design-ok", State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleRewriteCallRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleRewriteCallRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			p, err := item.PendingRewriteCall(r, itemID)
			if err != nil || p != nil {
				t.Fatalf("expected no pending call, got %+v (err=%v)", p, err)
			}
			ams, err := item.Amendments(r, itemID)
			if err != nil {
				return err
			}
			if len(ams) != 1 || ams[0].DesignRunID != "run-design-ok" {
				t.Fatalf("expected 1 amendment, got %+v", ams)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// 3. Valid split-statement.json -> filed via item.FileSplit and call marked split.
	t.Run("split-statement", func(t *testing.T) {
		_, l, itemID := splitFixture(t)
		call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F5"}, "several behaviors")
		d := Decision{ItemID: itemID, LaneID: "lane-1", Seat: "design", Action: ActionDispatch, Reason: ReasonRewriteCallDesign, RewriteCall: &call, RunRequest: &run.Request{ItemID: itemID, RunID: "run-design-split", Backend: "designer"}}
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), "run-design-split")
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		reqTrue := true
		splitStmt := item.SplitStatement{
			Parts: []item.SplitPart{
				{Label: "a", Title: "Part A", Share: "First behavior", Required: &reqTrue, Criteria: []string{"part a done"}},
				{Label: "b", Title: "Part B", Share: "Second behavior", Required: &reqTrue, Criteria: []string{"part b done"}},
			},
			Coverage: map[string][]item.SplitCoverage{"c5": {{Part: "a"}}, "c6": {{Part: "b"}}},
		}
		raw, _ := json.Marshal(splitStmt)
		if err := os.WriteFile(filepath.Join(durableDir, rewriteSplitFile), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: "run-design-split", State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleRewriteCallRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleRewriteCallRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			calls, err := item.RewriteCalls(r, itemID)
			if err != nil {
				return err
			}
			if len(calls) != 1 || calls[0].Status != item.RewriteStatusSplit {
				rej, _ := readRewriteLastRejection(r, call.CallID)
				t.Fatalf("expected split status (rejection=%q), got %+v", rej, calls)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// 4. NO-AMENDMENT: <reason> -> AnswerRewriteNoChange.
	t.Run("no-amendment", func(t *testing.T) {
		_, l, itemID := splitFixture(t)
		call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "ev")
		d := Decision{ItemID: itemID, LaneID: "lane-1", Seat: "design", Action: ActionDispatch, Reason: ReasonRewriteCallDesign, RewriteCall: &call, RunRequest: &run.Request{ItemID: itemID, RunID: "run-design-nc", Backend: "designer"}}
		rec := run.Record{RunID: "run-design-nc", State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleRewriteCallRun(ctx, d, *d.RunRequest, rec, "lane-1", "NO-AMENDMENT: request is clear as written\nRESULT: done\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleRewriteCallRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			calls, err := item.RewriteCalls(r, itemID)
			if err != nil {
				return err
			}
			if len(calls) != 1 || calls[0].Status != item.RewriteStatusNoChange || calls[0].NoChangeReason != "request is clear as written" {
				t.Fatalf("expected no-change status, got %+v", calls)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	// 5. OBSTACLE: owner -> status owner + owner conflict.
	t.Run("obstacle-owner", func(t *testing.T) {
		_, l, itemID := splitFixture(t)
		call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F7"}, "contradicts ruling")
		d := Decision{ItemID: itemID, LaneID: "lane-1", Seat: "design", Action: ActionDispatch, Reason: ReasonRewriteCallDesign, RewriteCall: &call, RunRequest: &run.Request{ItemID: itemID, RunID: "run-design-own", Backend: "designer"}}
		rec := run.Record{RunID: "run-design-own", State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleRewriteCallRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: blocked\nOBSTACLE: owner\nQUESTION: Which ruling stands?\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleRewriteCallRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			calls, err := item.RewriteCalls(r, itemID)
			if err != nil {
				return err
			}
			if len(calls) != 1 || calls[0].Status != item.RewriteStatusOwner {
				t.Fatalf("expected owner status, got %+v", calls)
			}
			conflicts, err := item.ReadConflicts(r)
			if err != nil {
				return err
			}
			if conflicts[itemID].WaitingOn != "owner" {
				t.Fatalf("expected owner conflict, got %+v", conflicts[itemID])
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestWorkerAndVerifierBriefsRenderAmendmentAboveSavedWords(t *testing.T) {
	f, l, itemID := splitFixture(t)
	ctx := context.Background()
	call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "ev")

	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		stmt := `{"reasons":[{"flaw":"F2","evidence":"ev"}],"scope":["Deliver only what tree holds."],"criteria":{"c5":{"action":"replace","new_text":"New c5 text","reason":"F2: replaced"},"c6":{"action":"keep"}}}`
		_, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: itemID, DesignRunID: "run-design-1", CallIDs: []string{call.CallID}, Statement: []byte(stmt), At: time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// 1. Worker brief via LaneStager.Stage
	tmpl := filepath.Join(t.TempDir(), "brief-template.md")
	writeForkFile(t, tmpl, "# {{ITEM_ID}} {{TITLE}}\n## Task\n{{TASK}}\n## Criteria\n{{CRITERION_1}}\n## Facts\n{{FACTS}}\n## Settled\n{{SETTLED}}\n")
	stager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Template: tmpl, Now: l.cfg.Now}
	base, head := commitTestFiles(t, f.root, 1, 1, "worker-brief")
	if err := stager.Stage(ctx, StageSpec{
		LaneID:     "lane-1",
		ItemID:     itemID,
		RunID:      "run-worker-1",
		Backend:    "builder",
		BaseSHA:    base,
		WorkingDir: WorktreeDir,
	}); err != nil {
		t.Fatalf("stager.Stage: %v", err)
	}
	workerBriefBytes, err := os.ReadFile(filepath.Join(l.laneDirPath("lane-1"), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	workerBrief := string(workerBriefBytes)
	amendIdx := strings.Index(workerBrief, "## Current amendment")
	wordsIdx := strings.Index(workerBrief, "## Saved request words (verbatim;")
	if amendIdx < 0 || wordsIdx < 0 || amendIdx > wordsIdx {
		t.Fatalf("worker brief must render ## Current amendment above ## Saved request words; amendIdx=%d wordsIdx=%d", amendIdx, wordsIdx)
	}

	// 2. Verifier brief via stageJudge
	receipt := &JudgeReceipt{
		Request: run.Request{RunID: "run-judge-1", Backend: "reviewer", ItemID: itemID},
		Options: item.JudgeOptions{ItemID: itemID, Head: head},
	}
	c := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: "run-worker-1", Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head}
	if err := l.stageJudge(ctx, c, receipt, "sess-judge-1"); err != nil {
		t.Fatalf("stageJudge: %v", err)
	}
	judgeBriefBytes, err := os.ReadFile(filepath.Join(l.laneDirPath("lane-1"), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	judgeBrief := string(judgeBriefBytes)
	for _, want := range []string{"## Current amendment", "*replaced*", "Old text:", "New text: New c5 text", "Reason: F2: replaced", "## Saved request words (verbatim;"} {
		if !strings.Contains(judgeBrief, want) {
			t.Errorf("verifier brief missing %q", want)
		}
	}
	if strings.Index(judgeBrief, "## Current amendment") > strings.Index(judgeBrief, "## Saved request words (verbatim;") {
		t.Fatalf("verifier brief must render ## Current amendment above ## Saved request words")
	}
}

func TestWhyShowsPendingRewriteCallWithDesignMover(t *testing.T) {
	_, l, itemID := splitFixture(t)
	recordTestRewriteCall(t, l, itemID, item.RewriteCallerWorker, []string{"F2", "F3"}, "evidence")
	row := whyRowForItem(t, l, splitTestDesignPolicy(t, "designer"), itemID)
	wantWhy := "waiting on the design seat: amendment called by worker for F2, F3"
	if row.Why != wantWhy {
		t.Errorf("Why = %q, want %q", row.Why, wantWhy)
	}
	if row.Mover != "design" {
		t.Errorf("Mover = %q, want %q", row.Mover, "design")
	}
}

type amendmentTestSteps struct {
	Steps
	runFn func(ctx context.Context, req run.Request) (run.Record, string, error)
}

func (s *amendmentTestSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	return s.runFn(ctx, req)
}

func TestJudgeCandidatePassesAmendmentIDAndRejudgesOnAmendmentStale(t *testing.T) {
	_, l, itemID := splitFixture(t)
	ctx := context.Background()
	call := recordTestRewriteCall(t, l, itemID, item.RewriteCallerOperator, []string{"F2"}, "ev")

	var am1, am2 item.Amendment
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		wfJSON := `{"name":"test-wf","stages":[{"id":"build","kind":"agent","seat":"build","access":"write"},{"id":"verify","kind":"agent","seat":"review","access":"read_only"}]}`
		if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES(?,?,?,?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow, source=excluded.source, graph=excluded.graph`, itemID, "test-wf", "test", wfJSON); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET judge_mode='agent' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		var rerr error
		am1, rerr = item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: itemID, DesignRunID: "run-design-1", CallIDs: []string{call.CallID},
			Statement: []byte(`{"reasons":[{"flaw":"F2","evidence":"ev"}],"scope":["s1"],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`),
			At:        time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		})
		return rerr
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	base, head := commitTestFiles(t, l.lanePath("lane-1"), 1, 1, "judge-stale")
	tree, err := l.revParse(ctx, l.lanePath("lane-1"), head+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}

	hashes := map[string]string{}
	classes := map[string]string{}
	_ = l.readStore(ctx, func(r *store.Reader) error {
		rows, qerr := r.Query(`SELECT criterion_id, text, claim_class FROM item_criteria WHERE item_id=?`, itemID)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var cid, text, cls string
			if err := rows.Scan(&cid, &text, &cls); err != nil {
				return err
			}
			hashes[cid] = item.CriterionHash(text)
			classes[cid] = cls
		}
		return rows.Err()
	})

	var seenEvalRuns int
	l.cfg.Steps = &amendmentTestSteps{
		Steps: l.cfg.Steps,
		runFn: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			seenEvalRuns++
			dir := RunDir(l.cfg.Root, req.RunID)
			_ = os.MkdirAll(dir, 0o755)
			verdicts := make([]map[string]any, 0, 6)
			for _, cid := range []string{"c1", "c2", "c3", "c4", "c5", "c6"} {
				verdicts = append(verdicts, map[string]any{
					"criterion_id":   cid,
					"criterion_hash": hashes[cid],
					"verdict":        "done",
					"claim_class":    classes[cid],
					"reason":         "ok",
					"evidence":       []string{"test"},
				})
			}
			out := map[string]any{
				"outcome":        "pass",
				"evaluated_head": head,
				"evaluated_tree": tree,
				"verdicts":       verdicts,
			}
			raw, _ := json.Marshal(out)
			_ = os.WriteFile(filepath.Join(dir, evalOutputFile), raw, 0o644)
			if seenEvalRuns == 1 {
				s2, err := store.Open(ctx, l.cfg.Store, true)
				if err == nil {
					_ = s2.WriteTx(ctx, func(tx *store.Tx) error {
						var rerr error
						am2, rerr = item.RecordAmendment(ctx, tx, item.AmendmentInput{
							ItemID: itemID, DesignRunID: "run-design-2",
							Statement: []byte(`{"reasons":[{"flaw":"F3","evidence":"new ev"}],"scope":["s2"],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`),
							At:        time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC),
						})
						return rerr
					})
					s2.Close()
				}
			}
			return run.Record{RunID: req.RunID, State: run.StateExited, ExitCode: intPtr(0)}, "RESULT: done\n", nil
		},
	}

	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	l.cfg.Policy.Seats["review"] = "builder"
	b := l.cfg.Policy.Backends["builder"]
	b.Model = "m1"
	l.cfg.Policy.Backends["builder"] = b

	if err := os.MkdirAll(l.laneDirPath("lane-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), BriefFile), []byte("worker brief"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), SessionIDFile), []byte("sess-worker-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := Candidate{
		ItemID: itemID, LaneID: "lane-1", RunID: "run-worker-1", Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head,
	}
	var res LoopResult
	cand, ok, err := l.judgeCandidate(ctx, c, &res)
	if err != nil || !ok {
		var refusalDetail string
		_ = l.readStore(ctx, func(r *store.Reader) error {
			_ = r.QueryRow(`SELECT payload FROM events WHERE kind='drain.refusal' ORDER BY seq DESC LIMIT 1`).Scan(&refusalDetail)
			return nil
		})
		t.Fatalf("judgeCandidate failed: ok=%v err=%v refusal=%s seenEvalRuns=%d", ok, err, refusalDetail, seenEvalRuns)
	}
	if seenEvalRuns != 2 {
		t.Fatalf("expected 2 verifier runs (1 stale under %s, 1 fresh under %s), got %d", am1.AmendmentID, am2.AmendmentID, seenEvalRuns)
	}
	if cand.Judge == nil || cand.Judge.Options.AmendmentID != am2.AmendmentID {
		t.Fatalf("expected final JudgeOptions.AmendmentID = %q, got %+v", am2.AmendmentID, cand.Judge)
	}
}

func TestWhyDeferralSummaryOriginAndNeedsOwner(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "item.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	var origID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Handle all cases."),
			Title:       "Origin request",
			Destination: item.Destination{To: "last"},
			At:          t0,
		})
		if err != nil {
			return err
		}
		origID = env.ID
		rawStmt, _ := json.Marshal(map[string]any{
			"reasons": []map[string]string{{"flaw": "F4", "evidence": "Deferring."}},
			"scope":   []string{"Core only."},
			"deferred_cases": []map[string]string{
				{"label": "edge-a", "title": "Edge A", "case_text": "Handle edge A."},
			},
			"remaining_followup": map[string]string{
				"label": "remaining", "title": "Remaining", "case_text": "Handle remaining.",
			},
		})
		_, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID: origID, DesignRunID: "run-1", Statement: rawStmt, At: t0.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var edgeAID, remID string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		sum, err := item.ReadDeferralSummary(r, origID)
		if err != nil {
			return err
		}
		for _, c := range sum.Cases {
			if c.Label == "edge-a" {
				edgeAID = c.FollowupID
			} else {
				remID = c.FollowupID
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Land origID and edgeAID -> origID shows "landed; 1 of 2 deferred cases landed", remID shows origin.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id IN (?,?)`, origID, edgeAID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		ans, err := WhyForItem(r, Pass{}, nil, nil, origID)
		if err != nil {
			return err
		}
		byID := map[string]WhyRow{}
		for _, row := range ans.Rows {
			byID[row.ItemID] = row
		}
		if byID[origID].Why != "landed; 1 of 2 deferred cases landed" {
			t.Fatalf("origID Why = %q, want 'landed; 1 of 2 deferred cases landed'", byID[origID].Why)
		}
		if byID[remID].DeferredOrigin == nil || byID[remID].DeferredOrigin.OriginItemID != origID {
			t.Fatalf("remID DeferredOrigin = %+v", byID[remID].DeferredOrigin)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Close remID without owner release -> both remID and origID surface as needing owner.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, remID, "dropped", "operator", t0.Add(3*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		ans, err := WhyForItem(r, Pass{}, nil, nil, remID)
		if err != nil {
			return err
		}
		for _, row := range ans.Rows {
			if row.ItemID == remID && row.Class != "needs you" {
				t.Fatalf("closed follow-up without release Class = %q, want 'needs you'", row.Class)
			}
		}
		ansOrig, err := WhyForItem(r, Pass{}, nil, nil, origID)
		if err != nil {
			return err
		}
		for _, row := range ansOrig.Rows {
			if row.ItemID == origID && row.Class != "needs you" {
				t.Fatalf("origID with closed follow-up without release Class = %q, want 'needs you'", row.Class)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

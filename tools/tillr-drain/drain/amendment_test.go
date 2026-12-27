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
	def, defErr := definition.GitLean()
	if defErr != nil {
		t.Fatal(defErr)
	}
	var out Decision
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		envs, err := planWithDetails(context.Background(), r, Pass{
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

	// 5. OBSTACLE: owner -> owner settlement status plus a whale-routed conflict.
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
			if conflicts[itemID].Status != "raised" || conflicts[itemID].WaitingOn != "design" || conflicts[itemID].Mover != "" {
				t.Fatalf("expected raised/design conflict, got %+v", conflicts[itemID])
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
	judgeBriefBytes, err := os.ReadFile(filepath.Join(run.DurableDir(l.laneDirPath("lane-1"), receipt.Request.RunID), BriefFile))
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

type ownerNoWorkflowFixture struct {
	f                  refusalLoopFixture
	l                  *Loop
	base, head, itemID string
	quote              string
	conflict           item.Conflict
}

// noWorkflowOwnerFixtureForDST extracts the controlled pending candidate used by
// the owner hold case: no workflow release is simulated or consumed.
func noWorkflowOwnerFixtureForDST(t *testing.T) ownerNoWorkflowFixture {
	t.Helper()
	ctx := context.Background()
	f, l, itemID := splitFixture(t)
	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("lane-1")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "work.txt")
	runGit(t, wt, "commit", "-qm", "worker commit")
	head := runGit(t, wt, "rev-parse", "HEAD")
	runID := "run-worker-lu-1"
	var quote string
	if err := l.readStore(ctx, func(r *store.Reader) error {
		raw, err := item.RequestWords(r, itemID)
		quote = strings.TrimSpace(strings.Split(string(raw), "\n")[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{ItemID: itemID, RunID: runID, HeadSHA: head, Entries: []item.LeftUndoneEntryInput{{Quote: quote, Reason: item.LeftUndoneReasonOtherSeat, Evidence: "design owns slice table"}}, At: l.cfg.Now()}); err != nil {
			return err
		}
		req := &run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder"}
		cand := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: runID, Worktree: wt, BaseSHA: base, HeadSHA: head, Request: req}
		return appendEffect(tx, dispatchStartedKind, runID, pendingWork{Decision: Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: req}, Candidate: &cand}, l.cfg.Now())
	})
	return ownerNoWorkflowFixture{f: f, l: l, base: base, head: head, itemID: itemID, quote: quote, conflict: item.Conflict{ConflictID: "conflict-lu", ItemID: itemID, RunID: runID, Text: "requires whale decision", Status: "whale", WaitingOn: "whale"}}
}

func TestLeftUndoneRoutesToDesignBeforeVerifyAndSettles(t *testing.T) {
	ctx := context.Background()
	commitLane := func(t *testing.T, l *Loop, lane, file, body string) string {
		t.Helper()
		wt := l.lanePath(lane)
		if err := os.WriteFile(filepath.Join(wt, file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, wt, "add", file)
		runGit(t, wt, "commit", "-qm", "worker commit")
		return runGit(t, wt, "rev-parse", "HEAD")
	}
	t.Run("every entry stands: records amendment and advances kept candidate to verify", func(t *testing.T) {
		x := noWorkflowOwnerFixtureForDST(t)
		f, l, itemID := x.f, x.l, x.itemID
		base, head, quote := x.base, x.head, x.quote
		runID := "run-worker-lu-1"
		conflict := x.conflict
		fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, conflict, l.cfg.Now()) })
		before := countStoreEvents(t, f.storePath, dispatchStartedKind, "")
		for range 2 {
			p := decisionFor(t, l, itemID)
			if p.decision.Action != ActionHold || p.decision.Reason != ReasonSettleFailed {
				t.Fatalf("expected typed settlement hold, got %s %s", p.decision.Action, p.decision.Reason)
			}
			if p.work == nil || p.work.Candidate == nil || p.work.Candidate.HeadSHA != head || p.work.Candidate.RunID != runID {
				t.Fatalf("lost pending candidate: %+v", p.work)
			}
			if candidates, err := l.findGateableCandidates(ctx); err != nil || len(candidates) != 0 {
				t.Fatalf("gate coordinator found %v while blocked: %v", candidates, err)
			}
			if applied, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || applied {
				t.Fatalf("direct application while blocked: applied=%v err=%v", applied, err)
			}
		}
		if countStoreEvents(t, f.storePath, dispatchStartedKind, "") != before || countStoreEvents(t, f.storePath, examinationOwnerKind, runID) != 0 {
			t.Fatal("dispatched or claimed an examination while waiting for the owner")
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			entries, err := item.PendingLeftUndone(r, itemID)
			if err == nil && (len(entries) != 1 || entries[0].RunID != runID || entries[0].HeadSHA != head) {
				t.Errorf("pending left-undone evidence: %+v", entries)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		conflict.Status, conflict.WaitingOn = "answered", "build"
		fixtureWrite(t, f, func(tx *store.Tx) error { return item.RecordConflict(tx, conflict, l.cfg.Now()) })

		// Planner must route to design (ReasonLeftUndoneDesign) before verify (ActionJudge).
		d := decisionFor(t, l, itemID).decision
		if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonLeftUndoneDesign {
			t.Fatalf("expected ActionDispatch on design for ReasonLeftUndoneDesign, got %+v", d)
		}
		if d.RunRequest == nil || d.RunRequest.ReadOnlyGroup == "" || d.RunRequest.NodeID == "" {
			t.Fatalf("left-undone read-only group request must set ReadOnlyGroup and NodeID, got %+v", d.RunRequest)
		}

		// Settle design run with amendment-statement.json -> every entry stands.
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), d.RunRequest.RunID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		stmt, _ := json.Marshal(map[string]any{
			"reasons":  []map[string]any{{"flaw": "F1", "evidence": "design owns slice table"}},
			"readings": []map[string]any{{"quote": quote, "reading": "design marks slice built", "share_seat": "design"}},
			"scope":    []string{"implement gate stop cause"},
			"criteria": map[string]any{"c5": map[string]any{"action": "keep"}, "c6": map[string]any{"action": "keep"}},
		})
		if err := os.WriteFile(filepath.Join(durableDir, amendmentStatementFile), stmt, 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: d.RunRequest.RunID, State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &LoopResult{})
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}

		// Kept candidate must now advance directly to ActionJudge (verify) without re-running worker.
		dNext := decisionFor(t, l, itemID).decision
		if dNext.Action != ActionJudge {
			t.Fatalf("expected kept candidate to advance to ActionJudge, got %+v", dNext)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			entries, err := item.LeftUndoneEntries(r, itemID)
			if err != nil {
				return err
			}
			if len(entries) != 1 || entries[0].Status != item.LeftUndoneStatusStands || entries[0].AmendmentID == "" {
				t.Fatalf("expected left-undone entry stands with amendment_id, got %+v", entries)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("rejected entry returns to worker as finding", func(t *testing.T) {
		f, l, itemID := splitFixture(t)
		l.cfg.Policy = splitTestDesignPolicy(t, "designer")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitLane(t, l, "lane-1", "work.txt", "done\n")
		runID := "run-worker-lu-rej"

		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		var entryID string
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			entries, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
				ItemID:  itemID,
				RunID:   runID,
				HeadSHA: head,
				Entries: []item.LeftUndoneEntryInput{
					{CriterionID: "c5", Reason: item.LeftUndoneReasonTreeDoesNotEstablish, Evidence: "missing column"},
				},
				At: l.cfg.Now(),
			})
			if err != nil {
				return err
			}
			entryID = entries[0].EntryID
			req := &run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder"}
			cand := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: runID, Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head, Request: req}
			w := pendingWork{
				Decision:  Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: req},
				Candidate: &cand,
			}
			return appendEffect(tx, dispatchStartedKind, runID, w, l.cfg.Now())
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()

		d := decisionFor(t, l, itemID).decision
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), d.RunRequest.RunID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		ans := `{"entries":[{"entry_id":"` + entryID + `","status":"rejected","note":"column already exists in gate_runs"}]}`
		if err := os.WriteFile(filepath.Join(durableDir, leftUndoneAnswerFile), []byte(ans), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: d.RunRequest.RunID, State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &LoopResult{})
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}

		if err := l.readStore(ctx, func(r *store.Reader) error {
			entries, err := item.LeftUndoneEntries(r, itemID)
			if err != nil {
				return err
			}
			if len(entries) != 1 || entries[0].Status != item.LeftUndoneStatusRejected {
				t.Fatalf("expected rejected status, got %+v", entries)
			}
			var refusalPayload string
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind='drain.refusal' ORDER BY seq DESC LIMIT 1`).Scan(&refusalPayload); err != nil {
				return err
			}
			if !strings.Contains(refusalPayload, "column already exists in gate_runs") {
				t.Fatalf("expected rejected finding in refusal payload: %s", refusalPayload)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("owner escalation holds item on owner", func(t *testing.T) {
		f, l, itemID := splitFixture(t)
		l.cfg.Policy = splitTestDesignPolicy(t, "designer")
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		head := commitLane(t, l, "lane-1", "work.txt", "done\n")
		runID := "run-worker-lu-own"

		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			t.Fatal(err)
		}
		var entryID string
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			entries, err := item.RecordLeftUndone(ctx, tx, item.LeftUndoneInput{
				ItemID:  itemID,
				RunID:   runID,
				HeadSHA: head,
				Entries: []item.LeftUndoneEntryInput{
					{CriterionID: "c5", Reason: item.LeftUndoneReasonRulingForbids, Evidence: "ruling conflicts"},
				},
				At: l.cfg.Now(),
			})
			if err != nil {
				return err
			}
			entryID = entries[0].EntryID
			req := &run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder"}
			cand := Candidate{ItemID: itemID, LaneID: "lane-1", RunID: runID, Worktree: l.lanePath("lane-1"), BaseSHA: base, HeadSHA: head, Request: req}
			w := pendingWork{
				Decision:  Decision{ItemID: itemID, LaneID: "lane-1", Action: ActionDispatch, Seat: "build", RunRequest: req},
				Candidate: &cand,
			}
			return appendEffect(tx, dispatchStartedKind, runID, w, l.cfg.Now())
		}); err != nil {
			t.Fatal(err)
		}
		s.Close()

		d := decisionFor(t, l, itemID).decision
		durableDir := run.DurableDir(l.laneDirPath("lane-1"), d.RunRequest.RunID)
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			t.Fatal(err)
		}
		ans := `{"entries":[{"entry_id":"` + entryID + `","status":"owner","note":"need owner ruling"}],"owner_question":"Should we relax the ruling?"}`
		if err := os.WriteFile(filepath.Join(durableDir, leftUndoneAnswerFile), []byte(ans), 0o644); err != nil {
			t.Fatal(err)
		}
		rec := run.Record{RunID: d.RunRequest.RunID, State: run.StateExited, ExitCode: intPtr(0)}
		out := l.settleLeftUndoneRun(ctx, d, *d.RunRequest, rec, "lane-1", "RESULT: done\n", l.cfg.Now(), &LoopResult{})
		if out.err != nil {
			t.Fatalf("settleLeftUndoneRun error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			conflicts, err := item.ReadConflicts(r)
			if err != nil {
				return err
			}
			c, ok := conflicts[itemID]
			if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.Mover != "" {
				t.Fatalf("expected raised/design conflict, got %+v", conflicts)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("left-undone list with no commit is treated as an obstacle", func(t *testing.T) {
		f, l, itemID := splitFixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		runID := "run-worker-lu-nocommit"
		d := Decision{
			ItemID: itemID, LaneID: "lane-1", Seat: "build", Action: ActionDispatch,
			RunRequest: &run.Request{ItemID: itemID, RunID: runID, LaneID: "lane-1", Backend: "builder"},
		}
		rec := run.Record{RunID: runID, State: run.StateExited, ExitCode: intPtr(0)}
		log := "LEFT-UNDONE: [{\"criterion_id\":\"c5\",\"reason\":\"other-seat\",\"evidence\":\"needs design\"}]\nRESULT: done\n"
		out := l.settle(ctx, d, rec, log, base, "tick-1", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, true)
		if out.err != nil {
			t.Fatalf("settle error = %v", out.err)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var holds int
			if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='drain.obstacle-hold' AND object_id=?`, itemID).Scan(&holds); err != nil {
				return err
			}
			if holds == 0 {
				t.Fatalf("expected drain.obstacle-hold event for left-undone without commit")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

type plannerFlawSteps struct {
	*workflowSteps
	onRun func(req run.Request, laneDir, outDir, brief string) (report string)
	runs  []run.Request
}

func (s *plannerFlawSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	outDir := nodeOutputsDir(s.f.root, req.RunID)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return run.Record{}, "", err
	}
	briefBytes, _ := os.ReadFile(filepath.Join(laneDir, BriefFile))
	report := "RESULT: done\n"
	if s.onRun != nil {
		report = s.onRun(req, laneDir, outDir, string(briefBytes))
	}
	reportPath := filepath.Join(laneDir, "report.md")
	writeForkFile(s.t, reportPath, report)
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     intPtr(0),
		StartedAt:    "2026-12-01T10:00:00Z",
		FinishedAt:   "2026-12-01T10:00:05Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
	}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, nil
}

func plannerFlawFixture(t *testing.T, onRun func(req run.Request, laneDir, outDir, brief string) string) (refusalLoopFixture, *Loop, string, *plannerFlawSteps) {
	t.Helper()
	f, l, itemID := splitFixture(t)
	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	for _, rel := range []string{
		"config/tillr/workflows/planned-build@v1.json",
		"config/tillr/workflows/build-pieces@v1.json",
		"config/tillr/plan-guidance.md",
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		writeForkFile(t, filepath.Join(f.root, rel), string(raw))
	}
	runGit(t, f.root, "add", "config/tillr/workflows/planned-build@v1.json", "config/tillr/workflows/build-pieces@v1.json", "config/tillr/plan-guidance.md")
	runGit(t, f.root, "commit", "-qm", "add workflows and plan guidance")
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	for _, lane := range l.cfg.Lanes {
		runGit(t, l.lanePath(lane), "reset", "--hard", trunk)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='planned-build@v1', state='blocked' WHERE item_id='queue-before'`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE items SET workflow='planned-build@v1' WHERE item_id=?`, itemID)
		return err
	})
	baseSteps := &workflowSteps{t: t, f: f}
	steps := &plannerFlawSteps{workflowSteps: baseSteps, onRun: onRun}
	l.cfg.Steps = steps
	return f, l, itemID, steps
}

const testValidProposalJSON = `{"target":"work","workflow":"build-pieces@v1","args":{"pieces":[{"id":"piece-1","seat":"build","access":"write","write_scope":["pkg/a.go"],"prompt":"Implement part A."}]}}`

func TestPlannerFlawCallLifecycle(t *testing.T) {
	ctx := context.Background()

	t.Run("invalid-flaw-refused-back-to-plan", func(t *testing.T) {
		var turn int
		_, l, itemID, steps := plannerFlawFixture(t, func(req run.Request, laneDir, outDir, brief string) string {
			turn++
			if turn == 1 {
				writeForkFile(t, filepath.Join(outDir, flawCallFile), `{"flaws":[{"flaw":"F99","quote":"x","evidence":"unknown flaw"}]}`)
			}
			return "RESULT: done\n"
		})
		var res LoopResult
		graphPass(t, l, &res) // dispatch plan
		graphPass(t, l, &res) // settle plan -> RefusalPlanOutput
		if res.RefusedSteps[RefusalPlanOutput] != 1 {
			t.Fatalf("expected 1 RefusalPlanOutput, got %+v", res.RefusedSteps)
		}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			rc, err := item.PendingRewriteCall(r, itemID)
			if err != nil {
				return err
			}
			if rc != nil {
				t.Fatalf("expected no rewrite call on invalid flaw-call.json, got %+v", rc)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		next := decisionFor(t, l, itemID).decision
		if next.Action != ActionDispatch || next.Seat != "plan" || next.Reason != ReasonReturned || next.Returned == nil || next.Returned.Cause != RefusalPlanOutput {
			t.Fatalf("expected immediate return to plan with RefusalPlanOutput, got %+v", next)
		}
		if len(steps.runs) != 1 {
			t.Fatalf("expected 1 run so far, got %d", len(steps.runs))
		}
	})

	t.Run("with-proposal-no-amendment-proceeds-to-work", func(t *testing.T) {
		var sawBuildPiece bool
		_, l, itemID, steps := plannerFlawFixture(t, func(req run.Request, laneDir, outDir, brief string) string {
			switch req.NodeID {
			case "plan":
				writeForkFile(t, filepath.Join(outDir, "proposal"), testValidProposalJSON)
				writeForkFile(t, filepath.Join(outDir, flawCallFile), `{"flaws":[{"flaw":"F3","quote":"Parent request","evidence":"minor wording concern"}]}`)
				return "RESULT: done\n"
			case "work/piece-piece-1":
				sawBuildPiece = true
				return "RESULT: done\n"
			default:
				return "NO-AMENDMENT: request is clear as written\nRESULT: done\n"
			}
		})
		var res LoopResult
		graphPass(t, l, &res) // dispatch plan
		graphPass(t, l, &res) // settle plan -> records rewrite call + advances to work.piece-1
		// Next decision must hold work and dispatch plan (ReasonRewriteCallDesign) for mechanical F3 rewrite.
		designDec := decisionFor(t, l, itemID).decision
		if designDec.Action != ActionDispatch || designDec.Seat != "plan" || designDec.Reason != ReasonRewriteCallDesign || designDec.RewriteCall == nil || designDec.RewriteCall.Caller != item.RewriteCallerPlanner {
			t.Fatalf("expected planner ReasonRewriteCallDesign on plan seat, got %+v", designDec)
		}
		if !designDec.RewriteProposal || designDec.RewriteWorkflow == nil {
			t.Fatalf("expected saved expanded workflow on rewrite decision, got %+v", designDec)
		}
		if sawBuildPiece {
			t.Fatal("work.piece-1 must not start before rewrite answers")
		}
		graphPass(t, l, &res) // dispatch plan rewrite
		graphPass(t, l, &res) // settle plan rewrite NO-AMENDMENT -> restores work.piece-1
		graphPass(t, l, &res) // dispatch work.piece-1
		if !sawBuildPiece {
			t.Fatal("expected work.piece-1 to run after rewrite answered NO-AMENDMENT")
		}
		if len(steps.runs) != 3 || steps.runs[1].Seat != "plan" || steps.runs[2].NodeID != "work/piece-piece-1" {
			t.Fatalf("expected plan -> plan(rewrite) -> work/piece-piece-1 runs, got %+v", steps.runs)
		}
	})

	t.Run("with-proposal-readings-only-amendment-proceeds-to-work-with-brief", func(t *testing.T) {
		_, l, itemID, steps := plannerFlawFixture(t, func(req run.Request, laneDir, outDir, brief string) string {
			switch req.NodeID {
			case "plan":
				writeForkFile(t, filepath.Join(outDir, "proposal"), testValidProposalJSON)
				writeForkFile(t, filepath.Join(outDir, flawCallFile), `{"flaws":[{"flaw":"F3","quote":"Owner's words","evidence":"clarify reading"}]}`)
				return "RESULT: done\n"
			case "work/piece-piece-1":
				return "RESULT: done\n"
			default:
				durableDir := run.DurableDir(laneDir, req.RunID)
				writeForkFile(t, filepath.Join(durableDir, amendmentStatementFile), `{"reasons":[{"flaw":"F3","evidence":"clarify reading"}],"readings":[{"quote":"Owner's words","reading":"Treat as single component"}],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`)
				return "RESULT: done\n"
			}
		})
		var res LoopResult
		graphPass(t, l, &res) // dispatch plan
		graphPass(t, l, &res) // settle plan
		graphPass(t, l, &res) // dispatch design
		graphPass(t, l, &res) // settle design (readings-only amendment) -> restores work/piece-piece-1
		workDec := decisionFor(t, l, itemID).decision
		if workDec.Seat != "build" || workDec.Workflow == nil || workDec.Workflow.Stages[workDec.NodeIndex].ID != "work/piece-piece-1" {
			t.Fatalf("expected work/piece-piece-1 on build seat, got %+v", workDec)
		}
		tmpl := filepath.Join(t.TempDir(), "brief-template.md")
		writeForkFile(t, tmpl, "# {{ITEM_ID}} {{TITLE}}\n## Task\n{{TASK}}\n## Criteria\n{{CRITERION_1}}\n## Facts\n{{FACTS}}\n## Settled\n{{SETTLED}}\n")
		stager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Template: tmpl, Now: l.cfg.Now}
		if err := stager.Stage(ctx, StageSpec{
			ItemID:     itemID,
			LaneID:     workDec.LaneID,
			RunID:      workDec.RunRequest.RunID,
			WorkingDir: WorktreeDir,
			BaseSHA:    l.headOf(ctx, workDec.LaneID),
			Node:       &workDec.Workflow.Stages[workDec.NodeIndex],
		}); err != nil {
			t.Fatalf("stage work/piece-piece-1: %v", err)
		}
		brief, err := os.ReadFile(filepath.Join(l.laneDirPath(workDec.LaneID), BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(brief), "Treat as single component") {
			t.Fatalf("expected amendment reading in piece brief, got:\n%s", brief)
		}
		if len(steps.runs) != 3 || steps.runs[2].NodeID != "work/piece-piece-1" {
			t.Fatalf("expected work/piece-piece-1 to run, got %+v", steps.runs)
		}
	})

	t.Run("with-proposal-scope-amendment-reruns-plan", func(t *testing.T) {
		_, l, itemID, _ := plannerFlawFixture(t, func(req run.Request, laneDir, outDir, brief string) string {
			switch req.NodeID {
			case "plan":
				writeForkFile(t, filepath.Join(outDir, "proposal"), testValidProposalJSON)
				writeForkFile(t, filepath.Join(outDir, flawCallFile), `{"flaws":[{"flaw":"F2","quote":"A works； B works.","evidence":"scope changed"}]}`)
				return "RESULT: done\n"
			default:
				durableDir := run.DurableDir(laneDir, req.RunID)
				writeForkFile(t, filepath.Join(durableDir, amendmentStatementFile), `{"reasons":[{"flaw":"F2","evidence":"scope changed"}],"scope":["Deliver only what the tree establishes."],"criteria":{"c5":{"action":"replace","new_text":"A works as established","reason":"F2"},"c6":{"action":"keep"}}}`)
				return "RESULT: done\n"
			}
		})
		var res LoopResult
		graphPass(t, l, &res) // dispatch plan
		graphPass(t, l, &res) // settle plan
		graphPass(t, l, &res) // dispatch design
		graphPass(t, l, &res) // settle design (scope+criteria amendment) -> dispatches plan again
		replanDec := decisionFor(t, l, itemID).decision
		if replanDec.Seat != "plan" || replanDec.NodeIndex != 0 {
			t.Fatalf("expected re-plan at node 0 on plan seat, got action=%s seat=%s nodeIndex=%d", replanDec.Action, replanDec.Seat, replanDec.NodeIndex)
		}
	})

	t.Run("without-proposal-amendment-reruns-plan", func(t *testing.T) {
		_, l, itemID, _ := plannerFlawFixture(t, func(req run.Request, laneDir, outDir, brief string) string {
			switch req.NodeID {
			case "plan":
				writeForkFile(t, filepath.Join(outDir, flawCallFile), `{"flaws":[{"flaw":"F3","quote":"Parent request","evidence":"whole-request flaw prevents cutting pieces"}]}`)
				return "RESULT: done\n"
			default:
				durableDir := run.DurableDir(laneDir, req.RunID)
				writeForkFile(t, filepath.Join(durableDir, amendmentStatementFile), `{"reasons":[{"flaw":"F3","evidence":"clarify"}],"readings":[{"quote":"Owner's words","reading":"Clarified"}],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`)
				return "RESULT: done\n"
			}
		})
		var res LoopResult
		graphPass(t, l, &res) // dispatch plan
		graphPass(t, l, &res) // settle plan
		designDec := decisionFor(t, l, itemID).decision
		if designDec.Action != ActionDispatch || designDec.Seat != "plan" || designDec.Reason != ReasonRewriteCallDesign || designDec.RewriteProposal {
			t.Fatalf("expected ReasonRewriteCallDesign on plan seat with RewriteProposal=false, got %+v", designDec)
		}
		graphPass(t, l, &res) // dispatch design
		graphPass(t, l, &res) // settle design -> dispatches plan again
		replanDec := decisionFor(t, l, itemID).decision
		if replanDec.Seat != "plan" || replanDec.NodeIndex != 0 {
			t.Fatalf("expected re-plan at node 0 after amendment without proposal, got action=%s seat=%s nodeIndex=%d", replanDec.Action, replanDec.Seat, replanDec.NodeIndex)
		}
	})

	t.Run("without-proposal-split-statement-splits-item", func(t *testing.T) {
		_, l, itemID, _ := plannerFlawFixture(t, func(req run.Request, laneDir, outDir, brief string) string {
			switch req.NodeID {
			case "plan":
				writeForkFile(t, filepath.Join(outDir, flawCallFile), `{"flaws":[{"flaw":"F5","quote":"A works； B works.","evidence":"two independent behaviors"}]}`)
				return "RESULT: done\n"
			default:
				durableDir := run.DurableDir(laneDir, req.RunID)
				writeForkFile(t, filepath.Join(durableDir, rewriteSplitFile), splitExample)
				return "RESULT: done\n"
			}
		})
		var res LoopResult
		graphPass(t, l, &res) // dispatch plan
		graphPass(t, l, &res) // settle plan
		graphPass(t, l, &res) // dispatch design
		graphPass(t, l, &res) // settle design (split-statement.json)
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var callStatus string
			if err := r.QueryRow(`SELECT status FROM request_rewrite_calls WHERE item_id=?`, itemID).Scan(&callStatus); err != nil {
				return err
			}
			if callStatus != item.RewriteStatusSplit {
				t.Fatalf("expected rewrite call status %q, got %q", item.RewriteStatusSplit, callStatus)
			}
			var children int
			if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=?`, itemID).Scan(&children); err != nil {
				return err
			}
			if children != 2 {
				t.Fatalf("expected 2 split child edges on parent, got %d", children)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFilingReadPreWorkerAndPlannerIntegration(t *testing.T) {
	ctx := context.Background()

	t.Run("planned-build skips redundant pre-read", func(t *testing.T) {
		f, l := generatedFixture(t)
		l.cfg.Policy.Seats["scout"] = "fixture"
		l.cfg.Policy.Seats["plan"] = "fixture"
		l.cfg.Policy.Seats["verify"] = "fixture"
		l.cfg.Policy.Seats["edit"] = "fixture"
		l.cfg.Policy.Seats["test-write"] = "fixture"
		l.cfg.Policy.Seats["test-run"] = "fixture"
		l.cfg.Policy.Seats["docs"] = "fixture"
		l.cfg.Policy.Seats["review"] = "fixture"
		l.cfg.Policy.ReadOnlySeats = []string{"scout", "verify", "review", "test-run"}
		rawWF, err := os.ReadFile("../../../config/tillr/workflows/planned-build@v1.json")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/planned-build@v1.json"), string(rawWF))
		runGit(t, f.root, "add", "config/tillr/workflows/planned-build@v1.json")
		runGit(t, f.root, "commit", "-qm", "add planned-build@v1")
		id := fileFixtureRequestWith(t, f, "Implement feature with plan.\n", "build", "planned-build@v1", []string{"docs/notes.md"}, false)
		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Seat != "plan" || d.FilingRead || d.Reason == ReasonFilingRead {
			t.Fatalf("planned-build must dispatch plan directly without pre-read, got %+v", d)
		}
	})

	t.Run("single-worker clean filing read proceeds to build and surfaces being read", func(t *testing.T) {
		f, l := generatedFixture(t)
		installWorkflowDefinition(t, f)
		l.cfg.Policy.Seats["scout"] = "fixture"
		id := fileFixtureRequestWith(t, f, "Update the notes cleanly.\n", "build", item.SingleWorkerWorkflow, []string{"docs/"}, false)

		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Seat != item.SeatScout || d.Reason != ReasonFilingRead || !d.FilingRead || d.RunRequest == nil || d.RunRequest.NodeID != ReasonFilingRead {
			t.Fatalf("expected filing-read dispatch on scout, got %+v", d)
		}

		// Queue status displays "being read" for ReasonFilingRead.
		var ans WhyAnswer
		lanes := []string{d.LaneID}
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var werr error
			ans, werr = Why(r, Pass{AvailableLanes: &lanes}, l.cfg.Policy, nil)
			return werr
		}); err != nil {
			t.Fatal(err)
		}
		var foundWhy string
		for _, r := range ans.Rows {
			if r.ItemID == id {
				foundWhy = r.Why
			}
		}
		if !strings.Contains(foundWhy, "being read") {
			t.Fatalf("Why row for filing read = %q, want 'being read'", foundWhy)
		}

		// Stage the filing read brief and verify outputs/words/flaws.
		stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		spec := StageSpec{
			ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Backend: d.RunRequest.Backend,
			WorkingDir: WorktreeDir, BaseSHA: runGit(t, f.root, "rev-parse", TrunkRef), FilingRead: true,
		}
		if err := stager.Stage(ctx, spec); err != nil {
			t.Fatal(err)
		}
		briefBytes, err := os.ReadFile(filepath.Join(f.laneRoot, d.LaneID, BriefFile))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(briefBytes), "filing-read.json") || !strings.Contains(string(briefBytes), "Update the notes cleanly.") {
			t.Fatalf("unexpected filing-read brief:\n%s", briefBytes)
		}
		accessBytes, err := os.ReadFile(filepath.Join(f.laneRoot, d.LaneID, AccessFile))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(accessBytes)); got != run.AccessReadOnly {
			t.Fatalf("filing-read staged access = %q, want %q", got, run.AccessReadOnly)
		}

		// Write clean filing-read.json and settle.
		outDir := nodeOutputsDir(f.root, d.RunRequest.RunID)
		if err := os.WriteFile(filepath.Join(outDir, filingReadFile), []byte(`{"clean": true}`), 0o600); err != nil {
			t.Fatal(err)
		}
		exit0 := 0
		ts := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: id, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: &exit0, StartedAt: ts, FinishedAt: ts}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		out := l.settleFilingReadRun(ctx, d, *d.RunRequest, rec, d.LaneID, "RESULT: done\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleFilingReadRun error = %v", out.err)
		}

		// Next tick dispatches the build worker.
		next := planFor(t, l, id)
		if next.Action != ActionDispatch || next.Seat != "build" || next.FilingRead {
			t.Fatalf("expected build dispatch after clean filing read, got %+v", next)
		}
	})

	t.Run("single-worker flawed filing read routes to design seat", func(t *testing.T) {
		f, l := generatedFixture(t)
		installWorkflowDefinition(t, f)
		l.cfg.Policy.Seats["scout"] = "fixture"
		id := fileFixtureRequestWith(t, f, "Update slice table to mark Slice 9 built.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)

		d := planFor(t, l, id)
		if d.Action != ActionDispatch || !d.FilingRead {
			t.Fatalf("expected filing-read dispatch, got %+v", d)
		}
		outDir := nodeOutputsDir(f.root, d.RunRequest.RunID)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, filingReadFile), []byte(`{"clean": false, "flaws": [{"flaw": "F1", "quote": "mark Slice 9 built", "evidence": "design seat only"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		exit0 := 0
		ts := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: id, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: &exit0, StartedAt: ts, FinishedAt: ts}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		out := l.settleFilingReadRun(ctx, d, *d.RunRequest, rec, d.LaneID, "RESULT: done\n", l.cfg.Now())
		if out.err != nil {
			t.Fatalf("settleFilingReadRun error = %v", out.err)
		}

		// Next tick routes to design (ReasonRewriteCallDesign) with caller "filing".
		next := planFor(t, l, id)
		if next.Action != ActionDispatch || next.Seat != "design" || next.Reason != ReasonRewriteCallDesign || next.RewriteCall == nil || next.RewriteCall.Caller != item.RewriteCallerFiling {
			t.Fatalf("expected filing ReasonRewriteCallDesign on design seat, got %+v", next)
		}
	})

	t.Run("DisableFilingRead skips pre-worker filing read", func(t *testing.T) {
		f, l := generatedFixture(t)
		l.cfg.Policy.Seats["scout"] = "fixture"
		l.cfg.DisableFilingRead = true
		id := fileFixtureRequestWith(t, f, "Update the notes cleanly.\n", "build", item.SingleWorkerWorkflow, []string{"docs/"}, false)

		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Seat != "build" || d.FilingRead || d.Reason == ReasonFilingRead {
			t.Fatalf("DisableFilingRead must skip filing-read and dispatch build directly, got %+v", d)
		}
	})

	t.Run("failed filing read without row retries filing read", func(t *testing.T) {
		f, l := generatedFixture(t)
		installWorkflowDefinition(t, f)
		l.cfg.Policy.Seats["scout"] = "fixture"
		id := fileFixtureRequestWith(t, f, "Update the notes cleanly.\n", "build", item.SingleWorkerWorkflow, []string{"docs/"}, false)

		d := planFor(t, l, id)
		if d.Action != ActionDispatch || !d.FilingRead || d.Reason != ReasonFilingRead {
			t.Fatalf("expected initial filing-read dispatch, got %+v", d)
		}

		// Simulate a failed filing-read run (exit code 3 on quota) that recorded no
		// request_filing_reads row.
		exit3 := 3
		ts := l.cfg.Now().Format(time.RFC3339)
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: id, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: &exit3, StartedAt: ts, FinishedAt: ts}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		next := planFor(t, l, id)
		if !next.FilingRead || next.Seat != item.SeatScout || next.Action != ActionHold || next.Reason != "backend-closed" {
			t.Fatalf("expected filing-read hold on closed backend after exit-3 run with no request_filing_reads row, got %+v", next)
		}

		// Once the backend is open again (or after a non-closing failure), filing-read dispatches again rather than leaking into build.
		f2, l2 := generatedFixture(t)
		installWorkflowDefinition(t, f2)
		l2.cfg.Policy.Seats["scout"] = "fixture"
		id2 := fileFixtureRequestWith(t, f2, "Update the notes cleanly.\n", "build", item.SingleWorkerWorkflow, []string{"docs/"}, false)
		d2 := planFor(t, l2, id2)
		if d2.Action != ActionDispatch || !d2.FilingRead {
			t.Fatalf("expected initial filing-read dispatch, got %+v", d2)
		}
		exit0 := 0
		rec2 := run.Record{RunID: d2.RunRequest.RunID, ItemID: id2, LaneID: d2.LaneID, Backend: d2.RunRequest.Backend, State: run.StateExited, ExitCode: &exit0, StartedAt: ts, FinishedAt: ts}
		fixtureWrite(t, f2, func(tx *store.Tx) error { return applyTerminal(tx, rec2) })

		next2 := planFor(t, l2, id2)
		if next2.Action != ActionDispatch || next2.Seat != item.SeatScout || !next2.FilingRead || next2.Reason != ReasonFilingRead {
			t.Fatalf("expected filing-read retry after failed run with no request_filing_reads row, got %+v", next2)
		}
	})
}

func TestCancelStaleEditedRunAndRedispatchCleanly(t *testing.T) {
	f, l, itemID := splitFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Ensure the item is a filed request with initial words and criteria.
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	var reqID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Initial filed request wording."),
			Title:       "Initial request",
			Criteria:    []string{"initial criterion"},
			Destination: item.Destination{To: "last"},
			At:          t0,
		})
		if err != nil {
			return err
		}
		reqID = env.ID
		return nil
	})
	_ = itemID

	firstStarted := make(chan struct{})
	firstCanceled := make(chan struct{})
	var runCount int
	l.cfg.Steps = &amendmentTestSteps{
		Steps: l.cfg.Steps,
		runFn: func(runCtx context.Context, req run.Request) (run.Record, string, error) {
			runCount++
			if runCount == 1 {
				close(firstStarted)
				<-runCtx.Done()
				close(firstCanceled)
				return run.Record{RunID: req.RunID, State: run.StateInterrupted}, "", runCtx.Err()
			}
			return run.Record{RunID: req.RunID, State: run.StateExited, ExitCode: intPtr(0)}, "RESULT: done\n", nil
		},
	}

	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	l.cfg.Policy.Seats["build"] = "designer"
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}

	mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		t.Fatal(err)
	}
	p1 := decisionFor(t, l, reqID)
	d1 := p1.decision
	if d1.Action != ActionDispatch || d1.RunRequest == nil {
		t.Fatalf("expected initial dispatch, got %+v", d1)
	}
	if ok, _, err := l.applyPlan(ctx, p1, mainSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan 1 failed: ok=%v err=%v", ok, err)
	}
	var res LoopResult
	staged1, err := l.stageDispatches(ctx, []Decision{d1}, mainSHA, &res)
	if err != nil || len(staged1) != 1 {
		t.Fatalf("stageDispatches 1 failed: len=%d err=%v", len(staged1), err)
	}
	l.launchRun(ctx, staged1[0], l.cfg.Now(), nil, &res)

	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first run to start")
	}

	// Metadata-only edit (title) does NOT bump edit_revision -> must NOT cancel active run.
	newTitle := "Renamed title only"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID: reqID,
			By:     "operator",
			Reason: "metadata-only edit",
			Title:  &newTitle,
			At:     t0.Add(time.Minute),
		})
		return err
	})
	if err := l.cancelStaleEditedRuns(ctx); err != nil {
		t.Fatalf("cancelStaleEditedRuns after metadata edit: %v", err)
	}
	select {
	case <-firstCanceled:
		t.Fatal("metadata-only edit must not cancel active run")
	default:
	}

	// Wording + criteria edit bumps edit_revision -> must cancel active run cleanly without fault.
	newWords := "Updated filed request wording for re-dispatch."
	newCriteria := []string{"updated criterion text"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:       reqID,
			By:           "operator",
			Reason:       "clarify scope",
			RequestWords: &newWords,
			Criteria:     &newCriteria,
			At:           t0.Add(2 * time.Minute),
		})
		return err
	})
	if err := l.cancelStaleEditedRuns(ctx); err != nil {
		t.Fatalf("cancelStaleEditedRuns after wording edit: %v", err)
	}
	select {
	case <-firstCanceled:
	case <-ctx.Done():
		t.Fatal("timed out waiting for active run cancellation on wording edit")
	}

	// Drain the canceled completion without worker fault.
	if stop, err := l.drainCompletions(ctx, &res); err != nil || stop != "" {
		t.Fatalf("drainCompletions after cancel: stop=%q err=%v", stop, err)
	}
	if res.Rejected != 0 {
		t.Fatalf("expected Rejected == 0 after edit cancel, got %d", res.Rejected)
	}
	_ = l.readStore(ctx, func(r *store.Reader) error {
		var cnt int
		_ = r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.refusal' AND object_id=?`, d1.RunRequest.RunID).Scan(&cnt)
		if cnt != 0 {
			t.Fatalf("expected 0 drain.refusal events for canceled run, got %d", cnt)
		}
		return nil
	})

	// Re-dispatch cleanly with updated wording and criteria in the new brief.
	p2 := decisionFor(t, l, reqID)
	d2 := p2.decision
	if d2.Action != ActionDispatch || d2.RunRequest == nil {
		t.Fatalf("expected re-dispatch after edit cancel, got %+v", d2)
	}
	if ok, _, err := l.applyPlan(ctx, p2, mainSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan 2 failed: ok=%v err=%v", ok, err)
	}
	staged2, err := l.stageDispatches(ctx, []Decision{d2}, mainSHA, &res)
	if err != nil || len(staged2) != 1 {
		t.Fatalf("stageDispatches 2 failed: len=%d err=%v", len(staged2), err)
	}
	if staged2[0].EditRevision != 1 {
		t.Fatalf("expected staged2[0].EditRevision = 1, got %d", staged2[0].EditRevision)
	}
	l.launchRun(ctx, staged2[0], l.cfg.Now(), nil, &res)
	if stop, err := l.drainCompletions(ctx, &res); err != nil || stop != "" {
		t.Fatalf("drainCompletions 2: stop=%q err=%v", stop, err)
	}
	rawSecondBrief, err := os.ReadFile(filepath.Join(f.laneRoot, d2.LaneID, BriefFile))
	if err != nil {
		t.Fatalf("read second brief: %v", err)
	}
	secondBrief := string(rawSecondBrief)
	if !strings.Contains(secondBrief, newWords) || !strings.Contains(secondBrief, "updated criterion text") {
		t.Fatalf("expected re-dispatched brief to contain updated words and criteria, got:\n%s", secondBrief)
	}
}

func TestJudgeCandidatePassesEditRevisionAndRejudgesOnEditStale(t *testing.T) {
	_, l, itemID := splitFixture(t)
	ctx := context.Background()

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
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	base, head := commitTestFiles(t, l.lanePath("lane-1"), 1, 1, "judge-edit-stale")
	tree, err := l.revParse(ctx, l.lanePath("lane-1"), head+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}

	readCriteria := func() (map[string]string, map[string]string) {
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
		return hashes, classes
	}

	var seenEvalRuns int
	l.cfg.Steps = &amendmentTestSteps{
		Steps: l.cfg.Steps,
		runFn: func(ctx context.Context, req run.Request) (run.Record, string, error) {
			seenEvalRuns++
			hashes, classes := readCriteria()
			dir := RunDir(l.cfg.Root, req.RunID)
			_ = os.MkdirAll(dir, 0o755)
			verdicts := make([]map[string]any, 0, len(hashes))
			for cid, h := range hashes {
				verdicts = append(verdicts, map[string]any{
					"criterion_id":   cid,
					"criterion_hash": h,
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
					newWords := "Edited wording mid-judgment."
					_ = s2.WriteTx(ctx, func(tx *store.Tx) error {
						_, err := item.EditItem(ctx, tx, item.EditItemInput{
							ItemID:       itemID,
							By:           "operator",
							Reason:       "mid-judgment edit",
							RequestWords: &newWords,
							At:           time.Date(2026, 12, 3, 10, 5, 0, 0, time.UTC),
						})
						return err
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
		t.Fatalf("judgeCandidate failed: ok=%v err=%v seenEvalRuns=%d", ok, err, seenEvalRuns)
	}
	if seenEvalRuns != 2 {
		t.Fatalf("expected 2 verifier runs (1 edit-stale at rev 0, 1 fresh at rev 1), got %d", seenEvalRuns)
	}
	if cand.Judge == nil || cand.Judge.Options.EditRevision != 1 {
		t.Fatalf("expected final JudgeOptions.EditRevision = 1, got %+v", cand.Judge)
	}
}

func TestFilingReadPreservesNodeIDAndStagesReadOnly(t *testing.T) {
	ctx := context.Background()

	t.Run("classify-wrapped request keeps Workflow nil and NodeID filing-read", func(t *testing.T) {
		f, l := generatedFixture(t)
		installWorkflowDefinition(t, f)
		l.cfg.Policy.Seats["scout"] = "fixture"
		l.cfg.Policy.Seats["classify"] = "fixture"
		l.cfg.Policy.ReadOnlySeats = []string{"scout", "classify", "verify", "review", "test-run"}
		id := fileFixtureRequestWith(t, f, "Update the notes cleanly.\n", "build", item.SingleWorkerWorkflow, []string{"docs/"}, false)

		d := planFor(t, l, id)
		if d.Action != ActionDispatch || !d.FilingRead || d.Workflow != nil || d.RunRequest == nil || d.RunRequest.NodeID != ReasonFilingRead {
			t.Fatalf("expected filing-read dispatch with Workflow=nil and NodeID=%q, got workflow=%v req=%+v", ReasonFilingRead, d.Workflow, d.RunRequest)
		}

		stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		spec := StageSpec{
			ItemID: id, RunID: d.RunRequest.RunID, LaneID: d.LaneID,
			Backend: d.RunRequest.Backend, WorkingDir: WorktreeDir,
			BaseSHA: runGit(t, f.root, "rev-parse", TrunkRef), FilingRead: true,
		}
		if err := stager.Stage(ctx, spec); err != nil {
			t.Fatal(err)
		}
		accessBytes, err := os.ReadFile(filepath.Join(f.laneRoot, d.LaneID, AccessFile))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(accessBytes)) != run.AccessReadOnly {
			t.Fatalf("staged access for filing-read = %q, want %q", strings.TrimSpace(string(accessBytes)), run.AccessReadOnly)
		}
	})

	t.Run("split-call-design stages read_only access", func(t *testing.T) {
		f, _ := generatedFixture(t)
		id := fileFixtureRequestWith(t, f, "Oversized request.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)
		sc := item.SplitCall{CallID: 1, Caller: item.SplitCallerVerifier, RunID: "run-v-1"}
		stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
		spec := StageSpec{
			ItemID: id, RunID: "run-split-design-1", LaneID: id,
			Backend: "fixture", WorkingDir: WorktreeDir,
			BaseSHA: runGit(t, f.root, "rev-parse", TrunkRef), SplitCall: &sc,
		}
		if err := stager.Stage(ctx, spec); err != nil {
			t.Fatal(err)
		}
		accessBytes, err := os.ReadFile(filepath.Join(f.laneRoot, id, AccessFile))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(accessBytes)) != run.AccessReadOnly {
			t.Fatalf("staged access for split-call-design = %q, want %q", strings.TrimSpace(string(accessBytes)), run.AccessReadOnly)
		}
	})

	t.Run("split part skips filing-read", func(t *testing.T) {
		f, l := generatedFixture(t)
		l.cfg.Policy.Seats["scout"] = "fixture"
		parentID := fileFixtureRequestWith(t, f, "Parent request.\n", "build", item.SingleWorkerWorkflow, []string{"docs/notes.md"}, false)
		reqTrue := true
		stmt := item.SplitStatement{
			Parts: []item.SplitPart{
				{Label: "a", Title: "Part A", Share: "Update a", Leaves: map[string]string{"b": "Update b"}, Required: &reqTrue},
				{Label: "b", Title: "Part B", Share: "Update b", Leaves: map[string]string{"a": "Update a"}, Required: &reqTrue},
			},
			Coverage: map[string][]item.SplitCoverage{},
		}
		var parts map[string]string
		fixtureWrite(t, f, func(tx *store.Tx) error {
			var err error
			parts, err = item.FileSplit(ctx, tx, parentID, stmt, l.cfg.Now())
			return err
		})
		d := planFor(t, l, parts["a"])
		if d.Action != ActionDispatch || d.FilingRead || d.Reason == ReasonFilingRead {
			t.Fatalf("split part must skip filing-read, got %+v", d)
		}
	})
}

func TestRewriteCallRoutingByFlawAndScope(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		flaws     []string
		evidence  string
		designDoc string
		allowed   []string
		noPlan    bool
		wantSeat  string
	}{
		{name: "F3-to-plan", flaws: []string{"F3"}, evidence: "symbol renamed", wantSeat: "plan"},
		{name: "F6-to-plan", flaws: []string{"F6"}, evidence: "compound criterion", wantSeat: "plan"},
		{name: "F7-to-plan", flaws: []string{"F7"}, evidence: "mentions denied .tillr path", wantSeat: "plan"},
		{name: "F3-F6-F7-fallback-to-build", flaws: []string{"F3", "F6"}, evidence: "mechanical wording", noPlan: true, wantSeat: "build"},
		{name: "F1-to-design", flaws: []string{"F1"}, evidence: "other seat work", wantSeat: "design"},
		{name: "F2-to-design", flaws: []string{"F2"}, evidence: "fact not in tree", wantSeat: "design"},
		{name: "F3-with-design-doc-to-design", flaws: []string{"F3"}, evidence: "statement mismatch", designDoc: "docs/design/example.md", wantSeat: "design"},
		{name: "F7-with-docs-design-path-to-design", flaws: []string{"F7"}, evidence: "touches docs/design/plan.md", allowed: []string{"docs/design/plan.md"}, wantSeat: "design"},
		{name: "F7-architectural-conflict-to-design", flaws: []string{"F7"}, evidence: "architectural conflict with D-1", wantSeat: "design"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, l := generatedFixture(t)
			if tc.noPlan {
				delete(l.cfg.Policy.Seats, "plan")
			} else {
				l.cfg.Policy.Seats["plan"] = "planner"
				l.cfg.Policy.Backends["planner"] = Backend{Adapter: "fixture"}
			}
			itemID := fileFixtureRequestWith(t, f, "Update handler.\n", "build", item.SingleWorkerWorkflow, []string{"tools/"}, false)
			recordTestRewriteCall(t, l, itemID, item.RewriteCallerFiling, tc.flaws, tc.evidence)
			lanes := []string{"lane-1"}
			p := &planner{
				Policy:   l.cfg.Policy,
				Tick:     Pass{AvailableLanes: &lanes},
				Held:     map[string]bool{},
				Assigned: map[string]bool{},
			}
			row := itemRow{
				ItemID:    itemID,
				DesignDoc: tc.designDoc,
				Allowed:   tc.allowed,
			}
			rc := item.RewriteCall{
				CallID:   "rc-1",
				ItemID:   itemID,
				Caller:   item.RewriteCallerFiling,
				Flaws:    tc.flaws,
				Evidence: tc.evidence,
				Status:   item.RewriteStatusPending,
			}
			d := rewriteCallDecision(p, row, rc, nil)
			if d.Action != ActionDispatch || d.Seat != tc.wantSeat || d.Reason != ReasonRewriteCallDesign {
				t.Fatalf("got Action=%s Seat=%s Reason=%s, want Dispatch/%s/%s", d.Action, d.Seat, d.Reason, tc.wantSeat, ReasonRewriteCallDesign)
			}
		})
	}
}

func TestEditItemMidRunDirtyWorktreeRecoversWithoutLaneHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	f, l, itemID := splitFixture(t)
	t0 := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
	l.cfg.Now = func() time.Time { return t0 }

	var reqID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, itemID); err != nil {
			return err
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Initial filed request wording."),
			Title:       "Initial request",
			Criteria:    []string{"initial criterion"},
			Workflow:    "work-then-judge@v1",
			Destination: item.Destination{To: "last"},
			At:          t0,
		})
		if err != nil {
			return err
		}
		reqID = env.ID
		return nil
	})

	firstStarted := make(chan struct{})
	firstCanceled := make(chan struct{})
	var runCount int
	var secondSawDirty bool
	l.cfg.Steps = &amendmentTestSteps{
		Steps: l.cfg.Steps,
		runFn: func(runCtx context.Context, req run.Request) (run.Record, string, error) {
			runCount++
			wt := filepath.Join(f.laneRoot, req.LaneID, WorktreeDir)
			if runCount == 1 {
				writeForkFile(t, filepath.Join(wt, "dirty-from-run1.txt"), "uncommitted mid-run edit\n")
				close(firstStarted)
				<-runCtx.Done()
				close(firstCanceled)
				return run.Record{RunID: req.RunID, State: run.StateExited, ExitCode: intPtr(-1), EndCause: run.EndSignal}, "", runCtx.Err()
			}
			if _, err := os.Stat(filepath.Join(wt, "dirty-from-run1.txt")); err == nil {
				secondSawDirty = true
			}
			return run.Record{RunID: req.RunID, State: run.StateExited, ExitCode: intPtr(0)}, "RESULT: done\n", nil
		},
	}

	l.cfg.Policy = splitTestDesignPolicy(t, "designer")
	l.cfg.Policy.Seats["build"] = "designer"
	l.cfg.Policy.Seats["review"] = "designer"
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}

	mainSHA, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		t.Fatal(err)
	}
	p1 := decisionFor(t, l, reqID)
	d1 := p1.decision
	if d1.Action != ActionDispatch || d1.RunRequest == nil {
		t.Fatalf("expected initial dispatch, got %+v", d1)
	}
	if ok, _, err := l.applyPlan(ctx, p1, mainSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan 1 failed: ok=%v err=%v", ok, err)
	}
	var res LoopResult
	staged1, err := l.stageDispatches(ctx, []Decision{d1}, mainSHA, &res)
	if err != nil || len(staged1) != 1 {
		t.Fatalf("stageDispatches 1 failed: len=%d err=%v", len(staged1), err)
	}
	l.launchRun(ctx, staged1[0], l.cfg.Now(), nil, &res)

	select {
	case <-firstStarted:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first run to start")
	}

	newWords := "Updated filed request wording after mid-run edit."
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.EditItem(ctx, tx, item.EditItemInput{
			ItemID:       reqID,
			By:           "operator",
			Reason:       "clarify scope",
			RequestWords: &newWords,
			At:           t0.Add(time.Minute),
		})
		return err
	})
	if err := l.cancelStaleEditedRuns(ctx); err != nil {
		t.Fatalf("cancelStaleEditedRuns: %v", err)
	}
	select {
	case <-firstCanceled:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first run cancellation")
	}
	if stop, err := l.drainCompletions(ctx, &res); err != nil || stop != "" {
		t.Fatalf("drainCompletions after cancel: stop=%q err=%v", stop, err)
	}

	// Next dispatch must recover the dirty idle worktree instead of wedging on
	// lane-holds-uncommitted-work / no-lane.
	p2 := decisionFor(t, l, reqID)
	d2 := p2.decision
	if d2.Action != ActionDispatch || d2.RunRequest == nil {
		t.Fatalf("expected re-dispatch after edit cancel, got %+v", d2)
	}
	if ok, _, err := l.applyPlan(ctx, p2, mainSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan 2 failed: ok=%v err=%v", ok, err)
	}
	staged2, err := l.stageDispatches(ctx, []Decision{d2}, mainSHA, &res)
	if err != nil || len(staged2) != 1 {
		t.Fatalf("stageDispatches 2 failed (wedged on dirty worktree?): len=%d err=%v", len(staged2), err)
	}
	if cond := l.laneConditions[d2.LaneID]; cond != nil && cond.out {
		t.Fatalf("lane %s taken out of rotation: %+v", d2.LaneID, cond)
	}
	l.launchRun(ctx, staged2[0], l.cfg.Now(), nil, &res)
	if stop, err := l.drainCompletions(ctx, &res); err != nil || stop != "" {
		t.Fatalf("drainCompletions 2: stop=%q err=%v", stop, err)
	}
	if secondSawDirty {
		t.Fatal("second run saw leftover dirty-from-run1.txt; expected clean worktree")
	}
}

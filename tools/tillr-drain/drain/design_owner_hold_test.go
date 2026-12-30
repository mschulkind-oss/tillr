package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDesignSeatOwnerEscalationTransitionsWaiterToOwner(t *testing.T) {
	cases := []struct {
		name   string
		report string
	}{
		{
			name:   "OBSTACLE owner without doc anchor",
			report: "OBSTACLE: owner\nQUESTION: Should consumer mode enable strict validation by default?\nRESULT: blocked\n",
		},
		{
			name:   "NEXT-ACTOR owner",
			report: "Only the owner can decide the default mode.\nNEXT-ACTOR: owner\nRESULT: blocked\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-a")
			l := f.loop(t, &recordingSteps{}, &itemContentStager{})
			l.cfg.Policy = &Policy{
				Seats:    map[string]string{"build": "fixture", "design": "fixture"},
				Backends: map[string]Backend{"fixture": {Adapter: "fixture"}},
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET seat='design', body_ref='docs/design/item-a.md#spec' WHERE item_id='item-a'`)
				return err
			})

			d := Decision{
				ItemID:     "item-a",
				Seat:       "design",
				RunRequest: &run.Request{RunID: "run-item-a-a1", ItemID: "item-a", Backend: "fixture"},
			}
			if err := l.reportedBlock(context.Background(), d, tc.report); err != nil {
				t.Fatalf("reportedBlock: %v", err)
			}

			c, ok := conflictOf(t, f, "item-a")
			if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
				t.Fatalf("conflict = %+v (ok=%v), want status=whale waiting_on=whale", c, ok)
			}
			var waiting *item.WaitingOn
			fixtureRead(t, f, func(r *store.Reader) error {
				var err error
				waiting, _, err = item.ReadWaitingOn(r, "item-a")
				return err
			})
			if waiting == nil || waiting.Waiter != "whale" {
				t.Fatalf("items.waiting_on = %+v, want waiter=whale", waiting)
			}

			plans := mustPlan(t, l)
			if len(plans) != 1 || plans[0].decision.Action != ActionHold || plans[0].decision.Reason != ReasonSettleFailed {
				t.Fatalf("plans = %+v, want single ActionHold/%s (must not re-dispatch design)", plans, ReasonSettleFailed)
			}
		})
	}
}

func TestRetriedConflictRunOwnerEscalationTransitionsWaiterToOwner(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Policy = &Policy{
		Seats:    map[string]string{"build": "fixture", "design": "fixture"},
		Backends: map[string]Backend{"fixture": {Adapter: "fixture"}},
	}
	ctx := context.Background()
	at := l.cfg.Now().UTC()

	// Seed a prior worker conflict-run-* and a failed/owner design run, then retry it via AuthorizeDesignRetry.
	priorConflict := item.Conflict{
		ConflictID:      "conflict-run-item-a-a1",
		ItemID:          "item-a",
		RunID:           "run-item-a-a1",
		DesignRunID:     "run-item-a-a2",
		BodyRef:         "docs/design/item-a.md#spec",
		Text:            "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: needs ruling\n",
		Status:          "owner",
		WaitingOn:       "owner",
		BlockedCriteria: []string{"c1"},
	}
	designRec := run.Record{
		RunID:      "run-item-a-a2",
		ItemID:     "item-a",
		LaneID:     "item-a",
		Backend:    "fixture",
		State:      run.StateExited,
		ExitCode:   countPtr(0),
		StartedAt:  at.Format(time.RFC3339),
		FinishedAt: at.Format(time.RFC3339),
		EndCause:   run.EndNormalExit,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := item.RecordConflict(tx, priorConflict, at); err != nil {
			return err
		}
		if err := applyTerminal(tx, designRec); err != nil {
			return err
		}
		req := runhistory.RetryRequest{
			ItemID:    "item-a",
			RunID:     "run-item-a-a2",
			By:        "operator",
			Why:       "retry design run",
			StorePath: f.storePath,
		}
		if _, err := desk.AuthorizeDesignRetry(ctx, tx, req, at.Add(time.Second), refuseTerminalItem, nil, ""); err != nil {
			return err
		}
		return nil
	})

	// Confirm retry reset waiting_on.waiter to "design".
	var waitingAfterRetry *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		waitingAfterRetry, _, err = item.ReadWaitingOn(r, "item-a")
		return err
	})
	if waitingAfterRetry == nil || waitingAfterRetry.Waiter != "design" {
		t.Fatalf("after retry waiting_on = %+v, want waiter=design", waitingAfterRetry)
	}

	// Dispatch and settle the retried design run with OBSTACLE: owner + NEXT-ACTOR: owner.
	plans := mustPlan(t, l)
	if len(plans) != 1 || plans[0].decision.Action != ActionDispatch || plans[0].decision.Seat != "design" || plans[0].decision.BlockConflict == nil {
		t.Fatalf("plans after retry = %+v, want design dispatch with BlockConflict", plans)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	d := plans[0].decision
	_, work, err := l.applyPlan(ctx, plans[0], base, at.Add(2*time.Second))
	if err != nil {
		t.Fatalf("applyPlan: %v", err)
	}
	d = work.Decision
	retriedRec := run.Record{
		RunID:      d.RunRequest.RunID,
		ItemID:     "item-a",
		LaneID:     d.LaneID,
		Backend:    d.RunRequest.Backend,
		State:      run.StateExited,
		ExitCode:   countPtr(0),
		StartedAt:  at.Add(2 * time.Second).Format(time.RFC3339),
		FinishedAt: at.Add(3 * time.Second).Format(time.RFC3339),
		EndCause:   run.EndNormalExit,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, retriedRec) })

	report := "OBSTACLE: owner\nQUESTION: Which default mode should be used?\nNEXT-ACTOR: owner\nRESULT: blocked\n"
	_ = l.settle(ctx, d, retriedRec, report, base, "tick", at.Add(3*time.Second), &LoopResult{}, &PassTiming{}, nil, false)
	if err := l.markExamined(ctx, d); err != nil {
		t.Fatalf("markExamined: %v", err)
	}

	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("conflict after retried design run = %+v (ok=%v), want status=whale waiting_on=whale", c, ok)
	}
	var waitingFinal *item.WaitingOn
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		waitingFinal, _, err = item.ReadWaitingOn(r, "item-a")
		return err
	})
	if waitingFinal == nil || waitingFinal.Waiter != "whale" {
		t.Fatalf("final items.waiting_on = %+v, want waiter=whale", waitingFinal)
	}

	nextPlans := mustPlan(t, l)
	if len(nextPlans) != 1 || nextPlans[0].decision.Action != ActionHold || nextPlans[0].decision.Reason != ReasonSettleFailed {
		t.Fatalf("next plans = %+v, want ActionHold/%s", nextPlans, ReasonSettleFailed)
	}
}

func TestOwnerQuestionCommitAllowsFencedDesignDocsWithoutDocumentPaths(t *testing.T) {
	setup := func(t *testing.T) (refusalLoopFixture, *Loop, string) {
		t.Helper()
		f, l, _ := earlyQuestionFixture(t, "briefs/item-a.md#spec")
		if err := os.MkdirAll(filepath.Join(f.root, "briefs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "briefs/item-a.md"), "# Item A\n\n### Spec\n\n<!-- tillr: item id=\"item-a\" paths=\"tools/item-a/\" -->\n- **c1:** initial criterion\n")
		writeForkFile(t, filepath.Join(f.root, "docs/design/item-a.md"), "# Item A Design\n\nInitial design.\n")
		writeForkFile(t, filepath.Join(f.root, "docs/design/item-a-plan.md"), "# Item A Plan\n\nInitial plan.\n")
		runGit(t, f.root, "add", "briefs/item-a.md", "docs/design/item-a.md", "docs/design/item-a-plan.md")
		runGit(t, f.root, "commit", "-qm", "docs: add brief, design, and plan")
		base := runGit(t, f.root, "rev-parse", TrunkRef)

		// Install a consumer-repo definition without docs/**/*.md in document_paths.
		leanDef, err := definition.GitLean()
		if err != nil {
			t.Fatal(err)
		}
		leanDef.DocumentPaths = []string{"briefs/*.md"}
		defBytes, err := json.Marshal(leanDef)
		if err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := definition.SetTx(context.Background(), tx, defBytes); err != nil {
				return err
			}
			_, err := tx.Exec(`UPDATE items SET design_doc='docs/design/item-a.md' WHERE item_id='item-a'`)
			return err
		})
		return f, l, base
	}

	t.Run("non-workflow loop settle accepts fenced design and plan docs", func(t *testing.T) {
		f, l, base := setup(t)
		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)
		wt := l.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A Design\n\n<!-- vantage: question id=\"OQ-1\" -->\n**OQ-1:** Which mode?\n")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a-plan.md"), "# Item A Plan\n\nUpdated plan for OQ-1.\n")
		runGit(t, wt, "add", "docs/design/item-a.md", "docs/design/item-a-plan.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-1 in fenced design and plan docs")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{
			RunID:      d.RunRequest.RunID,
			ItemID:     d.ItemID,
			LaneID:     d.LaneID,
			Backend:    d.RunRequest.Backend,
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  l.cfg.Now().Format(time.RFC3339),
			FinishedAt: l.cfg.Now().Format(time.RFC3339),
			EndCause:   run.EndNormalExit,
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		_ = l.settle(context.Background(), d, rec, "See OQ-1.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &res, &PassTiming{}, nil, false)
		if res.RefusedSteps[RefusalFence] != 0 {
			t.Fatalf("unexpected RefusalFence for fenced docs/design/*.md commit: %+v", res.RefusedSteps)
		}
		if steps.lands != 1 {
			t.Fatalf("lands = %d, want 1", steps.lands)
		}
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.Status != "question" || c.WaitingOn != "owner" || c.QuestionRef != "docs/design/item-a.md#OQ-1" {
			t.Fatalf("conflict = %+v (ok=%v), want status=question waiting_on=owner question_ref=docs/design/item-a.md#OQ-1", c, ok)
		}
	})

	t.Run("workflow settleWorkflowOwnerQuestion accepts fenced design doc", func(t *testing.T) {
		f, l, base := setup(t)
		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)
		d.Workflow = &Workflow{
			Name:   "conflict-answer",
			Stages: []WorkflowStage{{ID: "answer", Kind: "agent", Seat: "design", Access: "write"}},
		}
		d.NodeIndex = 0
		d.NodeBaseSHA = base
		wt := l.laneTarget("item-a")
		writeForkFile(t, filepath.Join(wt, "docs/design/item-a.md"), "# Item A Design\n\n<!-- vantage: question id=\"OQ-2\" -->\n**OQ-2:** Which option?\n")
		runGit(t, wt, "add", "docs/design/item-a.md")
		runGit(t, wt, "commit", "-qm", "docs: ask OQ-2 in fenced design doc")
		head := runGit(t, wt, "rev-parse", "HEAD")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{
			RunID:      d.RunRequest.RunID,
			ItemID:     d.ItemID,
			LaneID:     d.LaneID,
			Backend:    d.RunRequest.Backend,
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  l.cfg.Now().Format(time.RFC3339),
			FinishedAt: l.cfg.Now().Format(time.RFC3339),
			EndCause:   run.EndNormalExit,
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		handled, err := l.settleWorkflowOwnerQuestion(context.Background(), d, rec, wt, base, base, head, "See OQ-2.\nNEXT-ACTOR: owner\nRESULT: blocked\n", &res)
		if !handled || err != nil {
			t.Fatalf("settleWorkflowOwnerQuestion = (%v, %v), want (true, nil)", handled, err)
		}
		if res.RefusedSteps[RefusalFence] != 0 {
			t.Fatalf("unexpected RefusalFence: %+v", res.RefusedSteps)
		}
		if steps.lands != 1 {
			t.Fatalf("lands = %d, want 1", steps.lands)
		}
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.Status != "question" || c.WaitingOn != "owner" || c.QuestionRef != "docs/design/item-a.md#OQ-2" {
			t.Fatalf("conflict = %+v (ok=%v), want status=question waiting_on=owner question_ref=docs/design/item-a.md#OQ-2", c, ok)
		}
	})

	t.Run("unfenced non-document path is still refused as RefusalFence", func(t *testing.T) {
		f, l, base := setup(t)
		stageAndPinBuildConflict(t, f, l, base)
		d, _ := stageConflictDesign(t, l, base)
		wt := l.laneTarget("item-a")
		if err := os.MkdirAll(filepath.Join(wt, "tools"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(wt, "tools/outside.go"), "package tools\n")
		runGit(t, wt, "add", "tools/outside.go")
		runGit(t, wt, "commit", "-qm", "chore: touch unfenced file")

		steps := &earlyQuestionSteps{t: t, f: f, l: l}
		l.cfg.Steps = steps
		rec := run.Record{
			RunID:      d.RunRequest.RunID,
			ItemID:     d.ItemID,
			LaneID:     d.LaneID,
			Backend:    d.RunRequest.Backend,
			State:      run.StateExited,
			ExitCode:   countPtr(0),
			StartedAt:  l.cfg.Now().Format(time.RFC3339),
			FinishedAt: l.cfg.Now().Format(time.RFC3339),
			EndCause:   run.EndNormalExit,
		}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

		var res LoopResult
		_ = l.settle(context.Background(), d, rec, "See outside.\nNEXT-ACTOR: owner\nRESULT: blocked\n", base, "tick", l.cfg.Now(), &res, &PassTiming{}, nil, false)
		if res.RefusedSteps[RefusalFence] != 1 {
			t.Fatalf("RefusedSteps = %+v, want RefusalFence=1", res.RefusedSteps)
		}
	})
}

func TestPilotOwner(t *testing.T) {
	for _, mode := range []string{"blocking", "batched", "publication failure", "delivery failure"} {
		t.Run(mode, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			c := item.Conflict{ItemID: "item-a", ConflictID: "conflict-a", RunID: "run-a", Text: "Owner question", Status: "question", WaitingOn: "owner", QuestionRef: "design.md#OQ-A", QuestionRunID: "run-a", QuestionHead: "head"}
			if mode == "publication failure" {
				c.QuestionHead = ""
			}
			fixtureWrite(t, f, func(tx *store.Tx) error { return publishRecoveryOwnerQuestion(tx, c, mode != "batched", l.cfg.Now()) })
			if mode == "delivery failure" {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE owner_notification_obligations SET attempts=2,last_error='write failed'`)
					return err
				})
			}
			for i := 0; i < 2; i++ {
				if err := l.reconcileRecoveryEpisodes(t.Context(), l.cfg.Now()); err != nil {
					t.Fatal(err)
				}
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var state, outcome string
				var retries int
				var seq int64
				err := r.QueryRow(`SELECT n.state,e.outcome,n.reconcile_retries,n.event_seq FROM owner_notification_obligations n JOIN recovery_episodes e USING(episode_id)`).Scan(&state, &outcome, &retries, &seq)
				if err != nil {
					return err
				}
				switch mode {
				case "batched":
					if state != "batched" || seq != 0 {
						t.Fatalf("state=%s seq=%d", state, seq)
					}
				case "blocking":
					if state != "pending" || seq == 0 {
						t.Fatalf("state=%s seq=%d", state, seq)
					}
				case "publication failure", "delivery failure":
					want := "owner-publication-failed"
					if mode == "delivery failure" {
						want = "owner-delivery-failed"
					}
					if state != "failed" || outcome != want || retries != 1 {
						t.Fatalf("state=%s outcome=%s retries=%d", state, outcome, retries)
					}
				}
				return nil
			})
			if mode == "batched" {
				if got, ok := conflictOf(t, f, c.ItemID); ok {
					t.Fatalf("batched question changed dispatch conflict: %+v", got)
				}
			}
			if mode == "publication failure" || mode == "delivery failure" {
				fixtureRead(t, f, func(r *store.Reader) error {
					var alerts int
					if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.invariant-alert' AND object_id LIKE 'owner-delivery:%'`).Scan(&alerts); err != nil {
						return err
					}
					if alerts != 1 {
						t.Fatalf("mechanic alerts=%d, want 1", alerts)
					}
					return nil
				})
				if got := planDecisionFor(t, l, c.ItemID); got.Action != ActionHold {
					t.Fatalf("owner failure lost dispatch protection: %+v", got)
				}
			}
			if mode == "delivery failure" {
				if got, ok := conflictOf(t, f, c.ItemID); !ok || got.Status != "question" {
					t.Fatalf("published question lost: %+v", got)
				}
			}
			if mode == "blocking" {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					stale := c
					stale.QuestionRef = "design.md#OQ-STALE"
					ok, err := consumeRecoveryOwnerAnswer(tx, stale, "answer", l.cfg.Now())
					if err != nil {
						return err
					}
					if ok {
						t.Fatal("stale answer accepted")
					}
					ok, err = consumeRecoveryOwnerAnswer(tx, c, "answer", l.cfg.Now())
					if err != nil {
						return err
					}
					if !ok {
						t.Fatal("same episode answer rejected")
					}
					ok, err = consumeRecoveryOwnerAnswer(tx, c, "answer", l.cfg.Now())
					if err == nil && ok {
						t.Fatal("duplicate answer accepted")
					}
					return err
				})
			}
		})
	}
}

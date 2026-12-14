package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func writeGuardScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readGuardItemFaultReason(t *testing.T, f refusalLoopFixture, itemID string) (string, string, bool) {
	t.Helper()
	var reason, detail string
	var found bool
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`, itemFaultKind, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var fault ItemFault
			if err := json.Unmarshal(raw, &fault); err != nil {
				return err
			}
			reason, detail = fault.Reason, fault.Detail
			found = true
		}
		return rows.Err()
	})
	return reason, detail, found
}

func TestLandRecordMissingHoldsItem(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stdout string
	}{
		{
			name:   "empty stdout",
			stdout: "",
		},
		{
			name:   "missing lock observation",
			stdout: `{"record_version":1,"kind":"land","id":"1","producer":{"system":"tillr","utility":"tillr-land","version":"test"},"created_at":"2026-11-15T00:00:00Z","payload":{"result":"landed"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET body_ref = '' WHERE item_id = 'item-a'`)
				return err
			})
			d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
			runDir := RunDir(f.root, d.RunRequest.RunID)
			if err := os.MkdirAll(runDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(runDir, SessionIDFile), "33b5f2d2-0cd4-4a49-b293-c58f5635561f\n")
			base := l.laneBase(d.LaneID)
			writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")
			target := l.laneTarget(d.LaneID)
			head := runGit(t, target, "rev-parse", "HEAD")

			binDir := t.TempDir()
			okScript := writeGuardScript(t, binDir, "ok.sh", "exit 0\n")
			landScript := writeGuardScript(t, binDir, "land.sh", "printf '%s' '"+tc.stdout+"'\nexit 0\n")
			l.cfg.Steps = &ProcessSteps{
				Root:           f.root,
				LaneRoot:       f.laneRoot,
				Store:          l.cfg.Store,
				GateProgram:    okScript,
				LandProgram:    landScript,
				VerdictProgram: okScript,
				Now:            l.cfg.Now,
			}

			req := *d.RunRequest
			req.Backend = "command"
			c := Candidate{
				ItemID:   "item-a",
				LaneID:   d.LaneID,
				RunID:    d.RunRequest.RunID,
				Worktree: target,
				BaseSHA:  base,
				HeadSHA:  head,
				Request:  &req,
			}
			_, landed, err := l.verify(ctx, &c, &LoopResult{}, nil)
			if !errors.Is(err, errItemFaultHeld) || landed {
				t.Fatalf("verify = (landed=%v, err=%v), want errItemFaultHeld", landed, err)
			}
			reason, detail, ok := readGuardItemFaultReason(t, f, "item-a")
			if !ok || reason != ReasonLandRecordMissing {
				t.Fatalf("item fault = (%q, %q, ok=%v), want %s", reason, detail, ok, ReasonLandRecordMissing)
			}
		})
	}
}

func TestPinLaneEmptyHeadAndUnreadableHeadHoldItem(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")

	pinErr := l.pinLane(ctx, d.LaneID, "item-a", d.RunRequest.RunID, "")
	var rpe *runPinError
	if !errors.As(pinErr, &rpe) {
		t.Fatalf("pinLane empty sha err = %v, want *runPinError", pinErr)
	}

	result := &LoopResult{}
	stop, err := l.takeCompletion(runCompletion{
		id:      d.RunRequest.RunID,
		itemID:  "item-a",
		laneID:  d.LaneID,
		step:    "settle",
		outcome: laneOutcome{err: pinErr},
	}, result)
	if err != nil || stop != "" {
		t.Fatalf("takeCompletion = (%q, %v), want item held without stopping loop", stop, err)
	}
	reason, detail, ok := readGuardItemFaultReason(t, f, "item-a")
	if !ok || reason != ReasonSettleFailed {
		t.Fatalf("item-a fault = (%q, %q, ok=%v), want %s", reason, detail, ok, ReasonSettleFailed)
	}

	// Unreadable lane HEAD also returns error from headOfErr.
	target := l.laneTarget(d.LaneID)
	gitDir := runGit(t, target, "rev-parse", "--git-dir")
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(target, gitDir)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("not-a-ref\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.headOfErr(ctx, d.LaneID); err == nil {
		t.Fatal("headOfErr succeeded on corrupt HEAD, want error")
	}
}

func TestRetireDocumentBlockMissingHoldsDeclaredItemAndAllowsRequest(t *testing.T) {
	ctx := context.Background()

	t.Run("block-declared item holds for design", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET body_ref = 'docs/work.md#item-a' WHERE item_id = 'item-a'`)
			return err
		})
		d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
		target := l.laneTarget(d.LaneID)
		head := runGit(t, target, "rev-parse", "HEAD")

		retired, err := l.retireDocumentBlock(ctx, Candidate{
			ItemID:   "item-a",
			RunID:    d.RunRequest.RunID,
			Worktree: target,
			HeadSHA:  head,
		})
		if !errors.Is(err, errItemFaultHeld) || retired {
			t.Fatalf("retireDocumentBlock = (%v, %v), want (false, errItemFaultHeld)", retired, err)
		}
		var conflicts map[string]item.Conflict
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			conflicts, err = item.ReadConflicts(r)
			return err
		})
		conflict, found := conflicts["item-a"]
		if !found || conflict.WaitingOn != "design" || conflict.Status != "raised" {
			t.Fatalf("conflict = %+v (found=%v), want raised waiting on design", conflict, found)
		}
	})

	t.Run("filed request remains blockless", func(t *testing.T) {
		f, l := passFixture(t, "item-request-abc")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET body_ref = '' WHERE item_id = 'item-request-abc'`)
			return err
		})
		d := stageFinishedCandidateOnLane(t, f, l, "item-request-abc", "lane-1")
		target := l.laneTarget(d.LaneID)
		head := runGit(t, target, "rev-parse", "HEAD")

		retired, err := l.retireDocumentBlock(ctx, Candidate{
			ItemID:   "item-request-abc",
			RunID:    d.RunRequest.RunID,
			Worktree: target,
			HeadSHA:  head,
		})
		if err != nil || retired {
			t.Fatalf("retireDocumentBlock = (%v, %v), want (false, nil)", retired, err)
		}
	})

	t.Run("graduate item without block remains blockless", func(t *testing.T) {
		f, l := passFixture(t, "item-graduate-reference-gate")
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET body_ref = 'docs/reference/gate.md' WHERE item_id = 'item-graduate-reference-gate'`)
			return err
		})
		d := stageFinishedCandidateOnLane(t, f, l, "item-graduate-reference-gate", "lane-1")
		target := l.laneTarget(d.LaneID)
		head := runGit(t, target, "rev-parse", "HEAD")

		retired, err := l.retireDocumentBlock(ctx, Candidate{
			ItemID:   "item-graduate-reference-gate",
			RunID:    d.RunRequest.RunID,
			Worktree: target,
			HeadSHA:  head,
		})
		if err != nil || retired {
			t.Fatalf("retireDocumentBlock = (%v, %v), want (false, nil)", retired, err)
		}
	})
}

func TestGraduateItemWholeFileEditNotRefusedByFence(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-graduate-reference-gate")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	if err := os.MkdirAll(filepath.Join(f.root, "docs", "reference"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "reference", "gate.md"), "---\nstage: BUILT\n---\n\n# Gate\n")
	runGit(t, f.root, "add", "docs/reference/gate.md")
	runGit(t, f.root, "commit", "-qm", "base gate doc")
	base := runGit(t, f.root, "rev-parse", "HEAD")

	writeForkFile(t, filepath.Join(f.root, "docs", "reference", "gate.md"), "---\nstage: GRADUATED\n---\n\n# Gate\n")
	runGit(t, f.root, "add", "docs/reference/gate.md")
	runGit(t, f.root, "commit", "-qm", "graduate gate doc")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	changed, err := l.definitionChanged(ctx, Candidate{
		ItemID:   "item-graduate-reference-gate",
		BaseSHA:  base,
		HeadSHA:  head,
		Worktree: f.root,
	}, "docs/reference/gate.md")
	if err != nil {
		t.Fatalf("definitionChanged: %v", err)
	}
	if changed {
		t.Fatalf("definitionChanged = true, want false for mirrored graduate item editing its whole-file body_ref")
	}
}

func TestStagePinnedCandidateReturnsRevParseHeadError(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	target := l.laneTarget(d.LaneID)
	base := l.laneBase(d.LaneID)
	head := runGit(t, target, "rev-parse", "HEAD")
	if err := l.pinLane(ctx, d.LaneID, "item-a", d.RunRequest.RunID, head); err != nil {
		t.Fatal(err)
	}

	gitDir := runGit(t, target, "rev-parse", "--git-dir")
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(target, gitDir)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/nonexistent\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	work := &pendingWork{
		Candidate: &Candidate{
			ItemID:   "item-a",
			LaneID:   d.LaneID,
			RunID:    d.RunRequest.RunID,
			Worktree: target,
			BaseSHA:  base,
			HeadSHA:  head,
		},
		HeldFence:  "candidate.txt\n",
		NeedsStage: true,
	}
	err := l.stagePinnedCandidate(ctx, work)
	if err == nil {
		t.Fatal("stagePinnedCandidate succeeded with unreadable HEAD, want error")
	}
	if !strings.Contains(err.Error(), "HEAD") && !strings.Contains(err.Error(), "rev-parse") {
		t.Fatalf("unexpected error: %v", err)
	}
	rawHead, readErr := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if readErr != nil || string(rawHead) != "ref: refs/heads/nonexistent\n" {
		t.Fatalf("stagePinnedCandidate overwrote HEAD (%q, %v)", string(rawHead), readErr)
	}
}

func TestFenceIgnoresUnmergedDesignBranchHeadNotAncestorOfCandidate(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")

	// Add a real item definition block in docs/design/item-a.md on trunk.
	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	docRel := "docs/design/item-a.md"
	writeForkFile(t, filepath.Join(f.root, docRel), "# Item A\n\n### Task\n\n<!-- tillr: item id=\"item-a\" paths=\"candidate.txt\" -->\n- **c1:** initial criterion\n")
	runGit(t, f.root, "add", docRel)
	runGit(t, f.root, "commit", "-qm", "add item-a doc")
	trunkBase := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, trunkBase)

	// Create an unmerged design-branch commit off trunkBase that edits the item-a block,
	// and record it as DesignBranchHeadSHA on item-a's conflict row.
	runGit(t, f.root, "checkout", "-q", "--detach", trunkBase)
	writeForkFile(t, filepath.Join(f.root, docRel), "# Item A\n\n### Task\n\n<!-- tillr: item id=\"item-a\" paths=\"candidate.txt\" -->\n- **c1:** clarified on unmerged design branch\n")
	runGit(t, f.root, "add", docRel)
	runGit(t, f.root, "commit", "-qm", "unmerged design edit")
	designHead := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "-")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = 'item-a'`, docRel+"#task")
		return err
	})
	if err := l.saveBlockConflict(ctx, item.Conflict{
		ConflictID:          "conflict-item-a",
		ItemID:              "item-a",
		RunID:               "run-design-1",
		Status:              "answered",
		WaitingOn:           "build",
		DesignBranchHeadSHA: designHead,
		Text:                "clarified",
	}); err != nil {
		t.Fatal(err)
	}

	// Worker runs on a lane based at trunkBase (where designHead is NOT an ancestor) and
	// touches only candidate.txt, leaving docs/ completely untouched.
	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	target := l.laneTarget(d.LaneID)
	head := runGit(t, target, "rev-parse", "HEAD")

	c := Candidate{
		ItemID:   "item-a",
		LaneID:   d.LaneID,
		RunID:    d.RunRequest.RunID,
		Worktree: target,
		BaseSHA:  base,
		HeadSHA:  head,
		Request:  d.RunRequest,
	}
	res := &LoopResult{}
	stop, landed, err := l.verify(ctx, &c, res, nil)
	if err != nil {
		reason, detail, ok := readGuardItemFaultReason(t, f, "item-a")
		t.Fatalf("verify: %v (fault ok=%v reason=%q detail=%q refusalDetail=%q)", err, ok, reason, detail, c.RefusalDetail)
	}
	if stop != "" || !landed || len(res.RefusedSteps) != 0 {
		t.Fatalf("verify = (stop=%q, landed=%v, refused=%v, detail=%q), want landed without fence refusal", stop, landed, res.RefusedSteps, c.RefusalDetail)
	}
}

func TestFenceUsesDesignBranchHeadAncestorOfCandidate(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")

	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	docRel := "docs/design/item-a.md"
	writeForkFile(t, filepath.Join(f.root, docRel), "# Item A\n\n### Task\n\n<!-- tillr: item id=\"item-a\" paths=\"candidate.txt\" -->\n- **c1:** initial criterion\n")
	runGit(t, f.root, "add", docRel)
	runGit(t, f.root, "commit", "-qm", "add item-a doc")
	trunkBase := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, trunkBase)

	d := stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")
	base := l.laneBase(d.LaneID)
	target := l.laneTarget(d.LaneID)

	// Simulate a design commit in the candidate's own ancestry (on top of base).
	runGit(t, target, "reset", "--hard", base)
	writeForkFile(t, filepath.Join(target, docRel), "# Item A\n\n### Task\n\n<!-- tillr: item id=\"item-a\" paths=\"candidate.txt\" -->\n- **c1:** clarified on design branch\n")
	runGit(t, target, "add", docRel)
	runGit(t, target, "commit", "-qm", "design edit")
	designHead := runGit(t, target, "rev-parse", "HEAD")

	// Worker commits on top of designHead without touching docs/.
	writeForkFile(t, filepath.Join(target, "candidate.txt"), "worker change\n")
	runGit(t, target, "add", "candidate.txt")
	runGit(t, target, "commit", "-qm", "worker edit")
	head := runGit(t, target, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ? WHERE item_id = 'item-a'`, docRel+"#task")
		return err
	})
	if err := l.saveBlockConflict(ctx, item.Conflict{
		ConflictID:          "conflict-item-a",
		ItemID:              "item-a",
		RunID:               "run-design-1",
		Status:              "answered",
		WaitingOn:           "build",
		DesignBranchHeadSHA: designHead,
		Text:                "clarified",
	}); err != nil {
		t.Fatal(err)
	}

	c := Candidate{
		ItemID:   "item-a",
		LaneID:   d.LaneID,
		RunID:    d.RunRequest.RunID,
		Worktree: target,
		BaseSHA:  base,
		HeadSHA:  head,
		Request:  d.RunRequest,
	}
	res := &LoopResult{}
	stop, landed, err := l.verify(ctx, &c, res, nil)
	if err != nil {
		reason, detail, ok := readGuardItemFaultReason(t, f, "item-a")
		t.Fatalf("verify: %v (fault ok=%v reason=%q detail=%q refusalDetail=%q)", err, ok, reason, detail, c.RefusalDetail)
	}
	if stop != "" || !landed || len(res.RefusedSteps) != 0 {
		t.Fatalf("verify = (stop=%q, landed=%v, refused=%v, detail=%q), want landed without fence refusal", stop, landed, res.RefusedSteps, c.RefusalDetail)
	}
}

func TestCoordinatedLandingHoldsLaneUntilSettlement(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	c := historyCandidate(t, f, l, runGit(t, f.root, "rev-parse", "HEAD"))
	if err := appendJudgment(ctx, f.storePath, candidateGatedKind, "run", c.RunID, c, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	steps := &dirtyPathSteps{t: t, root: f.root, store: f.storePath}
	l.cfg.Steps = stepFunc{Steps: steps, landFn: func(ctx context.Context, candidate Candidate) (LandOutcome, error) {
		// Keep Land on the stack until a second claim has consulted the store.
		// Bypass scanAndLand's in-memory deduplication for the contender.
		done := make(chan struct{})
		go func() {
			defer close(done)
			claim, err := l.claimCandidateLand(ctx, c.ItemID, c.RunID, l.cfg.Now())
			if err != nil || claim.claimed {
				t.Errorf("concurrent landing claim = %v, %v; want false, nil", claim.claimed, err)
			}
		}()
		<-done
		if state, id, expiry := laneRow(t, f, c.LaneID); state != run.LaneStateLeased || id != c.RunID || expiry != "" {
			t.Fatalf("during Land: lane = %q/%q expiry %q; want leased to %s without expiry", state, id, expiry, c.RunID)
		}
		if w := pendingForTest(t, f, c.ItemID); !w.Examining || w.Owner == nil {
			t.Fatal("during Land: missing examination owner")
		}
		return steps.Land(ctx, candidate)
	}}
	var result LoopResult
	l.scanAndLand(ctx, &result)
	if stop, err := l.drainCompletions(ctx, &result); stop != "" || err != nil || steps.lands != 1 || result.Landed != 1 {
		t.Fatalf("landing: stop=%q err=%v calls=%d landed=%d", stop, err, steps.lands, result.Landed)
	}
	if state, id, _ := laneRow(t, f, c.LaneID); state != run.LaneStateIdle || id != "" {
		t.Fatalf("after settlement: lane = %q/%q; want idle", state, id)
	}
	if pendingForTest(t, f, c.ItemID).Examining {
		t.Fatal("after settlement: workflow examination still claimed")
	}
}

func TestStaleLandingReleaseKeepsSuccessorsLease(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		workflow, differentRun bool
	}{
		{"workflow", true, false},
		{"ordinary", false, false},
		{"different run", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f, l := passFixture(t, "item-a")
			plan := mustPlan(t, l)[0]
			if !tc.workflow {
				plan.decision.Workflow = nil
			}
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			if ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now()); err != nil || !ok {
				t.Fatalf("dispatch: %v, %v", ok, err)
			}
			rec := makeTerminalRunRecord(t, plan.decision, "", l.cfg.Now())
			c := Candidate{ItemID: rec.ItemID, RunID: rec.RunID, LaneID: rec.LaneID, Worktree: l.lanePath(rec.LaneID), BaseSHA: base, HeadSHA: base}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if err := applyTerminal(tx, rec); err != nil {
					return err
				}
				if err := appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now()); err != nil {
					return err
				}
				return appendEffect(tx, candidateGatedKind, c.RunID, c, l.cfg.Now())
			})
			claim := func() Decision {
				t.Helper()
				got, err := l.claimCandidateLand(ctx, c.ItemID, c.RunID, l.cfg.Now())
				if err != nil || !got.claimed || (got.decision.Workflow != nil) != tc.workflow {
					t.Fatalf("landing claim = %v, %v; workflow=%v", got.claimed, err, got.decision.Workflow != nil)
				}
				return got.decision
			}
			release := func(d Decision) {
				t.Helper()
				if err := l.releaseExamination(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			old := claim()
			release(old)
			if tc.differentRun {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := run.LeaseLane(tx, c.LaneID, "run-successor", nil, l.cfg.Now())
					return err
				})
				release(old)
				assertLaneLeasedTo(t, f.storePath, c.LaneID, "run-successor")
				if retry, err := l.claimCandidateLand(ctx, c.ItemID, c.RunID, l.cfg.Now()); err != nil || retry.claimed {
					t.Fatalf("landing claim on successor's lane = %v, %v; want false, nil", retry.claimed, err)
				}
				return
			}

			// Only the process identity changes. Both owners claim through the coordinator.
			here := currentLoopOwner
			t.Cleanup(func() { currentLoopOwner = here })
			owner := foreignOwner(t)
			successor := func() (*LoopOwner, error) { return &owner, nil }
			currentLoopOwner = successor
			next := claim()
			currentLoopOwner = here
			release(old)
			assertLaneLeasedTo(t, f.storePath, c.LaneID, c.RunID)
			if !sameExaminationOwner(pendingForTest(t, f, c.ItemID), &owner) {
				t.Fatal("stale release cleared the successor's examination claim")
			}
			currentLoopOwner = successor
			release(next)
			if state, id, _ := laneRow(t, f, c.LaneID); state != run.LaneStateIdle || id != "" {
				t.Fatalf("after successor released: lane = %q/%q; want idle", state, id)
			}
			if w := pendingForTest(t, f, c.ItemID); w.Examining || w.Examiner != nil {
				t.Fatal("successor's examination claim survived its own release")
			}
		})
	}
}

package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

type syncPostLandingRaceSteps struct {
	*workflowSteps
	syncSteps *ProcessSteps
	onLand    func()
	onLanding func(Candidate, string)
}

func (s *syncPostLandingRaceSteps) Sync(ctx context.Context) (SyncOutcome, error) {
	return s.syncSteps.Sync(ctx)
}

func (s *syncPostLandingRaceSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	if s.onLand != nil {
		s.onLand()
	}
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "design: decide "+c.ItemID)
	trunkAfter := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	fixtureLanding(s.t, s.f.storePath, c)
	if s.onLanding != nil {
		s.onLanding(c, trunkAfter)
	}
	return LandOutcome{Result: LandLanded, TrunkAfter: trunkAfter}, nil
}

func TestPostLandingSyncDoesNotClobberDesignToPlanPromotion(t *testing.T) {
	ctx := context.Background()
	f, l, base := plannedFixture(t)
	configureDesignAndPlanPolicy(l)
	copyPlannedBuildWorkflow(t, f.root)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id IN ('item-a','item-b')`)
		return err
	})

	docName := "post-land-race"
	docPath := "docs/design/" + docName + ".md"
	designIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "` + docPath + `", "status": "open", "stage": "DESIGN", "questions": [{"id": "OQ-1", "text": "Settle?"}]}
			]
		}
	}`
	decidedIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "` + docPath + `", "status": "accepted", "stage": "DECIDED", "questions": []}
			]
		}
	}`
	indexScript := writeVantageStub(t, designIndex)
	l.cfg.QuestionsCmd = []string{indexScript}

	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/roadmap.md"), "# Roadmap\n- [Post Land Race](design/"+docName+".md)\n")
	writeForkFile(t, filepath.Join(f.root, docPath), "---\ntitle: \"Post Land Race\"\nstatus: open\nstage: DESIGN\n---\n# Post Land Race\n")
	runGit(t, f.root, "add", "docs", "config")
	runGit(t, f.root, "commit", "-qm", "open design fixture")
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	itemBin := buildTillrItemForTest(t)
	syncSteps := &ProcessSteps{
		Root:         f.root,
		Store:        f.storePath,
		ItemBin:      itemBin,
		QuestionsCmd: []string{indexScript},
		Now:          l.cfg.Now,
	}
	outcome, err := syncSteps.Sync(ctx)
	if err != nil || outcome.Created != 1 || len(outcome.Findings) != 0 {
		t.Fatalf("initial sync: %+v / %v", outcome, err)
	}
	designID := "item-design-design-" + docName

	// Create a lane worktree with a commit that transitions the doc to stage: DECIDED.
	lane := filepath.Join(f.laneRoot, "lane-design", WorktreeDir)
	runGit(t, f.root, "worktree", "add", "--detach", lane, baseSHA)
	writeForkFile(t, filepath.Join(lane, docPath), "---\ntitle: \"Post Land Race\"\nstatus: accepted\nstage: DECIDED\n---\n# Post Land Race\n")
	runGit(t, lane, "add", docPath)
	runGit(t, lane, "commit", "-qm", "design: decide post-land race")
	headSHA := runGit(t, lane, "rev-parse", "HEAD")

	cand := Candidate{
		ItemID:   designID,
		RunID:    "run-design-1",
		LaneID:   "lane-design",
		Worktree: lane,
		BaseSHA:  baseSHA,
		HeadSHA:  headSHA,
	}

	result := &LoopResult{}
	concurrentSyncRan := false
	steps := &syncPostLandingRaceSteps{
		workflowSteps: base,
		syncSteps:     syncSteps,
		onLanding: func(_ Candidate, trunkAfter string) {
			// Update the vantage stub to report DECIDED, then run a concurrent
			// refreshDocuments pass (simulating startSyncActor waking on trunk move)
			// after land.landing commits to trunk and before completeItem runs item-state landed.
			decidedScript := writeVantageStub(t, decidedIndex)
			l.cfg.QuestionsCmd = []string{decidedScript}
			syncSteps.QuestionsCmd = []string{decidedScript}

			l.actors.SyncMu.Lock()
			sha, err := l.refreshDocuments(ctx, result)
			l.actors.SyncMu.Unlock()
			if err != nil {
				t.Fatalf("concurrent refreshDocuments: %v", err)
			}
			if sha != trunkAfter {
				t.Fatalf("concurrent refreshDocuments sha = %s, want %s", sha, trunkAfter)
			}
			concurrentSyncRan = true

			var state, seat string
			fixtureRead(t, f, func(r *store.Reader) error {
				return r.QueryRow(`SELECT state, seat FROM items WHERE item_id=?`, designID).Scan(&state, &seat)
			})
			if state != StateInQueue || seat != "plan" {
				t.Fatalf("after concurrent sync: state=%q seat=%q, want %q / %q", state, seat, StateInQueue, "plan")
			}
		},
	}
	l.cfg.Steps = steps

	if _, landed, err := l.landCandidate(ctx, cand, result, nil); err != nil || !landed {
		t.Fatalf("landCandidate: landed=%v err=%v", landed, err)
	}
	if !concurrentSyncRan {
		t.Fatal("expected concurrent refreshDocuments hook to run during landing")
	}

	var state, seat string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state, seat FROM items WHERE item_id=?`, designID).Scan(&state, &seat)
	})
	if state != StateInQueue || seat != "plan" {
		t.Fatalf("after syncPostLanding: state=%q seat=%q, want %q / %q", state, seat, StateInQueue, "plan")
	}

	next := decisionFor(t, l, designID).decision
	if next.Action != ActionDispatch {
		t.Fatalf("next decision = %s / %s, want %s", next.Action, next.Reason, ActionDispatch)
	}
	if next.RunRequest == nil || next.RunRequest.NodeID != "plan" {
		t.Fatalf("next RunRequest = %+v, want NodeID=plan", next.RunRequest)
	}
}

func TestRecoverJudgePublicationSyncsPostLanding(t *testing.T) {
	ctx := context.Background()
	f, l, base := plannedFixture(t)
	configureDesignAndPlanPolicy(l)
	copyPlannedBuildWorkflow(t, f.root)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id IN ('item-a','item-b')`)
		return err
	})

	docName := "recover-judge-race"
	docPath := "docs/design/" + docName + ".md"
	designIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "` + docPath + `", "status": "open", "stage": "DESIGN", "questions": [{"id": "OQ-1", "text": "Settle?"}]}
			]
		}
	}`
	decidedIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "` + docPath + `", "status": "accepted", "stage": "DECIDED", "questions": []}
			]
		}
	}`
	indexScript := writeVantageStub(t, designIndex)
	l.cfg.QuestionsCmd = []string{indexScript}

	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/roadmap.md"), "# Roadmap\n- [Recover Judge Race](design/"+docName+".md)\n")
	writeForkFile(t, filepath.Join(f.root, docPath), "---\ntitle: \"Recover Judge Race\"\nstatus: open\nstage: DESIGN\n---\n# Recover Judge Race\n")
	runGit(t, f.root, "add", "docs", "config")
	runGit(t, f.root, "commit", "-qm", "open design fixture")
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	itemBin := buildTillrItemForTest(t)
	syncSteps := &ProcessSteps{
		Root:         f.root,
		Store:        f.storePath,
		ItemBin:      itemBin,
		QuestionsCmd: []string{indexScript},
		Now:          l.cfg.Now,
	}
	outcome, err := syncSteps.Sync(ctx)
	if err != nil || outcome.Created != 1 || len(outcome.Findings) != 0 {
		t.Fatalf("initial sync: %+v / %v", outcome, err)
	}
	designID := "item-design-design-" + docName

	planned := mustPlan(t, l)
	var designPlan *plannedApplication
	for i := range planned {
		if planned[i].decision.ItemID == designID {
			designPlan = &planned[i]
			break
		}
	}
	if designPlan == nil || designPlan.decision.Action != ActionDispatch || designPlan.decision.RunRequest == nil {
		t.Fatalf("expected initial design dispatch for %s, got %+v", designID, planned)
	}
	if ok, _, err := l.applyPlan(ctx, *designPlan, baseSHA, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: ok=%v err=%v", ok, err)
	}

	// Land the DECIDED doc onto trunk directly, then simulate a judge publication
	// saved before a crash with a concurrent sync already at trunkAfter.
	writeForkFile(t, filepath.Join(f.root, docPath), "---\ntitle: \"Recover Judge Race\"\nstatus: accepted\nstage: DECIDED\n---\n# Recover Judge Race\n")
	runGit(t, f.root, "add", docPath)
	runGit(t, f.root, "commit", "-qm", "design: decide recover-judge race")
	trunkAfter := runGit(t, f.root, "rev-parse", TrunkRef)

	decidedScript := writeVantageStub(t, decidedIndex)
	l.cfg.QuestionsCmd = []string{decidedScript}
	syncSteps.QuestionsCmd = []string{decidedScript}

	l.cfg.Steps = &syncPostLandingRaceSteps{
		workflowSteps: base,
		syncSteps:     syncSteps,
	}

	result := &LoopResult{}
	l.actors.SyncMu.Lock()
	sha, err := l.refreshDocuments(ctx, result)
	l.actors.SyncMu.Unlock()
	if err != nil || sha != trunkAfter {
		t.Fatalf("pre-recovery refreshDocuments = (%s, %v), want (%s, nil)", sha, err, trunkAfter)
	}

	var criterionText string
	var binding item.EvaluatorBinding
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c1'`, designID).Scan(&criterionText); err != nil {
			return err
		}
		var err error
		binding, err = item.ReadEvaluatorBinding(r, designID)
		return err
	})
	criterionHash := item.CriterionHash(criterionText)
	treeSHA := runGit(t, f.root, "rev-parse", trunkAfter+"^{tree}")
	req := designPlan.decision.RunRequest
	published := Candidate{
		ItemID:  designID,
		RunID:   req.RunID,
		LaneID:  designPlan.decision.LaneID,
		BaseSHA: baseSHA,
		HeadSHA: trunkAfter,
		Request: req,
		Judge: &JudgeReceipt{
			Request: *req,
			Raw:     []byte(`{"outcome":"pass","evaluated_head":"` + trunkAfter + `","evaluated_tree":"` + treeSHA + `","verdicts":[{"criterion_id":"c1","criterion_hash":"` + criterionHash + `","verdict":"done","claim_class":"verification-only","reason":"ok","evidence":["doc:` + docPath + `"]}]}`),
			Options: item.JudgeOptions{
				ItemID:           designID,
				Head:             trunkAfter,
				Tree:             treeSHA,
				Landed:           trunkAfter,
				Actor:            "drain",
				JudgedActor:      "judge",
				EvaluatorBinding: binding,
			},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,'fixture-verdict','landed',?,?,?,?,1)`,
			"landing-"+req.RunID, designID, req.RunID, baseSHA, trunkAfter, baseSHA, trunkAfter,
		)
		return err
	})
	if err := appendJudgment(ctx, l.cfg.Store, judgeLandedKind, "run", req.RunID, published, l.cfg.Now()); err != nil {
		t.Fatalf("appendJudgment: %v", err)
	}

	recovered, err := l.recoverJudgePublication(ctx, published, result)
	if err != nil || !recovered {
		t.Fatalf("recoverJudgePublication = (%v, %v), want (true, nil)", recovered, err)
	}

	var state, seat string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state, seat FROM items WHERE item_id=?`, designID).Scan(&state, &seat)
	})
	if state != StateInQueue || seat != "plan" {
		t.Fatalf("after recoverJudgePublication: state=%q seat=%q, want %q / %q", state, seat, StateInQueue, "plan")
	}
}

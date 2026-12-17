package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type plannedVerifySteps struct {
	*workflowSteps
	blocked   bool
	plans     int
	works     int
	designs   int
	candidate string
	verifies  int
	base      string
}

func (s *plannedVerifySteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	brief, err := os.ReadFile(requestBriefPath(s.f.laneRoot, req))
	if err != nil {
		return run.Record{}, "", err
	}
	report := "RESULT: done\n"
	switch req.NodeID {
	case "plan":
		s.plans++
		if !strings.Contains(string(brief), "cheap models") || !strings.Contains(string(brief), "QUESTION:") {
			s.t.Errorf("plan brief missing guidance or question: %s", brief)
		}
		if s.blocked {
			report = "OBSTACLE: owner\nQUESTION: Which design should be used?\nRESULT: blocked\n"
		} else {
			if s.plans > 1 {
				s.t.Errorf("a failed verify started a second plan: %s", brief)
			}
			p1 := piece("one", "build", "write")
			p1["write_scope"] = []string{"tools/item-a/one.txt", "tools/item-a/half-done.txt"}
			p2 := piece("two", "edit", "write")
			p2["write_scope"] = []string{"tools/item-a/two.txt"}
			proposalArtifact(s.t, s.f.root, req.RunID, pieceProposal([]map[string]any{p1, p2}))
		}
	case "work":
		// The build step, returned with the verifier's findings word for word.
		s.works++
		if !strings.Contains(string(brief), "c2: uncovered: no piece") {
			s.t.Errorf("returned build brief lacks the finding: %s", brief)
		}
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		// An identical repeat judges the same candidate, so every repair rebuilds the same
		// commit from the candidate the first verifier read.
		if s.candidate == "" {
			s.candidate = runGit(s.t, target, "rev-parse", "HEAD")
		}
		runGitEnv(s.t, target, fixedGitDates, "reset", "--hard", "-q", s.candidate)
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/repair.txt"), "repair")
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "repair")
	case "work/piece-one", "work/piece-two":
		// An identical repeat judges the same candidate, so each attempt rebuilds the
		// same commits from the same base.
		if s.base == "" {
			s.base = runGit(s.t, target, "rev-parse", "HEAD")
		}
		if req.NodeID == "work/piece-one" {
			runGitEnv(s.t, target, fixedGitDates, "reset", "--hard", "-q", s.base)
		}
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a", strings.TrimPrefix(req.NodeID, "work/piece-")+".txt"), "piece")
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "build piece")
	case "verify":
		s.verifies++
		for _, want := range []string{"uncovered:", "node:<id>", "candidate.diff", "Node work/piece-one:", "Node work/piece-two:"} {
			if !strings.Contains(string(brief), want) {
				s.t.Errorf("verify brief lacks %q: %s", want, brief)
			}
		}
		for _, node := range []string{"work/piece-one", "work/piece-two"} {
			for i := len(s.runs) - 1; i >= 0; i-- {
				r := s.runs[i]
				if r.NodeID == node {
					if strings.Contains(string(brief), nodeOutputsDir(s.f.root, r.RunID)) {
						s.t.Errorf("verify brief exposes the worker's output directory for %s", node)
					}
					break
				}
			}
		}
		head := runGit(s.t, target, "rev-parse", "HEAD")
		reason := "uncovered: no piece"
		findings := plannedReviewFindings
		if s.verifies == 3 {
			// Changing the classification and place alone cannot change repeat detection.
			findings = item.VerdictFindings{{Kind: "regression", Case: "The criterion still fails.", Paths: []string{"file:tools/item-a/repair.txt"}}}
		}
		v := item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: runGit(s.t, target, "rev-parse", head+"^{tree}"), Outcome: "fail", Verdicts: []item.JudgeEntry{
			{CriterionID: "c1", CriterionHash: item.CriterionHash("the first criterion of item-a"), Verdict: "done", ClaimClass: item.ClaimVerification, Reason: "covered", Evidence: []string{"node:work/piece-one"}},
			{CriterionID: "c2", CriterionHash: item.CriterionHash("second criterion"), Verdict: "not-done", ClaimClass: item.ClaimVerification, Reason: reason, Evidence: []string{"candidate.diff"}, Findings: findings},
		}}
		raw, _ := json.Marshal(v)
		writeForkFile(s.t, filepath.Join(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), "eval.output"), string(raw))
	default:
		if req.Seat == "design" && req.NodeID == "" {
			s.designs++
			report = "Diagnosis: fix edge case X\nRESULT: done\n"
			break
		}
		return run.Record{}, "", fmt.Errorf("unexpected node %s (seat=%s)", req.NodeID, req.Seat)
	}
	path := filepath.Join(run.DurableDir(filepath.Join(s.f.laneRoot, req.LaneID), req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return run.Record{}, "", err
	}
	writeForkFile(s.t, path, report)
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

var plannedReviewFindings = item.VerdictFindings{
	{Kind: "gap", Case: "The second criterion is not covered.", Paths: []string{"file:tools/item-a/one.txt:1", "file:tools/item-a/two.txt"}},
	{Kind: "unasked-change", Case: "The second piece changes unrelated content.", Paths: []string{"file:tools/item-a/two.txt"}},
}

func TestPlannedVerifyReturnsThenHoldsForRepeatedFinding(t *testing.T) {
	f, l, base := plannedFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config/tillr/plan-guidance.md"))
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), string(raw))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('item-a','c2','second criterion','not-done','verification-only')`)
		return err
	})
	steps := &plannedVerifySteps{workflowSteps: base}
	l.cfg.Policy.Seats["design"] = "fixture"
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 25 && steps.verifies < 1; i++ {
		graphPass(t, l, result)
	}
	if steps.verifies != 1 {
		t.Fatalf("first verifier did not run: %+v", steps.runs)
	}
	var found bool
	for _, p := range mustPlan(t, l) {
		d := p.decision
		if d.ItemID == "item-a" && d.Action == ActionDispatch && d.Reason == ReasonReturned && d.Workflow.Stages[d.NodeIndex].ID == "work" && d.Seat == "build" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no returned build step: %+v", mustPlan(t, l))
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind='drain.refusal' AND json_extract(payload,'$.step')='verify-not-done'`).Scan(&raw); err != nil {
			return err
		}
		var refusal refusalPayload
		if err := json.Unmarshal(raw, &refusal); err != nil {
			return err
		}
		if refusal.VerifyFeedback == nil || len(refusal.VerifyFeedback.Findings) != 1 {
			t.Fatalf("missing planned feedback: %s", raw)
		}
		entry := refusal.VerifyFeedback.Findings[0]
		if entry.Criterion != "c2" || entry.Reason != "uncovered: no piece" || entry.Snapshot == "" || !reflect.DeepEqual(entry.Findings, plannedReviewFindings) {
			t.Errorf("planned refusal lost checked feedback: %s", raw)
		}
		return nil
	})
	// The first repair is a new candidate; the second rebuilds that same commit.
	// The unchanged finding on the rebuilt candidate holds for the operator.
	for i := 0; i < 40 && steps.verifies < 3; i++ {
		graphPass(t, l, result)
	}
	if steps.verifies != 3 {
		t.Fatalf("third verifier did not run: %+v", steps.runs)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.conflict' AND object_id='item-a' AND json_extract(payload,'$.waiting_on')='design'`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("design conflicts: %d, want zero", n)
		}
		holds, err := ReadItemFaults(r)
		if err == nil && len(holds) != 0 {
			t.Errorf("expected no operator ItemFault, got %+v", holds["item-a"])
		}
		pending, perr := readPendingVerifyRepeatedUnfixedForItems(r, []string{"item-a"})
		if perr != nil || pending["item-a"].RepeatedFinding == "" {
			t.Errorf("expected Signal A escalation, got %+v (err=%v)", pending["item-a"], perr)
		}
		return err
	})
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" && (p.decision.Seat != "design" || p.decision.Reason != ReasonVerifyRepeatedUnfixed) {
			t.Fatalf("escalated item decision = %+v, want design / %s", p.decision, ReasonVerifyRepeatedUnfixed)
		}
	}
	if steps.plans != 1 || steps.works != 2 || steps.gates != 0 {
		t.Fatalf("plans=%d works=%d gates=%d", steps.plans, steps.works, steps.gates)
	}
}

func TestPlannedBlockedRoutesDesign(t *testing.T) {
	f, l, base := plannedFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'briefs/item-a.md' WHERE item_id = 'item-a'`)
		return err
	})
	writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models")
	steps := &plannedVerifySteps{workflowSteps: base, blocked: true}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 5 && steps.plans < 1; i++ {
		graphPass(t, l, result)
	}
	graphPass(t, l, result)
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM graph_revisions`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("revisions=%d", n)
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.conflict' AND object_id='item-a' AND json_extract(payload,'$.waiting_on')='design'`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("design conflicts=%d", n)
		}
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		found := false
		for _, c := range conflicts {
			if c.ItemID == "item-a" && c.WaitingOn == "design" && strings.Contains(c.Text, "Which design should be used?") {
				found = true
			}
		}
		if !found {
			t.Errorf("design conflict missing planner's question: %+v", conflicts)
		}
		return nil
	})
}

type plannedRequestDesignSteps struct {
	*workflowSteps
	reqID         string
	words         string
	addBlock      bool
	order         []string
	plans         int
	designs       int
	workNodeID    string
	designRun     string
	conflictMoves int
	answerAfter   string
}

func (s *plannedRequestDesignSteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	s.gates++
	return GateOutcome{Outcome: GatePassed}, nil
}

func (s *plannedRequestDesignSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	if s.conflictMoves > 0 && c.BlockConflict != nil {
		if s.designs <= s.conflictMoves {
			path := "docs/design/example.md"
			doc := runGit(s.t, s.f.root, "show", "HEAD:"+path)
			before, after := fmt.Sprintf("is %d |", 9+s.designs), fmt.Sprintf("is %d |", 10+s.designs)
			writeForkFile(s.t, filepath.Join(s.f.root, path), strings.Replace(doc, before, after, 1)+"\n")
			runGit(s.t, s.f.root, "add", path)
			runGit(s.t, s.f.root, "commit", "-qm", "concurrent decision edit")
		}
		trunk, err := land.OpenTrunk(s.f.root)
		if err != nil {
			return LandOutcome{}, err
		}
		db, err := store.Open(ctx, s.f.storePath, true)
		if err != nil {
			return LandOutcome{}, err
		}
		defer db.Close()
		out, err := land.Land(ctx, db, trunk, land.LandingRequest{
			ItemID: c.ItemID, RunID: c.RunID, BaseRef: TrunkRef, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA,
			ObservedTrunk: c.ObservedTrunk, At: time.Now().UTC(),
			Verdict: land.Verdict{VerdictID: c.RunID + "-gate", BaseSHA: c.BaseSHA, TreeSHA: runGit(s.t, c.Worktree, "rev-parse", c.HeadSHA+"^{tree}"), Result: land.VerdictPass},
		})
		if out.Landed() {
			s.answerAfter = out.TrunkAfter
			// Require the exact receipt, not just the newest trunk commit.
			runGit(s.t, s.f.root, "commit", "--allow-empty", "-qm", "after the answer")
		}
		return LandOutcome{Result: out.Result, Reason: out.Reason, TrunkAfter: out.TrunkAfter, ConflictPaths: out.ConflictPaths}, err
	}
	runGit(s.t, s.f.root, "merge", "--squash", c.HeadSHA)
	runGit(s.t, s.f.root, "commit", "-qm", "land "+c.RunID)
	fixtureLanding(s.t, s.f.storePath, c)
	return LandOutcome{Result: LandLanded}, nil
}

func (s *plannedRequestDesignSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(laneDir, WorktreeDir)
	briefBytes, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	brief := string(briefBytes)
	report := "RESULT: done\n"
	switch {
	case req.NodeID == "plan":
		s.order = append(s.order, "plan")
		s.plans++
		if s.plans == 1 {
			for _, want := range []string{
				"amend or overturn a decision recorded in a design document's ledger",
				"OBSTACLE: definition",
				s.words,
			} {
				if !strings.Contains(brief, want) {
					s.t.Errorf("plan brief missing %q: %s", want, brief)
				}
			}
			report = "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: docs/design/example.md D-EX1 records batch limit is 10; request overturns it to 25\nRESULT: blocked\n"
		} else {
			doc, err := os.ReadFile(filepath.Join(target, "docs/design/example.md"))
			if err != nil {
				return run.Record{}, "", err
			}
			if !strings.Contains(string(doc), "25") {
				s.t.Errorf("returned plan worktree docs/design/example.md does not contain 25: %s", doc)
			}
			if s.conflictMoves > 0 && s.answerAfter != "" {
				if head := runGit(s.t, target, "rev-parse", "HEAD"); head != s.answerAfter {
					s.t.Errorf("returned plan base is %s, want answer's landing %s", head, s.answerAfter)
				}
			}
			p := map[string]any{
				"id":          "limit",
				"seat":        "build",
				"access":      "write",
				"prompt":      "raise batch limit to 25",
				"write_scope": []string{"tools/item-req/"},
			}
			proposalArtifact(s.t, s.f.root, req.RunID, pieceProposal([]map[string]any{p}))
		}
	case req.NodeID == "":
		s.order = append(s.order, "design")
		s.designs++
		s.designRun = req.RunID
		fence, err := os.ReadFile(filepath.Join(laneDir, FenceFile))
		if err != nil {
			return run.Record{}, "", err
		}
		if string(fence) != "docs/\n" {
			s.t.Errorf("design fence = %q, want %q", string(fence), "docs/\n")
		}
		rederived, err := rederiveFence(ctx, ResumeConfig{Root: s.f.root, Store: s.f.storePath, LaneRoot: s.f.laneRoot}, resumeRun{ItemID: req.ItemID, LaneID: req.LaneID}, laneDir, req.RunID)
		if err != nil {
			return run.Record{}, "", err
		}
		if !reflect.DeepEqual(rederived, []string{"docs/"}) {
			s.t.Errorf("rederiveFence = %v, want [docs/]", rederived)
		}
		if strings.Contains(brief, "Amend only that item's block") {
			s.t.Errorf("design brief unexpectedly contains %q: %s", "Amend only that item's block", brief)
		}
		for _, want := range []string{"docs/", "conflict.json", s.words} {
			if !strings.Contains(brief, want) {
				s.t.Errorf("design brief missing %q: %s", want, brief)
			}
		}
		content := "# Example Design\n\n## Decision Ledger\n\n| ID | Decision |\n|---|---|\n| D-EX1 | batch limit is 25 |\n"
		if s.addBlock {
			content += "\n" + "<!-- " + "tillr: item id=\"item-x\" -->\n"
		}
		if err := os.MkdirAll(filepath.Join(target, "docs/design"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "docs/design/example.md"), content)
		runGit(s.t, target, "add", "docs/design/example.md")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "update D-EX1 to 25")
	case strings.HasPrefix(req.NodeID, "work/piece-"):
		s.order = append(s.order, req.NodeID)
		s.workNodeID = req.NodeID
		if err := os.MkdirAll(filepath.Join(target, "tools/item-req"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-req/limit.go"), "package itemreq\n\nconst BatchLimit = 25\n")
		runGit(s.t, target, "add", "tools/item-req/limit.go")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "raise batch limit to 25")
	case req.NodeID == "verify":
		s.order = append(s.order, "verify")
		head := runGit(s.t, target, "rev-parse", "HEAD")
		tree := runGit(s.t, target, "rev-parse", head+"^{tree}")
		var verdicts []item.JudgeEntry
		fixtureRead(s.t, s.f, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT criterion_id, text, claim_class FROM item_criteria WHERE item_id=? ORDER BY criterion_id`, req.ItemID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var cid, text, cc string
				if err := rows.Scan(&cid, &text, &cc); err != nil {
					return err
				}
				verdicts = append(verdicts, item.JudgeEntry{
					CriterionID:   cid,
					CriterionHash: item.CriterionHash(text),
					Verdict:       "done",
					ClaimClass:    cc,
					Reason:        "covered",
					Evidence:      []string{"node:" + s.workNodeID},
				})
			}
			return rows.Err()
		})
		if len(verdicts) == 0 {
			s.t.Fatalf("no item_criteria rows for %s", req.ItemID)
		}
		v := item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: tree, Outcome: "pass", Verdicts: verdicts}
		raw, err := json.Marshal(v)
		if err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(run.DurableDir(laneDir, req.RunID), "eval.output"), string(raw))
	default:
		return run.Record{}, "", fmt.Errorf("unexpected node %s", req.NodeID)
	}
	path := filepath.Join(run.DurableDir(laneDir, req.RunID), "report.md")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return run.Record{}, "", err
	}
	writeForkFile(s.t, path, report)
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

func plannedRequestDesignFixture(t *testing.T, addBlock bool) (refusalLoopFixture, *Loop, *plannedRequestDesignSteps, string) {
	t.Helper()
	f, l, base := plannedFixture(t)
	l.cfg.Policy.Seats["design"] = "designer"
	l.cfg.Policy.Backends["designer"] = Backend{Adapter: "fixture", Model: "design-model"}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config/tillr/plan-guidance.md"))
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), string(raw))
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/example.md"), "# Example Design\n\n## Decision Ledger\n\n| ID | Decision |\n|---|---|\n| D-EX1 | batch limit is 10 |\n")
	runGit(t, f.root, "add", "docs/design/example.md")
	runGit(t, f.root, "commit", "-qm", "design doc")
	preDesign := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", GreenRef, preDesign)

	words := []byte("Overturn D-EX1 in docs/design/example.md and raise the batch limit to 25 in tools/item-req/.\n")
	var reqID string
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`); err != nil {
			return err
		}
		env, err := item.FileRequest(context.Background(), tx, item.RequestFiling{
			Words:       words,
			Title:       "Raise batch limit to 25",
			Seat:        "build",
			Workflow:    "planned-build@v1",
			Paths:       []string{"tools/item-req/"},
			Destination: item.Destination{To: "first"},
			At:          time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
		})
		reqID = env.ID
		return err
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var bodyRef string
		if err := r.QueryRow(`SELECT COALESCE(body_ref,'') FROM items WHERE item_id=?`, reqID).Scan(&bodyRef); err != nil {
			return err
		}
		if bodyRef != "" {
			t.Fatalf("body_ref=%q, want empty", bodyRef)
		}
		gotWords, err := item.RequestWords(r, reqID)
		if err != nil {
			return err
		}
		if string(gotWords) != string(words) {
			t.Fatalf("request_words=%q, want %q", gotWords, words)
		}
		return nil
	})
	steps := &plannedRequestDesignSteps{
		workflowSteps: base,
		reqID:         reqID,
		words:         string(words),
		addBlock:      addBlock,
	}
	l.cfg.Steps = steps
	return f, l, steps, preDesign
}

func TestPlannedRequestDesignAmendmentRoutesDesignBeforeBuild(t *testing.T) {
	f, l, steps, preDesign := plannedRequestDesignFixture(t, false)
	result := &LoopResult{}

	// Run 1: plan node ends with OBSTACLE: definition.
	for i := 0; i < 5 && steps.plans < 1; i++ {
		graphPass(t, l, result)
	}
	graphPass(t, l, result)
	if steps.plans != 1 || len(steps.runs) != 1 {
		t.Fatalf("after Run 1: plans=%d runs=%d", steps.plans, len(steps.runs))
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM graph_revisions`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("graph_revisions=%d, want 0", n)
		}
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		c, ok := conflicts[steps.reqID]
		if !ok || c.Status != "raised" || c.WaitingOn != "design" {
			t.Errorf("conflict = %+v (ok=%v), want raised waiting_on=design", c, ok)
		}
		return nil
	})
	var designDispatch bool
	for _, p := range mustPlan(t, l) {
		d := p.decision
		if d.ItemID == steps.reqID && d.Action == ActionDispatch {
			if d.Seat != "design" || d.RunRequest == nil || d.RunRequest.Backend != "designer" || d.BlockConflict == nil || d.Workflow != nil {
				t.Fatalf("unexpected dispatch after Run 1: %+v", d)
			}
			designDispatch = true
		}
	}
	if !designDispatch {
		t.Fatalf("no design dispatch after Run 1: %+v", mustPlan(t, l))
	}

	// Run 2: design BlockConflict run updates docs/design/example.md on the item branch.
	for i := 0; i < 5 && steps.designs == 0; i++ {
		graphPass(t, l, result)
	}
	if steps.designs != 1 {
		t.Fatalf("design run did not execute: order=%v", steps.order)
	}
	if green := runGit(t, f.root, "rev-parse", GreenRef); green != preDesign {
		t.Fatalf("GreenRef moved from %s to %s", preDesign, green)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		c, ok := conflicts[steps.reqID]
		if !ok || c.Status != "answered" || c.WaitingOn != "build" || c.DesignBranchHeadSHA == "" {
			t.Errorf("conflict after design = %+v (ok=%v), want answered waiting_on=build with DesignBranchHeadSHA", c, ok)
		}
		return nil
	})
	var returnDispatch bool
	for _, p := range mustPlan(t, l) {
		d := p.decision
		if d.ItemID == steps.reqID && d.Action == ActionDispatch {
			if d.Reason != ReasonConflictAnswered || d.Workflow == nil || d.Workflow.Stages[d.NodeIndex].ID != "plan" {
				t.Fatalf("unexpected return dispatch: %+v", d)
			}
			returnDispatch = true
		}
	}
	if !returnDispatch {
		t.Fatalf("no return plan dispatch after Run 2: %+v", mustPlan(t, l))
	}

	// Runs 3-5: returned plan -> work/piece-limit -> verify -> landed.
	var state string
	for i := 0; i < 20 && state != StateLanded; i++ {
		graphPass(t, l, result)
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT state FROM items WHERE item_id=?`, steps.reqID).Scan(&state)
		})
	}
	if state != StateLanded {
		t.Fatalf("state=%q, want %q; order=%v", state, StateLanded, steps.order)
	}
	wantOrder := []string{"plan", "design", "plan", steps.workNodeID, "verify"}
	if steps.workNodeID == "" || !reflect.DeepEqual(steps.order, wantOrder) {
		t.Fatalf("run order = %v, want %v", steps.order, wantOrder)
	}
}

func TestReturnedRequestStartsFromDesignAnswerLandedByConflictFix(t *testing.T) {
	for _, moves := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d-conflicts", moves), func(t *testing.T) {
			f, l, steps, green := plannedRequestDesignFixture(t, false)
			steps.conflictMoves = moves
			result := &LoopResult{}
			for i := 0; i < 10 && steps.plans < 2; i++ {
				graphPass(t, l, result)
			}
			if steps.plans != 2 || steps.designs != 1 {
				t.Fatalf("want definition obstacle, branch design answer, and returned plan: order=%v result=%+v", steps.order, result)
			}
			c, ok := conflictOf(t, f, steps.reqID)
			if !ok || c.DesignBranchHeadSHA == "" {
				t.Fatalf("expected branch design answer head on conflict, got %+v (%v)", c, ok)
			}
			if got := runGit(t, f.root, "rev-parse", GreenRef); got != green {
				t.Fatalf("proof advanced to %s; want %s", got, green)
			}
		})
	}
}

func TestRequestDesignRunCannotAddItemBlock(t *testing.T) {
	f, l, steps, _ := plannedRequestDesignFixture(t, true)
	result := &LoopResult{}

	for i := 0; i < 5 && steps.plans < 1; i++ {
		graphPass(t, l, result)
	}
	graphPass(t, l, result)
	for i := 0; i < 5 && result.RefusedSteps[RefusalFence] == 0; i++ {
		graphPass(t, l, result)
	}
	if steps.designs != 1 || result.RefusedSteps[RefusalFence] != 1 {
		t.Fatalf("design run did not execute: order=%v", steps.order)
	}
	if steps.gates != 0 {
		t.Fatalf("gates=%d, want 0 (refused before gate)", steps.gates)
	}
	p := refusalOf(t, f, steps.designRun)
	if p.Step != RefusalFence || !strings.Contains(p.Detail, RequestBlockRefusal+":") {
		t.Fatalf("refusal = %+v, want step=%s detail containing %q", p, RefusalFence, RequestBlockRefusal+":")
	}
}

func TestDocumentItemDesignObstacleIncludesTargetDesignDocInFence(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref='briefs/item-a.md' WHERE item_id='item-a'`)
		return err
	})
	recorded := stagedItem{
		ItemID:       "item-a",
		BodyRef:      "briefs/item-a.md",
		AllowedPaths: []string{"tools/item-a/"},
	}
	c := item.Conflict{
		ConflictID: "c-1",
		ItemID:     "item-a",
		BodyRef:    "briefs/item-a.md",
		WaitingOn:  "design",
		Status:     "raised",
		Text:       "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: docs/design/example.md D-EX1 contradicts item-a\n",
	}
	got := blockConflictPaths(recorded, c)
	want := []string{"briefs/item-a.md", "docs/design/example.md", "docs/design/example-plan.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("blockConflictPaths = %v, want %v", got, want)
	}
	s := &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	spec := StageSpec{
		ItemID:        "item-a",
		LaneID:        "lane-1",
		RunID:         "run-item-a-a1",
		Backend:       "fixture",
		WorkingDir:    WorktreeDir,
		BaseSHA:       runGit(t, f.root, "rev-parse", TrunkRef),
		BlockConflict: &c,
	}
	if err := s.Stage(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	fence, err := os.ReadFile(filepath.Join(l.laneDirPath("lane-1"), FenceFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(fence) != fenceText(want) {
		t.Fatalf("staged fence.txt = %q, want %q", string(fence), fenceText(want))
	}
}

func TestPlannedRepeatedUnfixedRoutesDesignWithoutWorkflow(t *testing.T) {
	f, l, base := plannedFixture(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config/tillr/plan-guidance.md"))
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), string(raw))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('item-a','c2','second criterion','not-done','verification-only')`)
		return err
	})
	steps := &plannedVerifySteps{workflowSteps: base}
	l.cfg.Policy.Seats["design"] = "fixture"
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 40 && steps.verifies < 3; i++ {
		graphPass(t, l, result)
	}
	if steps.verifies != 3 {
		t.Fatalf("third verifier did not run: %+v", steps.runs)
	}
	var designDec Decision
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" {
			designDec = p.decision
			break
		}
	}
	if designDec.Action != ActionDispatch || designDec.Seat != "design" || designDec.Reason != ReasonVerifyRepeatedUnfixed || designDec.RepeatedUnfixed == nil {
		t.Fatalf("escalated item decision = %+v, want dispatch on design with %s", designDec, ReasonVerifyRepeatedUnfixed)
	}
	if designDec.Workflow != nil || designDec.SelectedWorkflow != "" || designDec.NodeIndex != 0 {
		t.Fatalf("repeated-unfixed design decision must not attach workflow or resumeNode: Workflow=%v SelectedWorkflow=%q NodeIndex=%d",
			designDec.Workflow, designDec.SelectedWorkflow, designDec.NodeIndex)
	}
	clearedBefore := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='drain.lane-copy-cleared' AND object_id='item-a'`)
	worksBefore := steps.works
	plansBefore := steps.plans
	graphPass(t, l, result)
	if steps.designs != 1 {
		t.Fatalf("designs = %d, want 1", steps.designs)
	}
	if steps.works != worksBefore || steps.plans != plansBefore {
		t.Fatalf("design escalation ran workflow stages: works=%d->%d plans=%d->%d", worksBefore, steps.works, plansBefore, steps.plans)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, verifyRepeatedUnfixedClearedKind); got != 1 {
		t.Fatalf("%s count = %d, want 1", verifyRepeatedUnfixedClearedKind, got)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.item_id')='item-a'`, DesignRetryKind); got != 1 {
		t.Fatalf("%s count = %d, want 1", DesignRetryKind, got)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='drain.lane-copy-cleared' AND object_id='item-a'`); got != clearedBefore {
		t.Fatalf("drain.lane-copy-cleared count changed from %d to %d", clearedBefore, got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		pending, perr := readPendingVerifyRepeatedUnfixedForItems(r, []string{"item-a"})
		if perr != nil {
			return perr
		}
		if len(pending) != 0 {
			t.Fatalf("pending repeated-unfixed not cleared: %+v", pending)
		}
		return nil
	})
}

func TestPlannedRepeatedUnfixedIgnoresNonZeroResumeNode(t *testing.T) {
	f, l, base := plannedFixture(t)
	steps := &plannedVerifySteps{workflowSteps: base}
	l.cfg.Policy.Seats["design"] = "fixture"
	l.cfg.Steps = steps

	wf, err := loadWorkflow(f.root, "planned-build@v1", l.currentPolicy())
	if err != nil {
		t.Fatal(err)
	}
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		ref := refusalPayload{
			ItemID: "item-a",
			Step:   RefusalVerifyNotDone,
			Detail: "c2: still failing",
			WorkerSession: &WorkerSession{
				LaneID:    "lane-1",
				BaseSHA:   baseSHA,
				HeadSHA:   baseSHA,
				Workflow:  wf,
				NodeIndex: 1,
			},
		}
		if err := appendEffect(tx, RefusalKind, "run-item-a-a1-n3", ref, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffectOn(tx, verifyRepeatedUnfixedKind, "item", "item-a", verifyRepeatedUnfixed{
			ItemID:          "item-a",
			RunID:           "run-item-a-a1-n3",
			PreviousRunID:   "run-item-a-a1-n2",
			RepeatedFinding: "still failing",
			BaseSHA:         baseSHA,
			HeadSHA:         baseSHA,
		}, l.cfg.Now()); err != nil {
			return err
		}
		return nil
	})

	var designDec Decision
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" {
			designDec = p.decision
			break
		}
	}
	if designDec.Action != ActionDispatch || designDec.Seat != "design" || designDec.Reason != ReasonVerifyRepeatedUnfixed || designDec.RepeatedUnfixed == nil {
		t.Fatalf("escalated item decision = %+v, want dispatch on design with %s", designDec, ReasonVerifyRepeatedUnfixed)
	}
	if designDec.Workflow != nil || designDec.SelectedWorkflow != "" || designDec.NodeIndex != 0 {
		t.Fatalf("repeated-unfixed design decision must not attach workflow or non-zero resumeNode: Workflow=%v SelectedWorkflow=%q NodeIndex=%d",
			designDec.Workflow, designDec.SelectedWorkflow, designDec.NodeIndex)
	}
	result := &LoopResult{}
	graphPass(t, l, result)
	if steps.designs != 1 || steps.works != 0 || steps.plans != 0 {
		t.Fatalf("designs=%d works=%d plans=%d, want 1/0/0", steps.designs, steps.works, steps.plans)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, verifyRepeatedUnfixedClearedKind); got != 1 {
		t.Fatalf("%s count = %d, want 1", verifyRepeatedUnfixedClearedKind, got)
	}
	if got := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='drain.lane-copy-cleared' AND object_id='item-a'`); got != 0 {
		t.Fatalf("drain.lane-copy-cleared count = %d, want 0", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		pending, perr := readPendingVerifyRepeatedUnfixedForItems(r, []string{"item-a"})
		if perr != nil {
			return perr
		}
		if len(pending) != 0 {
			t.Fatalf("pending repeated-unfixed not cleared: %+v", pending)
		}
		return nil
	})
}

package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// verifyFinding is long, spaced oddly and punctuated on purpose: a return that truncates,
// trims or rewords the verifier's reason fails the word-for-word check below.
const verifyFinding = "uncovered: the second criterion needs  the  repair   in tools/item-a/repair.txt;\n\tsee \"c2\" — and keep this tail: " +
	"0123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789012345678901234567890123456789END"

// verifyReturnSteps runs planned-build@v1 with a verifier that refuses the first candidate
// and passes the next, and records what each build run was told.
type verifyReturnSteps struct {
	*workflowSteps
	expanded       bool
	verdict        string // reason of the first verify's not-done finding
	acceptFirst    bool   // the first verify also accepts
	always         bool   // every verify refuses with that finding
	splitAnswer    string // reason for answering a split call with no-split
	reuseRepair    bool   // rebuild the previous repair after a replan
	varyFinding    bool   // each verifier refusal names a different defect
	findingLocator string // when set, scope c2's evidence to this file
	cannotMeet     string // when set, the first repair run ends with this report
	plans          int
	verifies       int
	repairs        []run.Request
	repairText     []string
	repairHead     []string
	verified       string
	verifiedRun    string
	pinnedAtRepair string
	candidate      string
	buildPieces    bool   // the last piece is a build piece too, so its stage is the one a repair returns to
	forkName       string // when set, every lane works in .forks/lanes/<lane>/<forkName>
	lands          int
}

func (s *verifyReturnSteps) lastSeat() string {
	if s.buildPieces {
		return "build"
	}
	return "edit"
}

func (s *verifyReturnSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.lands++
	if s.forkName != "" {
		// A fork candidate's history is the fork's own: the landing moves the patch branch,
		// which the fixture records without a merge into the root repository.
		fixtureLanding(s.t, s.f.storePath, c)
		return LandOutcome{Result: LandLanded}, nil
	}
	return s.workflowSteps.Land(ctx, c)
}

func (s *verifyReturnSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	laneDir := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(laneDir, WorktreeDir)
	if s.forkName != "" {
		target = filepath.Join(s.f.root, ".forks/lanes", req.LaneID, s.forkName)
	}
	brief, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	told := string(brief)
	if req.ResumePrompt != "" {
		told = req.ResumePrompt
	}
	report := "RESULT: done\n"
	commit := func(name string) error {
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a", name), req.RunID)
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "build "+name)
		return nil
	}
	commitRepair := func() {
		if s.candidate == "" {
			s.candidate = runGit(s.t, target, "rev-parse", "HEAD")
		}
		runGitEnv(s.t, target, fixedGitDates, "reset", "--hard", "-q", s.candidate)
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/repair.txt"), "repair")
		runGit(s.t, target, "add", ".")
		runGitEnv(s.t, target, fixedGitDates, "commit", "-qm", "repair")
	}
	switch {
	case req.NodeID == "plan":
		s.plans++
		if s.firstHead == "" {
			s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
		}
		if s.expanded {
			p1 := piece("one", "build", "write")
			p1["write_scope"] = []string{"tools/item-a/one.txt"}
			p2 := piece("two", s.lastSeat(), "write")
			p2["write_scope"] = []string{"tools/item-a/two.txt"}
			proposalArtifact(s.t, s.f.root, req.RunID, pieceProposal([]map[string]any{p1, p2}))
		}
	case req.NodeID == "verify":
		s.verifies++
		head := runGit(s.t, target, "rev-parse", "HEAD")
		verdict, reason := "done", "covered"
		if (s.verifies == 1 && !s.acceptFirst) || s.always {
			verdict, reason = "not-done", s.verdict
			s.verified, s.verifiedRun = head, req.RunID
			if s.varyFinding {
				defects := []string{"missing check", "wrong input", "stale output", "absent receipt", "wrong scope", "missing assertion"}
				defect := defects[(s.verifies-1)%len(defects)]
				reason = fmt.Sprintf("uncovered: %s\nReproduce: check --finding %q", defect, defect)
			}
		}
		producer := "node:work"
		if s.expanded {
			producer = "node:work/piece-one"
		}
		locator := producer
		if s.findingLocator != "" {
			locator = s.findingLocator
		}
		v := item.JudgeOutput{EvaluatedHead: head, EvaluatedTree: runGit(s.t, target, "rev-parse", head+"^{tree}"), Outcome: "pass", Verdicts: []item.JudgeEntry{
			{CriterionID: "c1", CriterionHash: item.CriterionHash("the first criterion of item-a"), Verdict: "done", ClaimClass: item.ClaimVerification, Reason: "covered", Evidence: []string{producer}},
			{CriterionID: "c2", CriterionHash: item.CriterionHash("second criterion"), Verdict: verdict, ClaimClass: item.ClaimVerification, Reason: reason, Evidence: []string{locator}},
		}}
		if verdict == "not-done" {
			v.Outcome = "fail"
		}
		raw, _ := json.Marshal(v)
		writeForkFile(s.t, filepath.Join(run.DurableDir(laneDir, req.RunID), "eval.output"), string(raw))
	case strings.Contains(told, "read the candidate commit this run starts from"):
		// The build step, returned with the verifier's findings.
		s.repairs = append(s.repairs, req)
		pinRepo := s.f.root
		if s.forkName != "" {
			pinRepo = filepath.Join(s.f.root, ".forks", "lanes", "lane-1", s.forkName)
		}
		if out, err := exec.Command("git", "-C", pinRepo, "rev-parse", "--verify", "-q", pinRef(s.verifiedRun)).Output(); err == nil {
			s.pinnedAtRepair = strings.TrimSpace(string(out))
		}
		s.repairText = append(s.repairText, told)
		s.repairHead = append(s.repairHead, runGit(s.t, target, "rev-parse", "HEAD"))
		if s.cannotMeet != "" && len(s.repairs) == 1 {
			report = s.cannotMeet
		} else if s.always {
			// Rebuild the same repair commit, so subsequent verdicts see the same
			// tree whether they repeat a finding or report a different one.
			commitRepair()
		} else {
			if err := commit("repair.txt"); err != nil {
				return run.Record{}, "", err
			}
		}
	case req.NodeID == "work" || strings.HasPrefix(req.NodeID, "work/piece-"):
		name := "work.txt"
		if strings.HasPrefix(req.NodeID, "work/piece-") {
			name = strings.TrimPrefix(req.NodeID, "work/piece-") + ".txt"
		}
		if s.reuseRepair {
			commitRepair()
		} else if err := commit(name); err != nil {
			return run.Record{}, "", err
		}
	case req.NodeID == "" && req.Seat == "design":
		// Split and repeated-finding escalations both use design runs without a workflow node.
		if s.splitAnswer != "" && strings.Contains(told, "Answer split call ") {
			report = "SPLIT-ANSWER: no-split\nREASON: " + s.splitAnswer + "\n" + report
		}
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

func verifyReturnFixture(t *testing.T, resume bool, steps func(*workflowSteps) *verifyReturnSteps) (*Loop, *verifyReturnSteps, refusalLoopFixture) {
	t.Helper()
	f, l, base := plannedFixture(t)
	writeForkFile(t, filepath.Join(f.root, "config/tillr/plan-guidance.md"), "cheap models")
	if resume {
		declareWorkerResumeFixture(t, l)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('item-a','c2','second criterion','not-done','verification-only')`)
		return err
	})
	l.cfg.Policy.Seats["design"] = "fixture"
	s := steps(base)
	l.cfg.Steps = s
	return l, s, f
}

func runVerifyReturn(t *testing.T, f refusalLoopFixture, l *Loop, s *verifyReturnSteps, until func() bool) {
	t.Helper()
	result := &LoopResult{}
	for i := 0; i < 60 && !until(); i++ {
		graphPass(t, l, result)
	}
	if !until() {
		fixtureRead(t, f, func(r *store.Reader) error {
			rows, _ := r.Query(`SELECT object_id, payload FROM events WHERE kind='drain.refusal'`)
			defer rows.Close()
			for rows.Next() {
				var id, p string
				_ = rows.Scan(&id, &p)
				if len(p) > 600 {
					p = p[:600]
				}
				t.Logf("refusal %s %s", id, p)
			}
			return nil
		})
		for _, p := range mustPlan(t, l) {
			t.Logf("plan: %+v reason=%s", p.decision.Action, p.decision.Reason)
		}
		t.Fatalf("did not finish: plans=%d verifies=%d repairs=%d gates=%d lands=%d runs=%+v", s.plans, s.verifies, len(s.repairs), s.gates, s.lands, s.runs)
	}
}

func storeCount(t *testing.T, f refusalLoopFixture, query string, args ...any) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error { return r.QueryRow(query, args...).Scan(&n) })
	return n
}

// A refused candidate goes back to the build step on the commit the verifier read, with the
// findings word for word, and lands with no second plan run. It holds for the unexpanded
// graph and for one the planner expanded into pieces, and for a build session that resumes
// and one that starts fresh on the candidate.
func TestVerifyNotDoneRepairedByBuildStep(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	for _, tc := range []struct {
		name             string
		expanded, resume bool
	}{
		{"unexpanded-fresh", false, false},
		{"unexpanded-resumed", false, true},
		{"expanded-fresh", true, false},
		{"expanded-resumed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, s, f := verifyReturnFixture(t, tc.resume, func(w *workflowSteps) *verifyReturnSteps {
				return &verifyReturnSteps{workflowSteps: w, expanded: tc.expanded, verdict: verifyFinding}
			})
			runVerifyReturn(t, f, l, s, func() bool { return s.lands >= 1 })
			if s.plans != 1 {
				t.Errorf("plans = %d, want 1", s.plans)
			}
			if s.verifies != 2 || s.gates != 1 || s.lands != 1 {
				t.Errorf("verifies=%d gates=%d lands=%d", s.verifies, s.gates, s.lands)
			}
			if len(s.repairs) != 1 {
				t.Fatalf("repair runs = %d, want 1", len(s.repairs))
			}
			if s.repairHead[0] != s.verified {
				t.Errorf("repair started at %s, not the verified candidate %s", s.repairHead[0], s.verified)
			}
			if !strings.Contains(s.repairText[0], "c2: "+verifyFinding) {
				t.Errorf("findings not word for word in the build brief: %q", s.repairText[0])
			}
			// An expanded graph has no single piece to resume: its inserted work stage
			// starts a session of its own, on the candidate.
			if got, want := s.repairs[0].SessionTurn, tc.resume && !tc.expanded; got != want {
				t.Errorf("SessionTurn = %v, want %v", got, want)
			}
			if got := s.repairs[0].NodeID; got != "work" {
				t.Errorf("repair node = %s, want work", got)
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='item.conflict' AND object_id='item-a'`); n != 0 {
				t.Errorf("conflicts = %d", n)
			}
		})
	}
}

// A real verifier hold releases the only lane, even though the refusal also
// records a session for the operator's eventual retry.
func TestVerifyTriageReleasesLaneForNextDispatch(t *testing.T) {
	l, s, f := verifyReturnFixture(t, true, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w, always: true, verdict: verifyFinding}
	})
	l.cfg.Lanes = []string{"lane-1"}
	runVerifyReturn(t, f, l, s, func() bool { return s.verifies == 3 })
	thirdHead, thirdRun := s.verified, s.verifiedRun
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='in-queue', workflow='planned-build@v1' WHERE item_id='item-b'`)
		return err
	})
	result := &LoopResult{}
	for i := 0; i < 8; i++ {
		var pending map[string]verifyRepeatedUnfixed
		fixtureRead(t, f, func(r *store.Reader) error {
			var err error
			pending, err = readPendingVerifyRepeatedUnfixedForItems(r, []string{"item-a"})
			return err
		})
		if _, ok := pending["item-a"]; ok {
			break
		}
		if i == 7 {
			t.Fatal("repeated finding did not escalate the item")
		}
		graphPass(t, l, result)
	}
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, itemFaultKind); n != 0 {
		t.Fatalf("unexpected ItemFault count = %d, want 0", n)
	}
	if got := runGit(t, f.root, "rev-parse", pinRef(thirdRun)); got != thirdHead {
		t.Fatalf("pin = %s, want held head %s", got, thirdHead)
	}
	if got, want := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD"), runGit(t, f.root, "rev-parse", TrunkRef); got != want {
		t.Fatalf("hold left lane at %s, want trunk %s", got, want)
	}
	if s.runs[len(s.runs)-1].ItemID != "item-b" {
		graphPass(t, l, result)
	}
	if got := s.runs[len(s.runs)-1]; got.ItemID != "item-b" && got.Seat != "design" {
		t.Fatalf("next dispatch = %+v, want item-b or design on lane-1", got)
	}
}

// Each verifier refusal names a different defect. The build step is returned the current
// verdict's finding with its reproduction command, not earlier verdicts (current verify
// findings are the verdict; see TestVerifyFeedbackKeepsOnlyUnansweredFindings).
func TestVerifyNotDoneReturnsThreeDistinctFindings(t *testing.T) {
	l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w, always: true, varyFinding: true}
	})
	runVerifyReturn(t, f, l, s, func() bool { return len(s.repairs) == 3 })
	if s.verifies != 3 || s.plans != 1 || s.gates != 0 {
		t.Fatalf("verifies=%d plans=%d gates=%d", s.verifies, s.plans, s.gates)
	}
	want := "c2: uncovered: stale output\nReproduce: check --finding " + fmt.Sprintf("%q", "stale output")
	if !strings.Contains(s.repairText[2], want) {
		t.Errorf("third return is missing %q", want)
	}
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, itemFaultKind); n != 0 {
		t.Fatalf("operator holds: %d", n)
	}
}

func TestVerifyNotDoneHoldsForRepeatedFileFindingOnSecondRefusal(t *testing.T) {
	l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w, always: true, verdict: verifyFinding, findingLocator: "file:tools/item-a/work.txt:1"}
	})
	runVerifyReturn(t, f, l, s, func() bool {
		return storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, verifyRepeatedUnfixedKind) == 1
	})
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, itemFaultKind); n != 0 {
		t.Fatalf("unexpected ItemFault count = %d, want 0", n)
	}
	if s.verifies != 2 || len(s.repairs) != 1 || s.verified == s.repairHead[0] {
		t.Fatalf("expected Signal A escalation on the second refusal despite an unrelated candidate change: verifies=%d repairs=%v", s.verifies, s.repairHead)
	}
}

func TestVerifyNotDoneHoldsForOperatorRetry(t *testing.T) {
	l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w, always: true, verdict: verifyFinding}
	})
	readEscalation := func() (verifyRepeatedUnfixed, bool) {
		t.Helper()
		var ru verifyRepeatedUnfixed
		var ok bool
		fixtureRead(t, f, func(r *store.Reader) error {
			pending, err := readPendingVerifyRepeatedUnfixedForItems(r, []string{"item-a"})
			ru, ok = pending["item-a"]
			return err
		})
		return ru, ok
	}
	runVerifyReturn(t, f, l, s, func() bool { _, ok := readEscalation(); return ok })
	ru, _ := readEscalation()
	if s.verifies != 3 || s.plans != 1 || len(s.repairs) != 2 || s.gates != 0 ||
		ru.RepeatedFinding != "c2: "+verifyFinding {
		t.Fatalf("ru=%+v verifies=%d plans=%d repairs=%d gates=%d", ru, s.verifies, s.plans, len(s.repairs), s.gates)
	}
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, itemFaultKind); n != 0 {
		t.Fatalf("Signal A also raised %d ItemFaults", n)
	}
	var designDec Decision
	for _, env := range mustPlan(t, l) {
		if env.decision.ItemID == "item-a" {
			designDec = env.decision
			break
		}
	}
	if designDec.Action != ActionDispatch || designDec.Seat != "design" || designDec.Reason != ReasonVerifyRepeatedUnfixed {
		t.Fatalf("expected automatic design dispatch with %s, got %+v", ReasonVerifyRepeatedUnfixed, designDec)
	}
	// Settle the design run with a diagnosis; it clears the escalation and resets the epoch.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, verifyRepeatedUnfixedClearedKind, "item", "item-a", struct{}{}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffectOn(tx, verifyTriageResetKind, "item", "item-a", struct{}{}, l.cfg.Now()); err != nil {
			return err
		}
		return appendEffect(tx, DesignRetryKind, "item-a", Retry{
			RetryID: "design-1", ItemID: "item-a", SupersedesRunID: ru.RunID, RequestedBy: "design",
			Reason: "revised the repair instruction", RequestedAt: l.cfg.Now(),
		}, l.cfg.Now())
	})
	if _, ok := readEscalation(); ok {
		t.Fatal("design settlement did not clear Signal A escalation")
	}
	// Rebuild the same repair after the replan so later attempts test reuse, not a new donor.
	s.reuseRepair = true
	s.splitAnswer = "one invariant spans the repair"
	var call *item.SplitCall
	runVerifyReturn(t, f, l, s, func() bool {
		call = readPendingSplitCall(t, f, "item-a")
		return call != nil
	})
	if s.verifies != 3 || call.RunID != attemptRunID("item-a", 4)+"-n2" ||
		call.BaseSHA != s.firstHead || call.DonorSHA != ru.HeadSHA || call.DonorRef != pinRef(call.RunID) ||
		len(call.Signals) != 1 || call.Signals[0].Signal != item.SplitSignalS12 ||
		call.Signals[0].Attempt != 4 || call.Signals[0].Files != 2 || call.Signals[0].AddedLines != 2 {
		t.Fatalf("attempt-four pre-verify call = %+v, verifies=%d, want S12 on the rebuilt repair", call, s.verifies)
	}
	runsAtSplit := len(s.runs)
	runVerifyReturn(t, f, l, s, func() bool { return s.verifies >= 4 })
	postResetVerify := s.verifiedRun
	afterSplit := s.runs[runsAtSplit:]
	if len(afterSplit) != 2 || afterSplit[0].Seat != "design" || afterSplit[1].NodeID != "verify" || s.verified != call.DonorSHA {
		t.Fatalf("after split: runs=%+v verified=%s, want design answer then verify on donor %s", afterSplit, s.verified, call.DonorSHA)
	}
	if _, ok := readEscalation(); ok {
		t.Fatal("first refusal after design settlement escalated immediately")
	}
	runVerifyReturn(t, f, l, s, func() bool { _, ok := readEscalation(); return ok })
	if next, ok := readEscalation(); !ok || s.verifies <= 4 || next.PreviousRunID != postResetVerify ||
		next.RunID != s.verifiedRun || next.HeadSHA != call.DonorSHA || next.RepeatedFinding != ru.RepeatedFinding {
		t.Fatalf("after design settlement escalation=%+v verifies=%d, want repeat of %s on donor %s", next, s.verifies, postResetVerify, call.DonorSHA)
	}
	if n := storeCount(t, f, `SELECT COUNT(*) FROM split_calls WHERE item_id='item-a'`); n != 1 {
		t.Fatalf("split_calls = %d, want only the attempt-four call", n)
	}
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='drain.refusal' AND json_extract(payload,'$.item_id')='item-a' AND json_extract(payload,'$.step')='verify-not-done'`); n != s.verifies+1 {
		t.Fatalf("refusal history has %d events, want %d verifier refusals and the attempt-4 S12 refusal", n, s.verifies)
	}
}

func readPendingSplitCall(t *testing.T, f refusalLoopFixture, itemID string) *item.SplitCall {
	t.Helper()
	var call *item.SplitCall
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		call, err = item.PendingSplitCall(r, itemID)
		return err
	})
	return call
}

// A finding that says the plan was wrong starts the plan step again, as today.
func TestVerifyPlanWrongFindingRunsPlanAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	for _, reason := range []string{"plan-wrong: the pieces cannot cover c2", "  PLAN-Wrong: shout"} {
		t.Run(strings.TrimSpace(reason)[:10], func(t *testing.T) {
			l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
				return &verifyReturnSteps{workflowSteps: w, expanded: true, verdict: reason}
			})
			runVerifyReturn(t, f, l, s, func() bool { return s.lands >= 1 })
			if s.plans != 2 || len(s.repairs) != 0 {
				t.Errorf("plans=%d repairs=%d, want 2 and 0", s.plans, len(s.repairs))
			}
		})
	}
}

// A builder that cannot meet the findings within the plan sends the item back to plan.
func TestBuilderCannotMeetFindingsRunsPlanAgain(t *testing.T) {
	for name, report := range map[string]string{
		"definition": "OBSTACLE: definition\nCRITERIA: c2\nEVIDENCE: Plan-Wrong: the piece cannot hold it\nRESULT: blocked\n",
		"line":       "PLAN-WRONG: the plan cut the work wrongly\nRESULT: blocked\n",
	} {
		t.Run(name, func(t *testing.T) {
			l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
				return &verifyReturnSteps{workflowSteps: w, verdict: verifyFinding, cannotMeet: report}
			})
			runVerifyReturn(t, f, l, s, func() bool { return s.lands >= 1 })
			if s.plans != 2 || len(s.repairs) != 1 {
				t.Errorf("plans=%d repairs=%d, want 2 and 1", s.plans, len(s.repairs))
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='drain.refusal' AND json_extract(payload,'$.step')=?`, RefusalPlanWrong); n != 1 {
				t.Errorf("plan-wrong refusals = %d", n)
			}
		})
	}
}

// offerColdLane runs passes until the first verify has refused the candidate, then offers
// only lane-2, which has no worktree of its own: the build step the refusal returns to has
// to be cut there from the pinned candidate.
func offerColdLane(t *testing.T, f refusalLoopFixture, l *Loop, s *verifyReturnSteps) {
	t.Helper()
	result := &LoopResult{}
	for i := 0; i < 40 && s.verifies < 1; i++ {
		graphPass(t, l, result)
	}
	if s.verifies != 1 || len(s.repairs) != 0 {
		t.Fatalf("verifies=%d repairs=%d before the lane change", s.verifies, len(s.repairs))
	}
	l.cfg.Lanes = []string{"lane-2"}
	cold := filepath.Join(f.laneRoot, "lane-2", WorktreeDir)
	_, _ = exec.Command("git", "-C", f.root, "worktree", "remove", "--force", cold).CombinedOutput()
	if err := os.RemoveAll(filepath.Join(f.laneRoot, "lane-2")); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "worktree", "prune")
}

// When the lane that held the candidate is unavailable, the returned build step runs on
// another lane that has never been staged, starts on the candidate the verifier read, keeps
// the graph (the inserted work stage included), and still lands with one plan run.
func TestVerifyReturnOnColdSecondLane(t *testing.T) {
	for _, expanded := range []bool{false, true} {
		t.Run(fmt.Sprintf("expanded=%v", expanded), func(t *testing.T) {
			l, s, f := verifyReturnFixture(t, true, func(w *workflowSteps) *verifyReturnSteps {
				return &verifyReturnSteps{workflowSteps: w, expanded: expanded, verdict: verifyFinding}
			})
			offerColdLane(t, f, l, s)
			if _, err := os.Stat(filepath.Join(f.laneRoot, "lane-2", WorktreeDir)); err == nil {
				t.Fatal("lane-2 still has a worktree")
			}
			runVerifyReturn(t, f, l, s, func() bool { return s.lands >= 1 })
			if s.plans != 1 || len(s.repairs) != 1 {
				t.Fatalf("plans=%d repairs=%d, want 1 and 1", s.plans, len(s.repairs))
			}
			if got := s.repairs[0].LaneID; got != "lane-2" {
				t.Errorf("repair lane = %s, want lane-2", got)
			}
			if s.repairs[0].SessionTurn {
				t.Errorf("a session on another lane was resumed")
			}
			if s.repairHead[0] != s.verified {
				t.Errorf("repair started at %s, not the verified candidate %s", s.repairHead[0], s.verified)
			}
			if !strings.Contains(s.repairText[0], "c2: "+verifyFinding) {
				t.Errorf("findings not word for word: %q", s.repairText[0])
			}
			if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind='drain.started' AND json_extract(payload,'$.decision.worker_session_reason')='lane-unavailable'`); n < 1 {
				t.Errorf("no dispatch recorded worker_session_reason lane-unavailable")
			}
		})
	}
}

// A fork-series candidate is pinned in its source fork, and the build step
// fetches it into another lane's fork checkout at the verified commit.
func TestVerifyAndNotDoneRefusalPromptLines(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "workflows", "planned-build@v1.json"))
	if err != nil {
		t.Fatalf("read planned-build@v1.json: %v", err)
	}
	var wf Workflow
	if err := json.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("unmarshal planned-build@v1.json: %v", err)
	}
	var verifyPrompt string
	for _, st := range wf.Stages {
		if st.ID == "verify" {
			verifyPrompt = st.Prompt
			break
		}
	}
	if !strings.Contains(verifyPrompt, "Check every criterion and report all findings together in one pass; do not stop at the first finding.") {
		t.Fatalf("verify prompt missing all-findings-in-one-pass instruction: %q", verifyPrompt)
	}

	brief := returnedBrief(ReturnedEnding{
		RunID:         "run-prev",
		Cause:         RefusalVerifyNotDone,
		Detail:        "c1: run go test ./pkg -run TestFoo",
		WorkerSession: &WorkerSession{Workflow: &wf},
	})
	if !strings.Contains(brief, "run the command the verifier named, and show the output, before calling land again") {
		t.Fatalf("verify-not-done returnedBrief missing command/output/land instruction:\n%s", brief)
	}
}

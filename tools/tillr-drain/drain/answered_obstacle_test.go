package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAnsweredObstacleRepeat(t *testing.T) {
	for _, tc := range []struct {
		name, kind, first, next, waiter string
		repeated                        bool
	}{
		{"definition/tillr-watch-distinct-evidence", "definition", "CRITERIA: c1\nEVIDENCE: the design doesn't say how status distinguishes a killed watcher from an idle one", "CRITERIA: c1\nEVIDENCE: launch examples omit required --store and --rules", "design", false},
		{"definition/different-criteria", "definition", "CRITERIA: c1\nEVIDENCE: first count", "CRITERIA: c2\nEVIDENCE: first count", "design", false},
		{"definition/repeated-evidence", "definition", "CRITERIA: c1\nEVIDENCE: first count", "CRITERIA: c1\nEVIDENCE: first\n  count", "drain", true},
		{"owner/repeated-question", "owner", "QUESTION: publish the branch?", "QUESTION: publish the branch?", "design", true},
		{"owner/different-question", "owner", "QUESTION: publish the branch?", "QUESTION: publish the other branch?", "design", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
			ctx := context.Background()
			report := func(fields string) string { return "OBSTACLE: " + tc.kind + "\n" + fields + "\nRESULT: blocked" }
			settleReport(t, f, l, work, report(tc.first))
			c, ok := conflictOf(t, f, "item-a")
			if !ok || c.WaitingOn != "design" {
				t.Fatalf("first obstacle: %+v", c)
			}
			path := filepath.Join(f.root, c.BodyRef)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, path, "# Keep the criterion\n\nThe original criterion still applies.\n\n"+string(original))
			runGit(t, f.root, "add", c.BodyRef)
			runGit(t, f.root, "commit", "-qm", "explain the criterion")
			head := runGit(t, f.root, "rev-parse", TrunkRef)
			if err := l.recordBlockAnswer(ctx, Candidate{ItemID: "item-a", HeadSHA: head, BlockConflict: &c}); err != nil {
				t.Fatal(err)
			}
			p := decisionFor(t, l, "item-a")
			claimed, nextWork, err := l.applyPlan(ctx, p, head, l.cfg.Now())
			if err != nil || !claimed {
				t.Fatalf("claim worker after answer: %v %v (%+v)", claimed, err, p.decision)
			}
			settleReport(t, f, l, nextWork, report(tc.next))
			l.cfg.Policy.Seats["design"] = "fixture"
			next, _ := conflictOf(t, f, "item-a")
			if tc.waiter == "design" || tc.waiter == "drain" {
				if next.Status != "raised" || next.WaitingOn != "design" || (strings.Contains(next.Text, repeatedObstacleMarker) != tc.repeated) {
					t.Fatalf("new obstacle not raised for design: %+v", next)
				}
			} else if next.Status != tc.waiter || next.WaitingOn != tc.waiter || !strings.Contains(next.Text, "Held for the "+tc.waiter) || !strings.Contains(next.Text, report(tc.first)) || !strings.Contains(next.Text, report(tc.next)) {
				t.Fatalf("repeat not held with both reports: %+v", next)
			}
			d := decisionFor(t, l, "item-a").decision
			if tc.waiter == "design" {
				if d.Action != ActionDispatch || d.Seat != "design" {
					t.Fatalf("different obstacle should dispatch design: %+v", d)
				}
			} else if tc.waiter == "drain" {
				if d.Action != ActionHold || d.Reason != ReasonSettleFailed {
					t.Fatalf("repeat should hold on typed drain diagnosis: %+v", d)
				}
			} else if d.Action != ActionHold || d.Seat != tc.waiter {
				t.Fatalf("repeat must hold for %s: %+v", tc.waiter, d)
			}
			s := openFixture(t, f.storePath)
			defer s.Close()
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				faultsMap, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				fault, faulted := faultsMap["item-a"]
				if tc.waiter == "drain" && (!faulted || fault.Reason != ReasonSettleFailed) {
					t.Fatalf("repeated mechanical obstacle fault = (%v, %+v), want typed settlement fault", faulted, fault)
				}
				if tc.waiter != "drain" && faulted {
					t.Fatalf("unexpected item fault recorded: %+v", fault)
				}
				answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
				if err != nil {
					return err
				}
				mover := answer.Rows[0].Mover
				if tc.waiter != "drain" && !strings.HasSuffix(mover, "; answered obstacles: 1") {
					t.Fatalf("answer count missing from why: %s", mover)
				}
				if tc.repeated && tc.waiter != "design" && tc.waiter != "drain" && (!strings.HasPrefix(mover, tc.waiter+";") || !strings.Contains(mover, collapseSingleLine(report(tc.first))) || !strings.Contains(mover, collapseSingleLine(report(tc.next)))) {
					t.Fatalf("why does not show both reports and the next actor: %s", mover)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDesignAnswerReachesNewAndResumedBuilderBrief(t *testing.T) {
	ctx := context.Background()
	template := filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")

	requestFixture := func(t *testing.T) (refusalLoopFixture, *Loop, string, string) {
		t.Helper()
		f := newRefusalLoopFixtureWithLanes(t, 1)
		steps := &obstacleSteps{recordingSteps: &recordingSteps{}}
		stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: template}
		l := f.loop(t, steps, stager)
		stager.Now = l.cfg.Now
		l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: "fixture"}}
		l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
		holdWALKeeper(t, f.storePath)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		runGit(t, f.root, "update-ref", GreenRef, base)
		var itemID string
		fixtureWrite(t, f, func(tx *store.Tx) error {
			env, err := item.FileRequest(ctx, tx, item.RequestFiling{
				Title:       "Request needing design clarification",
				Words:       []byte("Clarify the API contract and implement it. Reduce fixture cost. Measure total suite CPU."),
				Criteria:    []string{"API contract is implemented"},
				Workflow:    item.SingleWorkerWorkflow,
				Ordinary:    true,
				Destination: item.Destination{To: "first"},
				By:          "operator",
				Via:         "cli",
				At:          l.cfg.Now(),
			})
			if err != nil {
				return err
			}
			itemID = env.ID
			return nil
		})
		return f, l, itemID, base
	}

	t.Run("filed-request/new-session", func(t *testing.T) {
		f, l, itemID, base := requestFixture(t)

		// First builder run raises a definition obstacle on the filed request.
		p1 := decisionFor(t, l, itemID)
		claimed, work1, err := l.applyPlan(ctx, p1, base, l.cfg.Now())
		if err != nil || !claimed {
			t.Fatalf("claim first builder: %v %v (%+v)", claimed, err, p1.decision)
		}
		settleReport(t, f, l, work1, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: API contract is unspecified\nRESULT: blocked")
		c, ok := conflictOf(t, f, itemID)
		if !ok || c.WaitingOn != "design" || c.BodyRef != "" {
			t.Fatalf("first obstacle conflict: %+v (%v)", c, ok)
		}

		// Design run lands a record under docs/design/.
		docRel := "docs/design/api-contract.md"
		docPath := filepath.Join(f.root, docRel)
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, docPath, "# API Contract\n\n## Settled API behavior\n\nReturn 200 with JSON.\n")
		runGit(t, f.root, "add", docRel)
		runGit(t, f.root, "commit", "-qm", "docs: settle API contract")
		head := runGit(t, f.root, "rev-parse", TrunkRef)
		c.DesignRunID = "run-design-1"
		c.CitedDecisions = []item.CitedDecision{{ID: "R-DFD1", Authority: "owner", Source: "docs/design/drain-test-fixture-diet.md#R-DFD1", Summary: "Keep boundary assertions and measure cold suite CPU outside the lane timeout."}}
		if err := l.recordBlockAnswer(ctx, Candidate{ItemID: itemID, RunID: c.DesignRunID, BaseSHA: base, HeadSHA: head, BlockConflict: &c}); err != nil {
			t.Fatal(err)
		}

		fixtureWrite(t, f, func(tx *store.Tx) error {
			for i, reading := range []item.AmendmentReading{
				{Quote: "Reduce fixture cost.", Reading: "Keep real boundary assertions while converting pure transitions."},
				{Quote: "Measure total suite CPU.", Reading: "Whole-suite CPU is a separate measurement, outside this lane."},
			} {
				stmt, err := json.Marshal(item.AmendmentStatement{
					Reasons:  []item.AmendmentReason{{Flaw: "F1", Evidence: "R-DFD1"}},
					Readings: []item.AmendmentReading{reading},
					Criteria: map[string]item.AmendmentCriterion{"c5": {Action: item.AmendActionKeep}},
				})
				if err != nil {
					return err
				}
				if _, err := item.RecordAmendment(ctx, tx, item.AmendmentInput{ItemID: itemID, DesignRunID: []string{"run-amend-1", "run-amend-2"}[i], Statement: stmt, At: l.cfg.Now()}); err != nil {
					return err
				}
			}
			return nil
		})
		// Next builder runs in a new session: its staged brief must carry the landed design record's path and heading.
		p2 := decisionFor(t, l, itemID)
		if p2.decision.Action != ActionDispatch || p2.decision.Reason != ReasonConflictAnswered || p2.decision.RunRequest.SessionTurn {
			t.Fatalf("expected new builder dispatch after design answer, got %+v", p2.decision)
		}
		claimed, work2, err := l.applyPlan(ctx, p2, head, l.cfg.Now())
		if err != nil || !claimed {
			t.Fatalf("claim second builder: %v %v", claimed, err)
		}
		if err := l.cfg.Stage.Stage(ctx, StageSpec{
			ItemID:     itemID,
			LaneID:     p2.decision.LaneID,
			RunID:      p2.decision.RunRequest.RunID,
			Backend:    p2.decision.RunRequest.Backend,
			WorkingDir: p2.decision.RunRequest.WorkingDir,
			BaseSHA:    head,
		}); err != nil {
			t.Fatal(err)
		}
		briefPath := filepath.Join(l.laneDirPath(p2.decision.LaneID), BriefFile)
		rawBrief, err := os.ReadFile(briefPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := probePreflight(t, briefPath); err != nil {
			t.Fatalf("preflight rejected brief with Design answers: %v", err)
		}
		brief := string(rawBrief)
		for _, want := range []string{"## Design answers", docRel, "# API Contract"} {
			if !strings.Contains(brief, want) {
				t.Fatalf("new builder brief missing %q:\n%s", want, brief)
			}
		}

		for _, want := range []string{"Whole-suite CPU is a separate measurement", "Keep real boundary assertions", "**R-DFD1**", "The saved request below is provenance"} {
			if i := strings.Index(brief, want); i < 0 || i > strings.Index(brief, "## Saved request words") {
				t.Fatalf("effective brief missing %q before provenance:\n%s", want, brief)
			}
		}
		if !strings.HasSuffix(brief, "Measure total suite CPU.") {
			t.Fatal("original request bytes were not retained")
		}

		// If the next builder still raises the same obstacle after the design answer,
		// the drain records a typed diagnosis fault instead of parking it on a person.
		settleReport(t, f, l, work2, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: API contract is unspecified\nRESULT: blocked")
		next, ok := conflictOf(t, f, itemID)
		if !ok || next.Status != "raised" || next.WaitingOn != "design" || !strings.Contains(next.Text, repeatedObstacleMarker) {
			t.Fatalf("repeated obstacle not routed to diagnosis: %+v", next)
		}
		d := decisionFor(t, l, itemID).decision
		if d.Action != ActionHold || d.Reason != ReasonSettleFailed {
			t.Fatalf("expected typed drain hold, got %+v", d)
		}
		s := openFixture(t, f.storePath)
		defer s.Close()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			faultsMap, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			if fault, ok := faultsMap[itemID]; !ok || fault.Reason != ReasonSettleFailed {
				t.Fatalf("repeated obstacle fault = (%v, %+v), want typed settlement diagnosis", ok, fault)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("filed-request/resumed-obstacle-call-restages-and-replaces-stale-check-answer", func(t *testing.T) {
		f, l, itemID, base := requestFixture(t)
		declareWorkerResumeFixture(t, l)

		p1 := decisionFor(t, l, itemID)
		claimed, work1, err := l.applyPlan(ctx, p1, base, l.cfg.Now())
		if err != nil || !claimed {
			t.Fatalf("claim first builder: %v %v", claimed, err)
		}
		laneDir := l.laneDirPath("lane-1")
		if err := os.MkdirAll(laneDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("44444444-4444-4444-8444-444444444444\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(base+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(laneDir, FenceFile), []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
		candidatePath := filepath.Join(l.laneTarget("lane-1"), "candidate.txt")
		writeForkFile(t, candidatePath, "preserved build work\n")
		runGit(t, l.laneTarget("lane-1"), "add", "candidate.txt")
		runGit(t, l.laneTarget("lane-1"), "commit", "-qm", "build: preserve work before design answer")
		candidate := runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
		settleReport(t, f, l, work1, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: API contract is unspecified\nRESULT: blocked")
		c, ok := conflictOf(t, f, itemID)
		if !ok || c.WaitingOn != "design" {
			t.Fatalf("first obstacle: %+v", c)
		}
		if c.ObjectorHeadSHA != candidate {
			t.Fatalf("conflict objector head = %s, want preserved candidate %s", c.ObjectorHeadSHA, candidate)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendLandingCallEvent(tx, callOffered, "call-req-def", landingCall{
				landingOffer: landingOffer{CallID: "call-req-def", Tool: "obstacle", Base: base, Transcript: filepath.Join(laneDir, "def.jsonl")},
				ItemID:       itemID,
				RunID:        c.RunID,
				SessionID:    "44444444-4444-4444-8444-444444444444",
				RunLog:       filepath.Join(laneDir, c.RunID+".log"),
				Worktree:     l.laneTarget("lane-1"),
				Capability:   run.EndingCallSuspends,
				Tool:         "obstacle",
			}, l.cfg.Now())
		})
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendLandingCallEvent(tx, callAnswered, "call-req-def", landingAnswer{
				CallID: "call-req-def",
				Kind:   "judge-refused",
				Text:   "Check run from the pre-answer check contradicted settled policy.",
			}, l.cfg.Now())
		})

		docRel := "docs/design/resumed-answer.md"
		docPath := filepath.Join(f.root, docRel)
		if err := os.MkdirAll(filepath.Dir(docPath), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, docPath, "# Resumed Answer\n\n## Chosen contract\n\nReturn 201.\n")
		runGit(t, f.root, "add", docRel)
		runGit(t, f.root, "commit", "-qm", "docs: add resumed answer")
		head := runGit(t, f.root, "rev-parse", TrunkRef)
		c.DesignRunID = "run-design-resumed"
		// This answer was committed on trunk, not on the objector's design branch.
		if err := l.recordBlockAnswer(ctx, Candidate{ItemID: itemID, RunID: c.DesignRunID, BaseSHA: base, HeadSHA: head, BlockConflict: &c, ConflictAnswerOnTrunk: true}); err != nil {
			t.Fatal(err)
		}

		nextPlan := decisionFor(t, l, itemID)
		if !nextPlan.decision.RunRequest.SessionTurn || nextPlan.decision.Reason != ReasonConflictAnswered {
			t.Fatalf("expected resumed build turn for answered obstacle, got %+v", nextPlan.decision)
		}
		if claimed, _, err := l.applyPlan(ctx, nextPlan, head, l.cfg.Now()); err != nil || !claimed {
			t.Fatalf("apply answered turn: %v %v", claimed, err)
		}
		// Exercise a later write node: its ordinary continuation logic would otherwise
		// turn Continue back on after the resumed-session freshness check.
		nextPlan.decision.Workflow = &Workflow{Name: "planned-build", Version: 1, Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only"},
			{ID: "test-write", Kind: "agent", Seat: "test-write", Access: "write"},
		}}
		nextPlan.decision.NodeIndex = 1
		l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: template, Now: l.cfg.Now}
		staged, err := l.stageDispatches(ctx, []Decision{nextPlan.decision}, head, &LoopResult{})
		if err != nil || len(staged) != 1 {
			t.Fatalf("stage answered turn: %v %+v", err, staged)
		}
		next := staged[0]
		stagedHead := runGit(t, l.laneTarget(next.LaneID), "rev-parse", "HEAD")
		if got := runGit(t, l.laneTarget(next.LaneID), "merge-base", "--is-ancestor", head, stagedHead); got != "" {
			t.Fatalf("resumed conflict answer staged lane at %s without landed answer %s", stagedHead, head)
		}
		if got := runGit(t, l.laneTarget(next.LaneID), "show", stagedHead+":candidate.txt"); got != "preserved build work" {
			t.Fatalf("replayed candidate content = %q", got)
		}
		if got := l.laneFile(next.LaneID, BaseSHAFile); got != head {
			t.Fatalf("resumed conflict answer recorded base %s, want %s", got, head)
		}
		raw, err := os.ReadFile(filepath.Join(run.DurableDir(laneDir, next.RunRequest.RunID), landingAnswerFile))
		if err != nil {
			t.Fatal(err)
		}
		var ans landingAnswer
		if err := json.Unmarshal(raw, &ans); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Design answer commit:", docRel, "# Resumed Answer"} {
			if !strings.Contains(ans.Text, want) {
				t.Fatalf("resumed obstacle answer missing %q:\n%s", want, ans.Text)
			}
		}
		if strings.Contains(ans.Text, "pre-answer check") {
			t.Fatalf("resumed obstacle answer re-delivered stale contradiction log:\n%s", ans.Text)
		}
	})

	t.Run("next-actor-build/new-session", func(t *testing.T) {
		f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
		l.cfg.Policy.Seats["design"] = "fixture"
		settleReport(t, f, l, work, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: unclear helper\nRESULT: blocked")
		c, ok := conflictOf(t, f, "item-a")
		if !ok || c.WaitingOn != "design" {
			t.Fatalf("first obstacle: %+v", c)
		}
		designDecision := Decision{
			ItemID:        "item-a",
			BlockConflict: &c,
			RunRequest:    &run.Request{RunID: "run-design-obj"},
		}
		if err := l.reportedBlock(ctx, designDecision, "Use the existing helper in foo.go.\nNEXT-ACTOR: build\nRESULT: blocked\n"); err != nil {
			t.Fatal(err)
		}
		guidance, err := itemGuidanceBrief(ctx, f.storePath, "item-a", f.root)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"## Design answers", "Use the existing helper in foo.go."} {
			if !strings.Contains(guidance, want) {
				t.Fatalf("new builder guidance missing %q:\n%s", want, guidance)
			}
		}
	})
}

func TestLandedDesignRecordLogLineDoesNotSayItemLanded(t *testing.T) {
	ctx := context.Background()
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	settleReport(t, f, l, work, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: unclear\nRESULT: blocked")
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.WaitingOn != "design" {
		t.Fatalf("first obstacle: %+v", c)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	path := filepath.Join(f.root, c.BodyRef)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	prevBranch := runGit(t, f.root, "rev-parse", "--abbrev-ref", "HEAD")
	// The design-record candidate sits on its own branch ahead of trunk, so Verify has a non-empty diff.
	runGit(t, f.root, "checkout", "-q", "-b", "design-candidate", base)
	writeForkFile(t, path, "# Clarified\n\n"+string(original))
	runGit(t, f.root, "add", c.BodyRef)
	runGit(t, f.root, "commit", "-qm", "docs: clarify item-a")
	head := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", prevBranch)
	laneWT := l.laneTarget("lane-1")
	if err := os.MkdirAll(filepath.Dir(laneWT), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(laneWT); os.IsNotExist(err) {
		runGit(t, f.root, "worktree", "add", "--detach", laneWT, head)
	} else {
		runGit(t, laneWT, "reset", "--hard", head)
	}

	var report bytes.Buffer
	l.cfg.Report = &report
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), "run-design-1", "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, "run-design-1", pendingWork{
			Decision: Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "design", RunRequest: &run.Request{RunID: "run-design-1", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	cand := Candidate{
		ItemID:        "item-a",
		LaneID:        "lane-1",
		RunID:         "run-design-1",
		Worktree:      laneWT,
		BaseSHA:       base,
		HeadSHA:       head,
		BlockConflict: &c,
	}
	c.ObjectorHeadSHA = ""
	var res LoopResult
	stop, landed, err := l.Verify(ctx, cand, &res, nil)
	if err != nil || stop != "" || !landed {
		s := openFixture(t, f.storePath)
		defer s.Close()
		var faultsMap map[string]ItemFault
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			faultsMap, _ = ReadItemFaults(r)
			return nil
		})
		t.Fatalf("Verify design candidate = (%q, %v, %v), want landed; faults=%+v; report:\n%s", stop, landed, err, faultsMap, report.String())
	}
	got := report.String()
	if !strings.Contains(got, "loop: landed design record for item-a ("+head+")") {
		t.Fatalf("expected design record log line, got:\n%s", got)
	}
	if strings.Contains(got, "loop: landed item-a") {
		t.Fatalf("design record log line must not say item landed:\n%s", got)
	}
}

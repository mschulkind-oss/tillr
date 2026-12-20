package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestVerifyFeedbackKeepsOnlyUnansweredFindings(t *testing.T) {
	l, _, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w}
	})
	ctx := context.Background()
	old := &verifyFeedback{Findings: []verifyFindingRecord{
		{Criterion: "c1", Reason: "answered", Snapshot: "same"},
		{Criterion: "c2", Reason: "repeat\nReproduce: run a check", Snapshot: "same"},
	}}
	if err := appendJudgment(ctx, f.storePath, RefusalKind, "run", "earlier", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, VerifyFeedback: old,
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	current := &verifyFeedback{Passed: []string{"c1"}, Findings: []verifyFindingRecord{
		{Criterion: "c2", Reason: "remaining current finding", Snapshot: "same"},
		{Criterion: "c3", Reason: "new", Snapshot: "another"},
	}}
	check := func(wantRepeat string) {
		t.Helper()
		fixtureRead(t, f, func(r *store.Reader) error {
			detail, repeat, err := collectVerifyFeedback(r, "item-a", "latest", "writer", current)
			if err == nil && (detail != "c2: remaining current finding\nc3: new" || repeat != wantRepeat) {
				t.Fatalf("detail=%q repeat=%q, wanted only the current c2 and c3, repeat=%q", detail, repeat, wantRepeat)
			}
			return err
		})
	}
	check("") // A verifier cannot convict a writer who was not given this finding.
	if err := appendJudgment(ctx, f.storePath, dispatchStartedKind, "run", "writer", pendingWork{
		Decision: Decision{Returned: &ReturnedEnding{Cause: RefusalVerifyNotDone, RunID: "earlier", Detail: old.Findings[1].Text()}},
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	check("") // A reworded current finding replaces, rather than repeats, the old text.
	current.Findings[0].Snapshot = "changed"
	check("")
}

func TestCountedVerifyHoldIsReleasedAfterUpgrade(t *testing.T) {
	l, s, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w, verdict: verifyFinding}
	})
	runVerifyReturn(t, f, l, s, func() bool { return s.verifies == 1 })
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// The historical payload, as recorded by the old count rule.
		return l.recordItemFaultTx(tx, ItemFault{ItemID: "item-a", RunID: s.verifiedRun, LaneID: "lane-1",
			Reason: reasonVerifyTriage, Detail: "Three verifier refusals: old evidence"})
	})
	runVerifyReturn(t, f, l, s, func() bool { return s.lands == 1 })
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, itemFaultClearedKind); n != 1 {
		t.Fatalf("count-only holds cleared: %d, want 1", n)
	}
}

func TestVerifyFindingSnapshotUsesCitedContent(t *testing.T) {
	f, l, _ := plannedFixture(t)
	ctx := context.Background()
	commit := func(path, text string) string {
		writeForkFile(t, f.root+"/"+path, text)
		runGit(t, f.root, "add", path)
		runGit(t, f.root, "commit", "-qm", "change "+path)
		return runGit(t, f.root, "rev-parse", "HEAD^{tree}")
	}
	a := commit("cited.txt", "original")
	b := commit("unrelated.txt", "unrelated change")
	c := commit("cited.txt", "possible repair")
	snapshot := func(tree string, evidence ...string) string {
		return l.verifyFindingSnapshot(ctx, Candidate{Worktree: f.root}, tree, evidence)
	}
	first := snapshot(a, "file:cited.txt:1")
	if first == "" || first != snapshot(b, "file:cited.txt:2") || first == snapshot(c, "path:./cited.txt") {
		t.Fatal("snapshot did not follow the cited blob across unrelated and relevant changes")
	}
	if first := snapshot(a, "node:work"); first == "" || first == snapshot(b, "node:work") {
		t.Fatal("unscoped evidence did not compare the whole candidate tree")
	}
}

// Assert the historical JSON can still be loaded without a structured snapshot.
func TestLegacyVerifyFeedbackIsReturnedVerbatim(t *testing.T) {
	l, _, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w}
	})
	detail := "c1: old finding\nReproduce: old command"
	if err := appendJudgment(context.Background(), f.storePath, RefusalKind, "run", "legacy", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, Detail: detail,
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		got, repeat, err := collectVerifyFeedback(r, "item-a", "new", "writer", &verifyFeedback{})
		if err == nil && (got != detail || repeat != "") {
			t.Fatalf("detail=%q repeat=%q", got, repeat)
		}
		return err
	})
}

func TestSignalATriggersOnConsecutiveNotFixedEvenWhenSnapshotChanged(t *testing.T) {
	l, _, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w}
	})
	ctx := context.Background()
	prev := &verifyFeedback{Findings: []verifyFindingRecord{
		{Criterion: "c2", Reason: "old finding text", Snapshot: "snap-1"},
	}}
	if err := appendJudgment(ctx, f.storePath, RefusalKind, "run", "verify-1", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, VerifyFeedback: prev,
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	curr := &verifyFeedback{
		Findings: []verifyFindingRecord{
			{Criterion: "c2", Reason: "reworded finding text", Snapshot: "snap-2"},
		},
		EarlierFindingFates: item.EarlierFindingFates{
			{CriterionID: "c2", Finding: "old finding text", Paths: []string{"file:tools/item-a/work.txt:1"}, Fate: "not-fixed"},
		},
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		_, repeat, signalA, err := collectVerifyFeedbackAndSignalA(r, "item-a", "verify-2", "writer-2", curr)
		if err != nil {
			return err
		}
		if repeat == "" || signalA == nil {
			t.Fatalf("expected Signal A to trigger even with changed snapshot, got repeat=%q signalA=%+v", repeat, signalA)
		}
		if signalA.PreviousRunID != "verify-1" || signalA.RunID != "verify-2" {
			t.Fatalf("signalA runs = (%q, %q), want (verify-1, verify-2)", signalA.PreviousRunID, signalA.RunID)
		}
		if signalA.PreviousVerdict == nil || signalA.CurrentVerdict == nil || len(signalA.NotFixedFates) != 1 {
			t.Fatalf("signalA missing verdicts or not-fixed fates: %+v", signalA)
		}
		return nil
	})

	// If c2 was not not-done in the immediately preceding verify round, Signal A must not trigger.
	if err := appendJudgment(ctx, f.storePath, RefusalKind, "run", "verify-2", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, VerifyFeedback: &verifyFeedback{
			Passed:   []string{"c2"},
			Findings: []verifyFindingRecord{{Criterion: "c3", Reason: "other", Snapshot: "snap-2"}},
		},
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		_, repeat, signalA, err := collectVerifyFeedbackAndSignalA(r, "item-a", "verify-3", "writer-3", curr)
		if err != nil {
			return err
		}
		if repeat != "" || signalA != nil {
			t.Fatalf("expected no Signal A when c2 was not not-done in previous round, got repeat=%q signalA=%+v", repeat, signalA)
		}
		return nil
	})
}

func TestSignalAEpochResetClearsConsecutiveCheck(t *testing.T) {
	l, _, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w}
	})
	ctx := context.Background()
	prev := &verifyFeedback{Findings: []verifyFindingRecord{
		{Criterion: "c2", Reason: "still broken", Snapshot: "snap-1"},
	}}
	if err := appendJudgment(ctx, f.storePath, RefusalKind, "run", "verify-1", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, VerifyFeedback: prev,
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, verifyTriageResetKind, "item", "item-a", struct{}{}, l.cfg.Now())
	})
	curr := &verifyFeedback{
		Findings: []verifyFindingRecord{
			{Criterion: "c2", Reason: "still broken", Snapshot: "snap-2"},
		},
		EarlierFindingFates: item.EarlierFindingFates{
			{CriterionID: "c2", Finding: "still broken", Fate: "not-fixed"},
		},
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		_, repeat, signalA, err := collectVerifyFeedbackAndSignalA(r, "item-a", "verify-2", "writer-2", curr)
		if err != nil {
			return err
		}
		if repeat != "" || signalA != nil {
			t.Fatalf("expected no Signal A across epoch reset, got repeat=%q signalA=%+v", repeat, signalA)
		}
		return nil
	})
}

func TestSignalARoutesToDesignWithVerdictsFatesAndDiffAndSettles(t *testing.T) {
	l, _, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w}
	})
	ctx := context.Background()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := os.MkdirAll(filepath.Join(f.root, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/item-a/work.txt"), "candidate change\n")
	runGit(t, f.root, "add", "tools/item-a/work.txt")
	runGit(t, f.root, "commit", "-qm", "candidate work")
	head := runGit(t, f.root, "rev-parse", "HEAD")

	// Record first refusal in epoch.
	if err := appendJudgment(ctx, f.storePath, RefusalKind, "run", "verify-1", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, VerifyFeedback: &verifyFeedback{
			Findings: []verifyFindingRecord{{Criterion: "c2", Reason: "first finding", Snapshot: "snap-1"}},
		},
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	// Record second consecutive refusal via recordRefusal with not-fixed fate and changed snapshot.
	if err := l.recordRefusal(ctx, Candidate{
		ItemID:   "item-a",
		RunID:    "verify-2",
		LaneID:   "lane-1",
		Worktree: f.root,
		BaseSHA:  base,
		HeadSHA:  head,
		VerifyFeedback: &verifyFeedback{
			Findings: []verifyFindingRecord{{Criterion: "c2", Reason: "second finding", Snapshot: "snap-2"}},
			EarlierFindingFates: item.EarlierFindingFates{
				{CriterionID: "c2", Finding: "first finding", Paths: []string{"file:tools/item-a/work.txt:1"}, Fate: "not-fixed"},
			},
		},
	}, RefusalVerifyNotDone); err != nil {
		t.Fatal(err)
	}
	// No ItemFault / verify-triage hold must be recorded.
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id='item-a'`, itemFaultKind); n != 0 {
		t.Fatalf("unexpected ItemFault count = %d, want 0", n)
	}
	// Candidate must be pinned.
	if got := runGit(t, f.root, "rev-parse", pinRef("verify-2")); got != head {
		t.Fatalf("pin = %s, want %s", got, head)
	}
	// Planner must route automatically to design with ReasonVerifyRepeatedUnfixed.
	var d Decision
	for _, env := range mustPlan(t, l) {
		if env.decision.ItemID == "item-a" {
			d = env.decision
			break
		}
	}
	if d.Action != ActionDispatch || d.Seat != "design" || d.Reason != ReasonVerifyRepeatedUnfixed || d.RepeatedUnfixed == nil {
		t.Fatalf("decision = %+v, want dispatch on design with %s", d, ReasonVerifyRepeatedUnfixed)
	}
	// Stage the design run and verify brief attaches both consecutive verdicts, not-fixed fates, and diff.
	runID := d.RunRequest.RunID
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	if err := stager.Stage(ctx, StageSpec{
		Policy:          l.currentPolicy(),
		LaneID:          d.LaneID,
		ItemID:          d.ItemID,
		RunID:           runID,
		Backend:         d.RunRequest.Backend,
		BaseSHA:         base,
		WorkingDir:      d.RunRequest.WorkingDir,
		RepeatedUnfixed: d.RepeatedUnfixed,
	}); err != nil {
		t.Fatal(err)
	}
	briefBytes, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, d.LaneID, BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	brief := string(briefBytes)
	for _, want := range []string{"first finding", "second finding", "not-fixed", "candidate change", "verify-1", "verify-2"} {
		if !strings.Contains(brief, want) {
			t.Errorf("design brief missing %q", want)
		}
	}
	// Settle the design run with a diagnosis; it must clear the escalation and record a DesignRetryKind.
	exitZero := 0
	out := l.settleRepeatedUnfixedRun(ctx, d, *d.RunRequest, run.Record{State: run.StateExited, ExitCode: &exitZero}, d.LaneID, "Diagnosis: fix edge case X\nRESULT: done\n", l.cfg.Now())
	if out.err != nil {
		t.Fatal(out.err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		pending, err := readPendingVerifyRepeatedUnfixedForItems(r, []string{"item-a"})
		if err != nil {
			return err
		}
		if len(pending) != 0 {
			t.Fatalf("pending repeated-unfixed not cleared: %+v", pending)
		}
		return nil
	})
	if n := storeCount(t, f, `SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.item_id')='item-a'`, DesignRetryKind); n != 1 {
		t.Fatalf("DesignRetryKind count = %d, want 1", n)
	}
}

func TestSignalAEscalatesTwoIdenticalNoChangeRefusals(t *testing.T) {
	l, _, f := verifyReturnFixture(t, false, func(w *workflowSteps) *verifyReturnSteps {
		return &verifyReturnSteps{workflowSteps: w}
	})
	ctx := context.Background()
	finding := func(snap string, noChange bool) *verifyFeedback {
		return &verifyFeedback{NoChange: noChange, Findings: []verifyFindingRecord{
			{Criterion: "c1", Reason: "the repository still needs a docs change", Snapshot: snap},
		}}
	}
	// A first refusal has nothing to repeat.
	fixtureRead(t, f, func(r *store.Reader) error {
		_, repeat, signalA, err := collectVerifyFeedbackAndSignalA(r, "item-a", "verify-1", "writer-1", finding("", true))
		if err != nil || repeat != "" || signalA != nil {
			t.Fatalf("first refusal: repeat=%q signalA=%+v err=%v, want none", repeat, signalA, err)
		}
		return nil
	})
	if err := appendJudgment(ctx, f.storePath, RefusalKind, "run", "verify-1", refusalPayload{
		ItemID: "item-a", Step: RefusalVerifyNotDone, VerifyFeedback: finding("", true),
	}, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	// The second identical no_change refusal escalates, with no fates and no snapshot.
	fixtureRead(t, f, func(r *store.Reader) error {
		_, repeat, signalA, err := collectVerifyFeedbackAndSignalA(r, "item-a", "verify-2", "writer-2", finding("", true))
		if err != nil {
			return err
		}
		if repeat == "" || signalA == nil || signalA.PreviousRunID != "verify-1" || signalA.RunID != "verify-2" {
			t.Fatalf("second identical no_change refusal: repeat=%q signalA=%+v, want escalation", repeat, signalA)
		}
		return nil
	})
	// A current refusal that is not a no_change claim is not this repeat.
	fixtureRead(t, f, func(r *store.Reader) error {
		_, repeat, signalA, err := collectVerifyFeedbackAndSignalA(r, "item-a", "verify-2", "writer-2", finding("", false))
		if err != nil || repeat != "" || signalA != nil {
			t.Fatalf("non-no_change refusal: repeat=%q signalA=%+v err=%v, want none", repeat, signalA, err)
		}
		return nil
	})
}

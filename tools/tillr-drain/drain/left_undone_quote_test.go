package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/leftundonequote"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLeftUndoneQuoteRepromptNamesFailingQuoteAndSavedWords(t *testing.T) {
	ctx := context.Background()
	_, l, parent := splitFixture(t)

	prompt, err := leftundonequote.Reprompt(ctx, l.cfg.Store, parent, []item.LeftUndoneEntryInput{
		{Quote: "a sentence the request never said", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "owned elsewhere"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, `"a sentence the request never said"`) || !strings.Contains(prompt, "Keep this whitespace.") {
		t.Fatalf("reprompt = %q, want the failing quote and the saved request words", prompt)
	}

	prompt, err = leftundonequote.Reprompt(ctx, l.cfg.Store, parent, []item.LeftUndoneEntryInput{
		{Quote: "Keep this whitespace.", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "owned elsewhere"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if prompt != "" {
		t.Fatalf("reprompt for a found quote = %q, want empty", prompt)
	}
}

func TestLeftUndoneQuoteMismatchRepromptsOnceThenRefuses(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	wf := &Workflow{
		Name:    "build",
		Version: 1,
		Stages:  []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}},
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("lane-1")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("real work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "work.txt")
	runGit(t, wt, "commit", "-m", "work")
	runID := "run-quote-lu-1"

	req := run.Request{ItemID: parent, RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "work"}
	stamp := l.cfg.Now().Format(time.RFC3339)
	rec := run.Record{RunID: runID, ItemID: parent, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
	dec := Decision{
		ItemID: parent, LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
		Workflow: wf, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
	}
	log := "RESULT: done\nLEFT-UNDONE: [{\"quote\":\"a sentence the request never said\",\"reason\":\"free text\",\"evidence\":\"owned elsewhere\"}]\n"

	var res LoopResult
	var prompt string
	handled, err := l.settleNodeFormat(ctx, dec, rec, log, base, &res, false, &prompt)
	if err != nil || !handled {
		t.Fatalf("first settle = (%v, %v), want (true, nil)", handled, err)
	}
	for _, want := range []string{`"a sentence the request never said"`, `reason "free text"`, "other-seat", "tree-does-not-establish", "tree-contradicts", "ruling-forbids", "Keep this whitespace."} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("first settle prompt = %q, want %q and every other schema error", prompt, want)
		}
	}
	if res.RefusedSteps[RefusalNodeOutput] != 0 {
		t.Fatalf("first settle refused %+v, want the re-prompt instead", res.RefusedSteps)
	}

	rec.Resumed = true
	handled, err = l.settleNodeFormat(ctx, dec, rec, log, base, &res, false, &prompt)
	if err != nil || !handled {
		t.Fatalf("second settle = (%v, %v), want (true, nil)", handled, err)
	}
	if res.RefusedSteps[RefusalLeftUndoneInvalid] != 1 || res.RefusedSteps[RefusalNodeOutput] != 0 {
		t.Fatalf("second settle RefusedSteps = %+v, want one %s refusal and no %s", res.RefusedSteps, RefusalLeftUndoneInvalid, RefusalNodeOutput)
	}
}

func TestSplitPartFreeTextLeftUndoneReasonReturnsInvalidRefusal(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	wf := &Workflow{
		Name:    "single-worker",
		Version: 1,
		Stages:  []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}},
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("lane-1")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("partial work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "work.txt")
	runGit(t, wt, "commit", "-m", "partial work")
	runID := "run-free-text-left-undone-reason"
	req := run.Request{ItemID: parent, RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "work"}
	stamp := l.cfg.Now().Format(time.RFC3339)
	rec := run.Record{RunID: runID, ItemID: parent, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
	dec := Decision{
		ItemID: parent, LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
		Workflow: wf, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
	}
	log := "RESULT: done\nLEFT-UNDONE: [{\"quote\":\"Keep this whitespace.\",\"reason\":\"The request omits the deployment policy.\",\"evidence\":\"needs a design decision\"}]\n"

	var res LoopResult
	handled, err := l.settleNodeFormat(ctx, dec, rec, log, base, &res, false, nil)
	if err != nil || !handled {
		t.Fatalf("settle = (%v, %v), want (true, nil)", handled, err)
	}
	if res.RefusedSteps[RefusalLeftUndoneInvalid] != 1 || res.RefusedSteps[RefusalNodeOutput] != 0 {
		t.Fatalf("RefusedSteps = %+v, want one %s refusal and no %s", res.RefusedSteps, RefusalLeftUndoneInvalid, RefusalNodeOutput)
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		hold, err := commandNodeHold(r, parent)
		if err != nil {
			return err
		}
		if hold != "" {
			t.Fatalf("commandNodeHold = %q, want no dead-end hold", hold)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedLeftUndoneBlockIsSchemaRefusal(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	wf := &Workflow{
		Name:    "single-worker",
		Version: 1,
		Stages:  []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}},
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("lane-1")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("partial work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "work.txt")
	runGit(t, wt, "commit", "-m", "partial work")
	runID := "run-malformed-left-undone"
	req := run.Request{ItemID: parent, RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "work"}
	stamp := l.cfg.Now().Format(time.RFC3339)
	rec := run.Record{RunID: runID, ItemID: parent, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
	dec := Decision{
		ItemID: parent, LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
		Workflow: wf, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
	}
	log := "RESULT: done\nLEFT-UNDONE: [{\"quote\":\"Keep this whitespace.\",\"reason\":}]\n"

	var res LoopResult
	handled, err := l.settleNodeFormat(ctx, dec, rec, log, base, &res, false, nil)
	if err != nil || !handled {
		t.Fatalf("settle = (%v, %v), want (true, nil)", handled, err)
	}
	if res.RefusedSteps[RefusalLeftUndoneInvalid] != 1 || res.RefusedSteps[RefusalNodeOutput] != 0 {
		t.Fatalf("RefusedSteps = %+v, want one %s refusal and no %s", res.RefusedSteps, RefusalLeftUndoneInvalid, RefusalNodeOutput)
	}
}

func TestLeftUndoneCriterionRepromptNamesFailingID(t *testing.T) {
	ctx := context.Background()
	_, l, parent := splitFixture(t)
	for _, cid := range []string{"c1", "c99"} {
		prompt, err := leftundonequote.Reprompt(ctx, l.cfg.Store, parent, []item.LeftUndoneEntryInput{
			{CriterionID: cid, Reason: item.LeftUndoneReasonOtherSeat, Evidence: "owned elsewhere"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(prompt, `criterion_id "`+cid+`"`) || !strings.Contains(prompt, "Keep this whitespace.") {
			t.Fatalf("criterion %s reprompt = %q, want the failing criterion_id and the saved words", cid, prompt)
		}
	}
}

func TestLeftUndoneRepromptReportsEverySchemaErrorInOnePass(t *testing.T) {
	ctx := context.Background()
	_, l, parent := splitFixture(t)
	entries := []item.LeftUndoneEntryInput{
		{Quote: "a sentence the request never said", Reason: "free text", Evidence: "owned elsewhere"},
		{CriterionID: "c1", Reason: item.LeftUndoneReasonOtherSeat, Evidence: "standard"},
	}

	prompt, err := leftundonequote.Reprompt(ctx, l.cfg.Store, parent, entries)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`left_undone[0].quote "a sentence the request never said"`,
		`left_undone[0].reason "free text"`,
		`left_undone[1].criterion_id "c1"`,
		"other-seat",
		"tree-does-not-establish",
		"tree-contradicts",
		"ruling-forbids",
		"Fix every error in this one continuation",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("reprompt lacks %q: %q", want, prompt)
		}
	}
}

// TestLeftUndoneCorrectedMetadataSettlesOnSameCandidate covers the warm-session path: a list with a
// quote mismatch and a free-text reason gets one combined correction, and the worker's corrected
// resubmission settles on the candidate it already committed, with no second correction cycle.
func TestLeftUndoneCorrectedMetadataSettlesOnSameCandidate(t *testing.T) {
	ctx := context.Background()
	f, l, parent := splitFixture(t)
	wf := &Workflow{
		Name:    "build",
		Version: 1,
		Stages:  []WorkflowStage{{ID: "work", Kind: "agent", Seat: "build", Access: "write"}},
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	wt := l.lanePath("lane-1")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("real work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, wt, "add", "work.txt")
	runGit(t, wt, "commit", "-m", "work")
	head := runGit(t, wt, "rev-parse", "HEAD")
	runID := "run-combined-lu-1"

	req := run.Request{ItemID: parent, RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "work"}
	stamp := l.cfg.Now().Format(time.RFC3339)
	rec := run.Record{RunID: runID, ItemID: parent, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
	dec := Decision{
		ItemID: parent, LaneID: "lane-1", Action: ActionDispatch, Seat: "build",
		Workflow: wf, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
	}
	bad := "RESULT: done\nLEFT-UNDONE: [{\"quote\":\"a sentence the request never said\",\"reason\":\"The request omits the deployment policy.\",\"evidence\":\"needs a design decision\"}]\n"
	good := "RESULT: done\nLEFT-UNDONE: [{\"quote\":\"Keep this whitespace.\",\"reason\":\"other-seat\",\"evidence\":\"needs a design decision\"}]\n"

	var res LoopResult
	var prompt string
	handled, err := l.settleNodeFormat(ctx, dec, rec, bad, base, &res, false, &prompt)
	if err != nil || !handled {
		t.Fatalf("first settle = (%v, %v), want (true, nil)", handled, err)
	}
	if !strings.Contains(prompt, `"a sentence the request never said"`) || !strings.Contains(prompt, `reason "The request omits the deployment policy."`) {
		t.Fatalf("first settle prompt = %q, want one correction naming both failures", prompt)
	}
	if res.RefusedSteps[RefusalNodeOutput] != 0 || res.RefusedSteps[RefusalLeftUndoneInvalid] != 0 {
		t.Fatalf("first settle refused %+v, want the combined correction instead", res.RefusedSteps)
	}

	rec.Resumed = true
	prompt = ""
	handled, err = l.settleNodeFormat(ctx, dec, rec, good, base, &res, false, &prompt)
	if err != nil || !handled {
		t.Fatalf("corrected settle = (%v, %v), want (true, nil)", handled, err)
	}
	if prompt != "" || res.RefusedSteps[RefusalLeftUndoneInvalid] != 0 || res.RefusedSteps[RefusalNodeOutput] != 0 {
		t.Fatalf("corrected settle prompt=%q refused=%+v, want accepted with no further correction", prompt, res.RefusedSteps)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != head {
		t.Fatalf("candidate head moved from %s to %s, want the same candidate", head, got)
	}
}

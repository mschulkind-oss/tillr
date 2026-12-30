package drain

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/store"
)

type refusalExamination struct {
	runID, step, base, head, landTip string
	epoch                            int64
}

// refuse records a refusal and counts its examination once in this result. The store
// deduplicates durable refusals independently, including across results.
func (l *Loop) refuse(ctx context.Context, candidate Candidate, result *LoopResult, step string) error {
	// A check observation never enters fence recovery, even if its caller used
	// the legacy fence label.
	if step == RefusalFence && len(candidate.RequiredFailures) != 0 {
		step = RefusalGate
	}
	exam := refusalExamination{runID: candidate.RunID, step: step, base: candidate.BaseSHA, head: candidate.HeadSHA}
	if step == RefusalLand {
		exam.landTip = candidate.ObservedTrunk
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		// A refusal holds an item in the queue; a terminal item is not refused or counted.
		if err := refuseTerminalItem(r, candidate.ItemID, "refusal"); err != nil || exam.runID == "" {
			return err
		}
		// A re-gate can judge the same head and base again, including after an acquittal.
		var err error
		exam.epoch, err = gateJudgmentEpoch(r, exam.runID)
		return err
	}); err != nil {
		return err
	}
	switch step {
	case RefusalLand, RefusalDeliveryOrder, RefusalGate, RefusalVerifyNotDone, RefusalPlanWrong, RefusalFence, RefusalNoOp, RefusalNodeOutput, RefusalLeftUndoneNotRequest, RefusalLeftUndoneInvalid, RefusalReportMissing, RefusalPlanOutput, RefusalClassifyNoDecision, RefusalWordsMissing, RefusalWordsAltered, RefusalIdeaNoOutcome, RefusalDesignZeroOQStageMismatch:
		if err := l.recordRefusal(ctx, candidate, step); err != nil {
			return err
		}
		if step == RefusalGate {
			// Policy row 9: the graph returns the refusal to the producer (shadow projection).
			_ = l.graphWriter().RecordGateRefusal(ctx, candidate.ItemID, candidate.RunID, candidate.RefusalDetail, candidate.TrunkMoved)
		}
	}
	l.mu.Lock()
	if exam.runID != "" {
		if _, counted := result.countedRefusals[exam]; counted {
			l.mu.Unlock()
			return nil
		}
		if result.countedRefusals == nil {
			result.countedRefusals = make(map[refusalExamination]struct{})
		}
		result.countedRefusals[exam] = struct{}{}
	}
	result.Rejected++
	if result.RefusedSteps == nil {
		result.RefusedSteps = map[string]int{}
	}
	result.RefusedSteps[step]++
	if !slices.Contains(result.RefusedItems, candidate.ItemID) {
		result.RefusedItems = append(result.RefusedItems, candidate.ItemID)
	}
	var line string
	if result.Landed == 0 && len(result.RefusedItems) >= RepeatedRefusalThreshold {
		result.RepeatedRefusal = repeatedRefusal(result)
		line = RepeatedRefusalLine(*result)
	}
	l.mu.Unlock()
	if line != "" {
		l.reportf("loop: repeated-refusal: %s\n", line)
	}
	return nil
}

// finalizeRepeatedRefusal sets or clears the report from the run's final totals.
func (l *Loop) finalizeRepeatedRefusal(result *LoopResult) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if result.Landed > 0 || len(result.RefusedItems) < RepeatedRefusalThreshold {
		result.RepeatedRefusal = nil
		return
	}
	result.RepeatedRefusal = repeatedRefusal(result)
}

// repeatedRefusal is the report's payload, built from the loop's own totals.
func repeatedRefusal(result *LoopResult) *RepeatedRefusal {
	return &RepeatedRefusal{
		Candidates: result.Candidates,
		Rejected:   result.Rejected,
		Steps:      result.RefusedSteps,
		Items:      result.RefusedItems,
		Ticks:      result.Ticks,
		Tokens:     result.Tokens,
		SpendUSD:   result.SpendUSD,
	}
}

// RepeatedRefusalLine is the repeated-refusal report as one line: the blast radius the
// loop measured, in the words an operator reads at exit. It answers "" when the run is
// not a repeated refusal.
func RepeatedRefusalLine(result LoopResult) string {
	return runhistory.FormatRepeatedRefusalLine(result.RepeatedRefusal)
}

// agentReportMissing reports whether an agent run exited 0 and left no usable report: its
// artifacts name no extracted report, or the report is whitespace only. The raw log is
// never read in its place, since a log echoes briefs and tool output that can contain a
// RESULT line (D-JL38).
func agentReportMissing(rec run.Record) bool {
	if rec.Backend == "command" || rec.State != run.StateExited || rec.ExitCode == nil || *rec.ExitCode != 0 || len(rec.ArtifactRefs) == 0 {
		return false
	}
	// A run whose backend had no extractor to read a report with cannot be told to have
	// written none: its log is all there is.
	if n := rec.SpendNote; strings.HasPrefix(n, "no backend extractor was configured") || strings.HasPrefix(n, "the adapter ") || strings.HasPrefix(n, "no extractor at ") {
		return false
	}
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind == "report" {
			raw, err := os.ReadFile(ref.Ref)
			return err == nil && strings.TrimSpace(string(raw)) == ""
		}
	}
	return true
}

// refuseReportMissing settles an exit-zero agent node with no report as a report-missing
// refusal that goes back to its builder. Kept work stays pinned: a head equal to the node's
// own start is not pinned again, so an earlier piece's item pin is never moved back.
func (l *Loop) refuseReportMissing(ctx context.Context, d Decision, rec run.Record, target, base, nodeBase, head string, result *LoopResult) error {
	if err := l.nodeOutcome(ctx, d, "refused"); err != nil {
		return err
	}
	if d.Workflow != nil && d.NodeIndex >= 0 && d.NodeIndex < len(d.Workflow.Stages) {
		stage := d.Workflow.Stages[d.NodeIndex]
		kind := statedending.NodeKindForStage(stage.Kind, stage.Seat, stage.Access, stage.ID)
		_ = l.recordNodeEnding(ctx, d, rec.RunID, kind, graphstore.Ending{Cause: "missing-output", Evidence: "no readable ending stated"}, "silent-exit")
	}
	detail := missingOutputDetail("run " + rec.RunID + " exited 0 and wrote no report")
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, RefusalDetail: detail}
	if err := l.refuse(ctx, c, result, RefusalReportMissing); err != nil {
		return err
	}
	pin := head
	if head == nodeBase || head == base {
		pin = ""
	}
	if stop := l.abandon(ctx, d.LaneID, rec.RunID, pin, detail); stop != "" {
		return retainedAfter(d.LaneID, stop)
	}
	return l.markExamined(ctx, d)
}

// bareRetryOverKeptWork reports whether an operator retry's write node ran on a checkout that
// lacks the item's kept work and made no commit: the lane is at the trunk, and the item's pin
// is ahead of it. A bare "RESULT: done" is a worker's contracted ending, so it cannot tell
// this run from a success; the checkout can (D-JL38).
func (l *Loop) bareRetryOverKeptWork(ctx context.Context, d Decision, head, nodeBase, base string) bool {
	if l.nonLanding || d.SupersedesRunID == "" || head == "" || (head != nodeBase && head != base) {
		return false
	}
	repo := l.lanePinRepository(d.LaneID)
	pin, err := l.git(ctx, repo, "rev-parse", "--verify", "-q", drainmodel.ItemPinRef(d.ItemID)+"^{commit}")
	pin = strings.TrimSpace(pin)
	if err != nil || pin == "" || pin == head {
		return false
	}
	// The kept work is missing from the checkout when the pin carries commits head lacks.
	_, err = l.git(ctx, repo, "merge-base", "--is-ancestor", pin, head)
	return err != nil
}

// bareRetryNow answers bareRetryOverKeptWork from the node's checkout as it stands now.
func (l *Loop) bareRetryNow(ctx context.Context, d Decision) bool {
	if l.nonLanding || d.Workflow == nil || d.NodeIndex < 0 || d.NodeIndex >= len(d.Workflow.Stages) || d.Workflow.Stages[d.NodeIndex].Access != "write" {
		return false
	}
	head, err := l.revParse(ctx, l.nodeTarget(d), "HEAD")
	if err != nil {
		return false
	}
	base := l.laneBase(d.LaneID)
	nodeBase := d.NodeBaseSHA
	if nodeBase == "" {
		nodeBase = base
	}
	return l.bareRetryOverKeptWork(ctx, d, head, nodeBase, base)
}

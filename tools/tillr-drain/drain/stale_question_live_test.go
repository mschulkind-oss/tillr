package drain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/vantage"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
)

// questionIndexFlipCommand is an index command that prints the answered index until the
// marker file exists, then the open one: the question lands on trunk as the marker appears.
func questionIndexFlipCommand(t *testing.T, marker string) []string {
	t.Helper()
	dir := t.TempDir()
	answered := filepath.Join(dir, "answered.json")
	open := filepath.Join(dir, "open.json")
	if err := os.WriteFile(answered, questionIndexJSON(t, "answered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(open, questionIndexJSON(t, "open"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "index.sh")
	body := "#!/bin/sh\nif [ -f " + marker + " ]; then cat " + open + "; else cat " + answered + "; fi\n"
	if err := writeForkSafe(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{script}
}

// A question that lands on trunk after the planner's index was read is discovered by the live
// sync actor, without any manual sync or index injection: the refresh at the new tip reads the
// open question, the waiting item is held on question-open, and no build is dispatched for it.
func TestLiveTrunkAdvanceHoldsWaitingItemOnLandedQuestion(t *testing.T) {
	ctx := context.Background()
	f, l := openQuestionWaitFixture(t)
	marker := filepath.Join(t.TempDir(), "landed")
	l.cfg.QuestionsCmd = questionIndexFlipCommand(t, marker)
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	var report bytes.Buffer
	l.cfg.Report = &report
	defer func() { t.Log(report.String()) }()
	var result LoopResult
	// The first pass reads the answered index at the old tip, so the item would dispatch.
	if _, err := l.refreshDocuments(ctx, &result); err != nil {
		t.Fatal(err)
	}
	if err := l.seedActorCaches(ctx, &result); err != nil {
		t.Fatal(err)
	}
	if d := mustPlan(t, l)[0].decision; d.Action != ActionDispatch {
		t.Fatalf("before the question lands: %s / %s, want dispatch", d.Action, d.Reason)
	}

	l.actors.Active.Store(true)
	defer l.actors.Active.Store(false)
	tick := make(chan time.Time, 1)
	l.actors.Sync.Timer = func(_ time.Duration) (<-chan time.Time, func()) {
		return tick, func() {}
	}
	stop := l.startSyncActor(ctx, &result)
	defer stop()

	// The question lands on trunk: the open question is committed and the index now reads open.
	writeRepoFile(t, f.root, "docs/design/open.md", "# Open\n\n## Open questions\n\nWhich way?\n\nOQ-1 landed.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: land OQ-1")
	newTip := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tick <- l.cfg.Now()
	waitForCondition(t, "the live sync to observe the new trunk tip", func() bool { return l.syncedTrunkSHA() == newTip })
	waitForCondition(t, "the refresh at the new tip to finish", func() bool {
		snap, ok := l.actors.LastGoodIndex()
		_, running := l.actors.IndexRefreshSince()
		return ok && snap.TrunkSHA == newTip && !running
	})

	plans, _, err := l.passPlans(ctx, l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range plans {
		if p.decision.ItemID == "item-a" && p.decision.Action == ActionDispatch {
			t.Fatalf("waiting item dispatched after the question landed: %s / %s", p.decision.Action, p.decision.Reason)
		}
	}
	got := decisionFor(t, l, "item-a").decision
	if got.Action != ActionHold || got.Reason != ReasonQuestionOpen || got.QuestionID != "OQ-1" {
		t.Fatalf("live pass decides %q / %q / %q, want hold / %s / OQ-1", got.Action, got.Reason, got.QuestionID, ReasonQuestionOpen)
	}
}

// While the refresh at the pass's tip hangs, unrelated work stays plannable, and the affected
// waiting item is held on questions-unknown rather than answered from the older index.
func TestHungTipRefreshKeepsUnrelatedWorkPlannable(t *testing.T) {
	_, l := openQuestionWaitFixture(t, "item-b")
	older := vantage.Preloaded(l.cfg.Root, vantage.ParseIndex(questionIndexJSON(t, "answered"), "vantage-check"))
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: older, TrunkSHA: "old-tip", ReadAt: l.cfg.Now()})
	cmd, started := hangingIndexCommand(t)
	l.cfg.QuestionsCmd = cmd
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		waitForCondition(t, "the refresh to end", func() bool { _, running := l.actors.IndexRefreshSince(); return !running })
	}()
	l.mu.Lock()
	l.syncedSHA = "new-tip"
	l.mu.Unlock()
	l.resetPassQuestions(ctx)
	l.startIndexRefresh(ctx, "new-tip")
	waitForCondition(t, "the index command to start", func() bool { _, err := os.Stat(started); return err == nil })

	plans := mustPlan(t, l)
	var sawUnrelated bool
	for _, p := range plans {
		switch p.decision.ItemID {
		case "item-a":
			if p.decision.Action != ActionHold || p.decision.Reason != ReasonQuestionsUnknown {
				t.Fatalf("affected item decides %q / %q during the hang, want hold / %s", p.decision.Action, p.decision.Reason, ReasonQuestionsUnknown)
			}
		case "item-b":
			sawUnrelated = true
			if p.decision.Action != ActionDispatch {
				t.Fatalf("unrelated item %s / %s during the hang, want dispatch", p.decision.Action, p.decision.Reason)
			}
		}
	}
	if !sawUnrelated {
		t.Fatal("unrelated item missing from the plan during the hang")
	}
}

// A failed refresh at the pass's tip is observable in the report and keeps the affected item
// held on questions-unknown, never answered from the older index.
func TestFailedTipRefreshIsReportedAndHoldsAffectedItem(t *testing.T) {
	_, l := openQuestionWaitFixture(t)
	older := vantage.Preloaded(l.cfg.Root, vantage.ParseIndex(questionIndexJSON(t, "answered"), "vantage-check"))
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: older, TrunkSHA: "old-tip", ReadAt: l.cfg.Now()})
	script := filepath.Join(t.TempDir(), "fail.sh")
	if err := writeForkSafe(script, []byte("#!/bin/sh\necho 'index broke' >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.QuestionsCmd = []string{script}
	var report bytes.Buffer
	l.cfg.Report = &report
	l.mu.Lock()
	l.syncedSHA = "new-tip"
	l.mu.Unlock()
	l.resetPassQuestions(context.Background())
	l.startIndexRefresh(context.Background(), "new-tip")
	waitForCondition(t, "the failed refresh to end", func() bool { _, running := l.actors.IndexRefreshSince(); return !running })

	if !strings.Contains(report.String(), "question index refresh failed") {
		t.Fatalf("failed refresh not reported: %q", report.String())
	}
	got := decisionFor(t, l, "item-a").decision
	if got.Action != ActionHold || got.Reason != ReasonQuestionsUnknown {
		t.Fatalf("after a failed refresh the affected item decides %q / %q, want hold / %s", got.Action, got.Reason, ReasonQuestionsUnknown)
	}
}

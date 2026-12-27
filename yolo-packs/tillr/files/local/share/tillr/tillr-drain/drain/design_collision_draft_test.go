package drain

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDesignCollisionBriefRulesGuideDraftDocOverRawObstacle(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"DesignOpenQuestionRule":           DesignOpenQuestionRule,
		"RequestObstacleDesignInstruction": requestObstacleDesignInstruction(Obstacle{Kind: ObstacleDefinition}),
	} {
		for _, want := range []string{"status: draft", "stage: DESIGN", "docs/design/", "OQ-*", "OBSTACLE: owner"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s missing %q:\n%s", name, want, text)
			}
		}
	}
}

func TestFindVantageQuestionRecognizesQuotedDirectiveAndOpenOQ(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "unquoted directive",
			raw:  "1. 💬 **OQ-1: Choose mode?**\n\n   <!-- vantage: question id=OQ-1 -->\n",
			want: "OQ-1",
		},
		{
			name: "double-quoted directive",
			raw:  "1. 💬 **OQ-AUTH1: Choose auth mode?**\n\n   <!-- vantage: question id=\"OQ-AUTH1\" -->\n",
			want: "OQ-AUTH1",
		},
		{
			name: "single-quoted directive",
			raw:  "1. 💬 **OQ-AUTH2: Choose auth mode?**\n\n   <!-- vantage: question id='OQ-AUTH2' -->\n",
			want: "OQ-AUTH2",
		},
		{
			name: "open OQ without directive",
			raw:  "---\nstatus: draft\nstage: DESIGN\n---\n\n# Draft\n\n## Open Questions\n\n1. 💬 **OQ-3: Which ruling wins?**\n",
			want: "OQ-3",
		},
		{
			name: "answered OQ ignored",
			raw:  "---\nstatus: accepted\nstage: DECIDED\n---\n\n# Decided\n\n1. ✅ **OQ-4: Settled.**\n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := findVantageQuestionInContent([]byte(tc.raw))
			if got == "" {
				got = findOpenVantageQuestionInDoc("docs/design/draft.md", []byte(tc.raw))
			}
			if got != tc.want {
				t.Fatalf("detected question ID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBlockConflictDraftDesignWithObstacleOwnerLandsVantageOQ(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "")
	stageAndPinBuildConflict(t, f, l, base)
	d, _ := stageConflictDesign(t, l, base)

	wt := l.laneTarget("item-a")
	newDoc := filepath.Join(wt, "docs/design/service-auth.md")
	writeForkFile(t, newDoc, "---\ntitle: \"Service Auth\"\nstatus: draft\nstage: DESIGN\n---\n\n# Service Auth\n\n## Open Questions\n\n1. 💬 **OQ-AUTH1: Should sign_in=once supersede MS-R2?**\n\n   <!-- vantage: question id=\"OQ-AUTH1\" -->\n\n   **Answer:**\n   > _(empty)_\n")
	runGit(t, wt, "add", "docs/design/service-auth.md")
	runGit(t, wt, "commit", "-qm", "docs: add draft service-auth design with Vantage OQ")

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

	report := "OBSTACLE: owner\nQUESTION: See docs/design/service-auth.md#OQ-AUTH1 for the standing-ruling collision.\nRESULT: blocked\n"
	outcome := l.settle(context.Background(), d, rec, report, base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatalf("settle: %v", outcome.err)
	}
	c, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("expected conflict recorded for item-a")
	}
	if c.Status != "question" || c.WaitingOn != "owner" || c.QuestionRef != "docs/design/service-auth.md#OQ-AUTH1" || steps.lands != 1 {
		t.Fatalf("conflict = %+v lands=%d, want status=question waiting_on=owner question_ref=docs/design/service-auth.md#OQ-AUTH1 lands=1", c, steps.lands)
	}
}

func TestRewriteCallDraftDesignLandsVantageOQInsteadOfRawObstacleWedge(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "")
	installDocumentPathsDefinition(t, f)
	ctx := context.Background()
	now := l.cfg.Now()

	var call item.RewriteCall
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		call, err = item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID:   "item-a",
			Caller:   item.RewriteCallerFiling,
			Flaws:    []string{"F1", "F7"},
			Evidence: "Request collides with standing rulings MS-R2 and OQ-MA5.",
			At:       now,
		})
		return err
	})

	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.RewriteCall == nil || p.decision.Seat != "design" {
		t.Fatalf("expected rewrite-call design dispatch, got %+v", p.decision)
	}
	ok, work, err := l.applyPlan(ctx, p, base, now)
	if err != nil || !ok {
		t.Fatalf("applyPlan rewrite call: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches rewrite call: staged=%d err=%v", len(staged), err)
	}
	d := work.Decision
	req := d.RunRequest
	wt := l.laneTarget(d.LaneID)

	newDoc := filepath.Join(wt, "docs/design/service-auth.md")
	writeForkFile(t, newDoc, "---\ntitle: \"Service Auth\"\nstatus: draft\nstage: DESIGN\n---\n\n# Service Auth\n\n## Open Questions\n\n1. 💬 **OQ-AUTH1: Should sign_in=once supersede MS-R2?**\n\n   **Answer:**\n   > _(empty)_\n")
	runGit(t, wt, "add", "docs/design/service-auth.md")
	runGit(t, wt, "commit", "-qm", "docs: add draft service-auth design with Vantage OQ")

	steps := &earlyQuestionSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps

	rec := run.Record{
		RunID:      req.RunID,
		ItemID:     req.ItemID,
		LaneID:     req.LaneID,
		Backend:    req.Backend,
		State:      run.StateExited,
		ExitCode:   countPtr(0),
		StartedAt:  now.Format(time.RFC3339),
		FinishedAt: now.Format(time.RFC3339),
		EndCause:   run.EndNormalExit,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	report := "OBSTACLE: owner\nQUESTION: Standing ruling collision documented in docs/design/service-auth.md#OQ-AUTH1.\nRESULT: blocked\n"
	var logBuf bytes.Buffer
	l.cfg.Report = &logBuf
	var res LoopResult
	outcome := l.settle(ctx, d, rec, report, base, "tick", now, &res, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatalf("settle: %v\nlog:\n%s", outcome.err, logBuf.String())
	}
	if steps.lands != 1 {
		cDbg, _ := conflictOf(t, f, "item-a")
		t.Fatalf("lands = %d (gates=%d stop=%q refused=%+v conflict=%+v), want 1\nlog:\n%s", steps.lands, steps.gates, outcome.stop, res.RefusedSteps, cDbg, logBuf.String())
	}
	c, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("expected conflict recorded for item-a")
	}
	if c.Status != "question" || c.WaitingOn != "owner" || c.QuestionRef != "docs/design/service-auth.md#OQ-AUTH1" {
		t.Fatalf("conflict = %+v, want status=question waiting_on=owner question_ref=docs/design/service-auth.md#OQ-AUTH1", c)
	}
	if err := l.readStore(ctx, func(r *store.Reader) error {
		calls, err := item.RewriteCalls(r, "item-a")
		if err != nil {
			return err
		}
		if len(calls) != 1 || calls[0].CallID != call.CallID || calls[0].Status != item.RewriteStatusOwner {
			t.Fatalf("rewrite calls = %+v, want single owner-settled call %s", calls, call.CallID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRewriteCallRawObstacleOwnerWithoutDraftDocHoldsOnOwner(t *testing.T) {
	f, l, base := earlyQuestionFixture(t, "")
	ctx := context.Background()
	now := l.cfg.Now()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID:   "item-a",
			Caller:   item.RewriteCallerOperator,
			Flaws:    []string{"F7"},
			Evidence: "External account access needed.",
			At:       now,
		})
		return err
	})

	p := decisionFor(t, l, "item-a")
	ok, work, err := l.applyPlan(ctx, p, base, now)
	if err != nil || !ok {
		t.Fatalf("applyPlan rewrite call: ok=%v err=%v", ok, err)
	}
	if staged, err := l.stageDispatches(ctx, []Decision{work.Decision}, base, &LoopResult{}); err != nil || len(staged) != 1 {
		t.Fatalf("stageDispatches rewrite call: staged=%d err=%v", len(staged), err)
	}
	d := work.Decision
	req := d.RunRequest
	steps := &earlyQuestionSteps{t: t, f: f, l: l}
	l.cfg.Steps = steps

	rec := run.Record{
		RunID:      req.RunID,
		ItemID:     req.ItemID,
		LaneID:     req.LaneID,
		Backend:    req.Backend,
		State:      run.StateExited,
		ExitCode:   countPtr(0),
		StartedAt:  now.Format(time.RFC3339),
		FinishedAt: now.Format(time.RFC3339),
		EndCause:   run.EndNormalExit,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })

	report := "OBSTACLE: owner\nQUESTION: Which production account should receive the API key?\nRESULT: blocked\n"
	outcome := l.settle(ctx, d, rec, report, base, "tick", now, &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil {
		t.Fatalf("settle: %v", outcome.err)
	}
	if steps.lands != 0 {
		t.Fatalf("lands = %d, want 0 for raw non-design OBSTACLE: owner", steps.lands)
	}
	c, ok := conflictOf(t, f, "item-a")
	if !ok || c.Status != "raised" || c.WaitingOn != "design" || c.QuestionRef != "" {
		t.Fatalf("conflict = %+v (ok=%v), want raised/design conflict with empty QuestionRef", c, ok)
	}
}

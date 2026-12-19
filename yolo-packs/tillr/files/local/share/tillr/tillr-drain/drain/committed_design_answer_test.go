package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A filed request's parked obstacle call answered by a standalone design commit, with no recorded
// report and no amendment, leads its resumed tool result with the commit's answer text, not with
// a bare commit pointer, and never repeats the worker's conflict prompt or the design seat's boilerplate.
func TestCommittedDesignAnswerOnFiledRequestLeadsResumedResult(t *testing.T) {
	const answer = "Lock order: take A then B.\n\nKeep both locks in one scope."
	prompt := "OBSTACLE: seat\nTRIED: " + strings.Repeat("two lock orders deadlocked; ", 150) + "\n" + designSeatBoilerplate + "\nRESULT: blocked"

	f, l, _, base := designAnswerFixture(t)
	declareWorkerResumeFixture(t, l)
	c, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("missing conflict")
	}
	c.BodyRef = ""
	c.Text = prompt

	lane := l.laneDirPath("lane-1")
	if err := os.MkdirAll(lane, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, SessionIDFile), []byte("44444444-4444-4444-8444-444444444444\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, BaseSHAFile), []byte(base+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{Done: true, Decision: Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: c.RunID, Backend: "fixture"}}}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, c.RunID, struct{}{}, l.cfg.Now()); err != nil {
			return err
		}
		return appendLandingCallEvent(tx, callOffered, "call-def", landingCall{
			landingOffer: landingOffer{CallID: "call-def", Tool: "obstacle", Base: base, Transcript: "/tmp/def.jsonl"},
			ItemID:       "item-a",
			RunID:        c.RunID,
			SessionID:    "44444444-4444-4444-8444-444444444444",
			RunLog:       filepath.Join(lane, c.RunID+".log"),
			Worktree:     l.laneTarget("lane-1"),
			Capability:   run.EndingCallSuspends,
			Tool:         "obstacle",
		}, l.cfg.Now())
	})

	// The design seat commits its answer as a standalone commit on the filed request; it records
	// no report and no amendment, so the commit message is the answer.
	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "answer.md"), "# Answer\n\nSettled elsewhere.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", answer)
	head := runGit(t, f.root, "rev-parse", "HEAD")

	ctx := context.Background()
	if err := l.recordBlockAnswer(ctx, Candidate{ItemID: "item-a", RunID: "run-design-2", BaseSHA: base, HeadSHA: head, BlockConflict: &c}); err != nil {
		t.Fatalf("recordBlockAnswer: %v", err)
	}

	nextPlan := mustPlan(t, l)[0]
	if nextPlan.decision.RunRequest == nil || !nextPlan.decision.RunRequest.SessionTurn || nextPlan.decision.Reason != ReasonConflictAnswered {
		t.Fatalf("expected resumed build turn for answered obstacle, got %+v", nextPlan.decision)
	}
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	next := applyReturnedTurn(t, l, nextPlan, base)
	raw, err := os.ReadFile(filepath.Join(run.DurableDir(lane, next.RunRequest.RunID), landingAnswerFile))
	if err != nil {
		t.Fatal(err)
	}
	var ans landingAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	if ans.CallID != "call-def" || ans.Kind != "design-answer" {
		t.Fatalf("unexpected design answer reply: %+v", ans)
	}
	if !strings.HasPrefix(ans.Text, "ANSWER: design-answer\n"+answer) {
		t.Fatalf("resumed tool result does not lead with the committed answer:\n%.400s", ans.Text)
	}
	for _, unwanted := range []string{"OBSTACLE: seat", "TRIED:", designSeatBoilerplate, "two lock orders deadlocked"} {
		if strings.Contains(ans.Text, unwanted) {
			t.Fatalf("resumed tool result repeats %q:\n%.400s", unwanted, ans.Text)
		}
	}
}

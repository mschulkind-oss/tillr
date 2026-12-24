package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestAmendedDesignAnswerStartsFreshBuildSession reproduces a build follow-up after a
// definition obstacle is settled by a design amendment. The pre-amendment build session must
// not be reopened with either its session turn or the design continuation prompt.
func TestAmendedDesignAnswerStartsFreshBuildSession(t *testing.T) {
	f, l, _, base := designAnswerFixture(t)
	declareWorkerResumeFixture(t, l)
	c, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("missing conflict")
	}
	lane := l.laneDirPath("lane-1")
	if err := os.MkdirAll(lane, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, SessionIDFile), []byte("33333333-3333-4333-8333-333333333333\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lane, BaseSHAFile), []byte(base+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The design run recorded its amendment beside its outputs, as a filed-request design run does.
	designRun := "run-design-1"
	designDir := run.DurableDir(lane, designRun)
	if err := os.MkdirAll(designDir, 0700); err != nil {
		t.Fatal(err)
	}
	statement := `{"reasons":[{"flaw":"F1","evidence":"slice table is design seat share"}],` +
		`"readings":[{"quote":"update the slice table.","reading":"design seat marks slice"}],` +
		`"scope":["Only the slice table"],` +
		`"criteria":{"c5":{"action":"keep"},"c6":{"action":"replace","new_text":"Design seat marks slice table","reason":"F1"}}}`
	if err := os.WriteFile(filepath.Join(designDir, amendmentStatementFile), []byte(statement), 0600); err != nil {
		t.Fatal(err)
	}
	backend := "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// The item is a filed request: the amendment path only applies to requests.
		if _, err := tx.Exec(`INSERT INTO request_words (item_id, words, words_hash, input_hash) VALUES (?, ?, '', '')`, "item-a", []byte("Implement feature X and update the slice table.")); err != nil {
			return err
		}
		for id, text := range map[string]string{"c5": "Feature X works", "c6": "Slice table is updated"} {
			if _, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES ('item-a', ?, ?, '')`, id, text); err != nil {
				return err
			}
		}
		if err := appendEffect(tx, dispatchStartedKind, c.RunID, pendingWork{Done: true, Decision: Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: c.RunID, Backend: backend}}}, l.cfg.Now()); err != nil {
			return err
		}
		if err := appendEffect(tx, examinationDoneKind, c.RunID, struct{}{}, l.cfg.Now()); err != nil {
			return err
		}
		return appendLandingCallEvent(tx, callOffered, "call-def", landingCall{
			landingOffer: landingOffer{CallID: "call-def", Tool: "obstacle", Base: base, Transcript: "/tmp/def.jsonl"},
			ItemID:       "item-a",
			RunID:        c.RunID,
			SessionID:    "33333333-3333-4333-8333-333333333333",
			RunLog:       filepath.Join(lane, c.RunID+".log"),
			Worktree:     l.laneTarget("lane-1"),
			Capability:   run.EndingCallSuspends,
			Tool:         "obstacle",
		}, l.cfg.Now())
	})
	// A filed request's conflict has no item block, so the amendment path reads the design run's files.
	c.BodyRef = ""
	cand := Candidate{ItemID: "item-a", LaneID: "lane-1", RunID: designRun, BaseSHA: base, HeadSHA: base, BlockConflict: &c}
	if err := l.recordBlockAnswer(context.Background(), cand); err != nil {
		t.Fatal(err)
	}
	nextPlan := mustPlan(t, l)[0]
	if nextPlan.decision.RunRequest == nil || nextPlan.decision.Reason != ReasonConflictAnswered {
		t.Fatalf("expected build dispatch after amended obstacle, got %+v", nextPlan.decision)
	}
	if nextPlan.decision.RunRequest.SessionTurn || nextPlan.decision.RunRequest.ResumePrompt != "" || !nextPlan.decision.RunRequest.FreshSession {
		t.Fatalf("amended build inherited stale continuation: %+v", nextPlan.decision.RunRequest)
	}
	if nextPlan.decision.WorkerSessionReason != "amendment-restart" {
		t.Fatalf("worker session reason = %q, want amendment-restart", nextPlan.decision.WorkerSessionReason)
	}
	l.cfg.Stage = &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	next := applyReturnedTurn(t, l, nextPlan, base)
	if next.RunRequest.SessionTurn || next.RunRequest.ResumePrompt != "" || !next.RunRequest.FreshSession {
		t.Fatalf("staging rebound the amended build session: %+v", next)
	}
	brief, err := os.ReadFile(filepath.Join(l.laneDirPath(next.LaneID), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	briefText := string(brief)
	for _, want := range []string{"Recorded amendment", "c6 replace: Design seat marks slice table", "Only the slice table"} {
		if !strings.Contains(briefText, want) {
			t.Fatalf("fresh build brief missing %q:\n%s", want, briefText)
		}
	}
	if strings.Contains(briefText, c.Text) {
		t.Fatalf("fresh build brief repeats the stale obstacle:\n%s", briefText)
	}
	if _, err := os.Stat(filepath.Join(run.DurableDir(lane, next.RunRequest.RunID), landingAnswerFile)); !os.IsNotExist(err) {
		t.Fatalf("fresh build unexpectedly received a parked session tool result: %v", err)
	}
}

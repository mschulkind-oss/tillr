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

// TestResumedWorkerToolResultInlinesRecordedAmendment reproduces a resumed-worker dispatch
// after a conflict-answer recorded an amendment: the design run's amendment replaces c6, and
// the resumed worker's obstacle toolResult and resume prompt must carry the amended criterion
// text rather than only the amendment ID or the stale obstacle.
func TestResumedWorkerToolResultInlinesRecordedAmendment(t *testing.T) {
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
	if nextPlan.decision.RunRequest == nil || !nextPlan.decision.RunRequest.SessionTurn || nextPlan.decision.Reason != ReasonConflictAnswered {
		t.Fatalf("expected resumed build turn for amended obstacle, got %+v", nextPlan.decision)
	}
	for _, want := range []string{"c6 replace: Design seat marks slice table", "Only the slice table"} {
		if !strings.Contains(nextPlan.decision.RunRequest.ResumePrompt, want) {
			t.Fatalf("resume prompt missing %q:\n%s", want, nextPlan.decision.RunRequest.ResumePrompt)
		}
	}
	if strings.Contains(nextPlan.decision.RunRequest.ResumePrompt, c.Text) {
		t.Fatalf("resume prompt repeats the stale obstacle:\n%s", nextPlan.decision.RunRequest.ResumePrompt)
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
	for _, want := range []string{"Recorded amendment", "c6 replace: Design seat marks slice table", "Only the slice table"} {
		if !strings.Contains(ans.Text, want) {
			t.Fatalf("resume toolResult missing %q:\n%s", want, ans.Text)
		}
	}
	// The answer leads the reply: the line after the ANSWER header is the recorded amendment,
	// and no conflict-commit line comes before it, so a truncated reply still shows the answer.
	lead, _, _ := strings.Cut(strings.TrimPrefix(ans.Text, "ANSWER: design-answer\n"), "\n")
	if !strings.HasPrefix(lead, "Recorded amendment") {
		t.Fatalf("resume toolResult does not lead with the design answer:\n%s", ans.Text)
	}
	if i := strings.Index(ans.Text, "Design answer commit:"); i >= 0 && i < strings.Index(ans.Text, "Recorded amendment") {
		t.Fatalf("commit line precedes the design answer:\n%s", ans.Text)
	}
}

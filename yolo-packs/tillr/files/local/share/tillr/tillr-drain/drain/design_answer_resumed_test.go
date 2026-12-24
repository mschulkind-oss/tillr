package drain

import (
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

// designSeatBoilerplate is the design-seat instruction text a worker's conflict prompt can carry.
// It must never lead a resumed design-answer tool result.
const designSeatBoilerplate = "When the request collides with standing rulings or needs owner design rulings, author and commit a `status: draft` (`stage: DESIGN`) design doc under `docs/design/` with explicit Vantage `OQ-*` open questions."

// A parked obstacle call resumed by the design seat's direct report leads its tool result with
// the latest design answer. The worker's long conflict prompt, with the design seat's boilerplate,
// and an earlier failed design report never reach the leading text of the resumed result.
func TestResumedDesignAnswerLeadsWithLatestAnswer(t *testing.T) {
	const answer = "Use lock order A then B and keep both locks in one scope."
	failed := "Design seat could not settle it. " + strings.Repeat("Failed design narrative. ", 150) + "\nRESULT: blocked\n"
	settled := answer + "\nNEXT-ACTOR: build\nRESULT: blocked\n"

	f, l, _, base := designAnswerFixture(t)
	declareWorkerResumeFixture(t, l)
	c, ok := conflictOf(t, f, "item-a")
	if !ok {
		t.Fatal("missing conflict")
	}
	c.BodyRef = ""
	prompt := "OBSTACLE: seat\nTRIED: " + strings.Repeat("two lock orders deadlocked; ", 150) + "\n" + designSeatBoilerplate + "\nRESULT: blocked"
	c.Text = prompt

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
			SessionID:    "33333333-3333-4333-8333-333333333333",
			RunLog:       filepath.Join(lane, c.RunID+".log"),
			Worktree:     l.laneTarget("lane-1"),
			Capability:   run.EndingCallSuspends,
			Tool:         "obstacle",
		}, l.cfg.Now())
	})

	// The earlier design run fails: no actor is named, so its text is not an answer.
	ctx := context.Background()
	if err := l.reportedBlock(ctx, Decision{ItemID: "item-a", Seat: "design", BlockConflict: &c, RunRequest: &run.Request{RunID: "run-design-1", ItemID: "item-a", Backend: "fixture"}}, failed); err != nil {
		t.Fatalf("reportedBlock failed report: %v", err)
	}
	if got, _ := conflictOf(t, f, "item-a"); got.DesignAnswer != "" {
		t.Fatalf("failed design report left DesignAnswer = %q", got.DesignAnswer)
	}

	// The latest design run settles the answer through the direct report path, which answers the
	// parked call; the resumed build turn is the reply under test.
	c, _ = conflictOf(t, f, "item-a")
	if err := l.reportedBlock(ctx, Decision{ItemID: "item-a", Seat: "design", BlockConflict: &c, RunRequest: &run.Request{RunID: "run-design-2", ItemID: "item-a", Backend: "fixture"}}, settled); err != nil {
		t.Fatalf("reportedBlock settled report: %v", err)
	}
	c, _ = conflictOf(t, f, "item-a")
	if !strings.HasPrefix(c.DesignAnswer, answer) {
		t.Fatalf("DesignAnswer = %q, want the settled answer", c.DesignAnswer)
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
		t.Fatalf("resumed tool result does not lead with the design answer:\n%.400s", ans.Text)
	}
	for _, unwanted := range []string{"OBSTACLE: seat", "TRIED:", designSeatBoilerplate, "Failed design narrative", "Design seat could not settle"} {
		if strings.Contains(ans.Text, unwanted) {
			t.Fatalf("resumed tool result repeats %q:\n%.400s", unwanted, ans.Text)
		}
	}
}

// A legacy tool result may contain the right design answer after a full conflict prompt. That
// result is stale for resume purposes: bounding it can remove the only useful part.
func TestDesignAnswerToolResultMustLeadWithAnswer(t *testing.T) {
	const answer = "Use lock order A then B."
	prompt := "OBSTACLE: seat\nTRIED: " + strings.Repeat("two lock orders deadlocked; ", 150) + "\n" + designSeatBoilerplate

	if designAnswerToolResultCurrent("ANSWER: design-answer\n"+prompt+"\n"+answer+"\nDesign answer commit: abc123", answer, "abc123") {
		t.Fatal("tool result with the answer behind the conflict prompt was treated as current")
	}
	current := "ANSWER: design-answer\n" + answer + "\nDesign answer commit: abc123"
	if !designAnswerToolResultCurrent(current, answer, "abc123") {
		t.Fatal("tool result leading with the design answer was treated as stale")
	}
}

// A committed design answer leads its payload with the answer, not the commit line, and a
// conflict detail or body that repeats the answer is not appended a second time.
func TestDesignAnswerDetailLeadsWithTheAnswer(t *testing.T) {
	amended := "Recorded amendment am-1 (seq 2)\n" + strings.Repeat("Revised criterion text. ", 120)

	got := designAnswerDetail(amended, "abc123", amended, amended)
	if !strings.HasPrefix(got, "Recorded amendment am-1 (seq 2)\nRevised criterion text.") {
		t.Fatalf("payload does not lead with the revised instructions:\n%.200s", got)
	}
	if strings.Count(got, "Recorded amendment") != 1 {
		t.Fatalf("payload repeats the amendment: %d copies", strings.Count(got, "Recorded amendment"))
	}
	if !strings.HasSuffix(got, "Design answer commit: abc123") {
		t.Fatalf("payload does not end with the commit line:\n%.200s", got[len(got)-200:])
	}

	if got := designAnswerDetail("", "abc123", "landed summary", ""); got != "Design answer commit: abc123\nlanded summary" {
		t.Fatalf("no-lead payload = %q", got)
	}
}

// A committed design answer with no recorded text leads with the committed document body, so the
// answer is not hidden behind the commit line and the path summary.
func TestDesignAnswerDetailFallsBackToBodyFirst(t *testing.T) {
	body := "The block now says: " + strings.Repeat("use lock order A then B. ", 200)
	got := designAnswerDetail("", "abc123", "docs/x.md\nsome heading", body)
	if !strings.HasPrefix(got, strings.TrimSpace(body)) {
		t.Fatalf("commit-only payload does not lead with the body:\n%.200s", got)
	}
	if strings.Count(got, strings.TrimSpace(body)) != 1 {
		t.Fatalf("payload repeats the body: %d copies", strings.Count(got, strings.TrimSpace(body)))
	}
}

// The resumed answer never falls back to the conflict text, which carries the worker's obstacle.
func TestResumedDesignAnswerNeverEchoesConflictText(t *testing.T) {
	c := item.Conflict{Text: "OBSTACLE: seat\n" + designSeatBoilerplate, DesignRunID: "run-d"}
	if got := resumedDesignAnswer(c); strings.Contains(got, "OBSTACLE") || strings.Contains(got, designSeatBoilerplate) {
		t.Fatalf("resumed answer echoes the conflict text: %q", got)
	}
	c.AnswerDetail = "Use the existing helper."
	if got := resumedDesignAnswer(c); got != "Use the existing helper." {
		t.Fatalf("resumed answer = %q, want the answer detail", got)
	}
	c.DesignAnswer = "Latest answer."
	if got := resumedDesignAnswer(c); got != "Latest answer." {
		t.Fatalf("resumed answer = %q, want the recorded design answer", got)
	}
}

// A conflict settled from a landed receipt, with no stored design answer, recovers the design
// run's report from its heading. A long worker prompt and the design seat's boilerplate before the
// heading never lead the resumed payload.
func TestOrphanedDesignAnswerRecoversTheReportNotThePrompt(t *testing.T) {
	const answer = "Keep lock order A then B; split the scope at the batch boundary."
	prompt := "OBSTACLE: seat\nTRIED: " + strings.Repeat("two lock orders deadlocked; ", 150) + "\n" + designSeatBoilerplate + "\nRESULT: blocked"
	c := item.Conflict{Text: prompt + "\n\nDesign run run-d:\n" + answer + "\nNEXT-ACTOR: build\nRESULT: blocked", DesignRunID: "run-d"}

	got := orphanedDesignAnswer(c, "run-d")
	if got != answer+"\nNEXT-ACTOR: build\nRESULT: blocked" {
		t.Fatalf("recovered answer = %q", got)
	}
	payload := designAnswerDetail(got, "abc123", "", "")
	if !strings.HasPrefix(payload, answer) {
		t.Fatalf("resumed payload does not lead with the answer:\n%.200s", payload)
	}
	for _, unwanted := range []string{"OBSTACLE: seat", "TRIED:", designSeatBoilerplate} {
		if strings.Contains(payload, unwanted) {
			t.Fatalf("resumed payload repeats %q", unwanted)
		}
	}
}

// With no recorded report, the orphaned answer is empty, so the committed body, not a notice or the
// prompt, is what a resumed reply leads with.
func TestOrphanedDesignAnswerWithNoReportIsEmpty(t *testing.T) {
	c := item.Conflict{Text: "OBSTACLE: seat\n" + designSeatBoilerplate, DesignRunID: "run-d"}
	if got := orphanedDesignAnswer(c, "run-d"); got != "" {
		t.Fatalf("orphaned answer with no report = %q, want empty", got)
	}
}

// A stale answer an older design run stored on the conflict never stands in for the landed run's
// answer when the landed run left no report: the orphaned answer stays empty.
func TestOrphanedDesignAnswerIgnoresStaleStoredAnswer(t *testing.T) {
	const stale = "Old run-old answer: take the coarse lock."
	prompt := "OBSTACLE: seat\nTRIED: " + strings.Repeat("two lock orders deadlocked; ", 150) + "\n" + designSeatBoilerplate + "\nRESULT: blocked"
	c := item.Conflict{
		Text:              prompt + "\n\nDesign run run-old:\n" + stale + "\nRESULT: blocked",
		DesignRunID:       "run-d",
		DesignAnswer:      stale,
		DesignAnswerRunID: "run-old",
		AnswerDetail:      stale,
	}
	if got := orphanedDesignAnswer(c, "run-d"); got != "" {
		t.Fatalf("orphaned answer carries a stale answer: %q", got)
	}
}

package drain

import (
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestParkedLeftUndoneInvalidAnswersTheOpenCall checks that a rejected parked
// land(left_undone=[...]) answers the worker's open offered call (a call that blocks) as a refusal
// carrying the actionable detail, rather than leaving the call open.
func TestParkedLeftUndoneInvalidAnswersTheOpenCall(t *testing.T) {
	f, l, itemID := splitFixture(t)
	const runID = "run-lu-invalid"
	const callID = "call-lu-invalid"
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, callID, landingCall{
			landingOffer: landingOffer{CallID: callID, Tool: "land", Base: base, Transcript: "/nonexistent/session.jsonl"},
			ItemID:       itemID,
			RunID:        runID,
			SessionID:    "55555555-5555-4555-8555-555555555555",
			RunLog:       l.laneDirPath("lane-1") + "/" + runID + ".log",
			Worktree:     l.laneTarget("lane-1"),
			Capability:   run.EndingCallBlocks,
		}, l.cfg.Now())
	})

	detail := "Rejected: quote-mismatch; name a filer criterion_id or a verbatim quote and call land again"
	var pub *landingAnswerPublication
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		pub, err = l.answerLandingRefusal(tx, Candidate{ItemID: itemID, RunID: runID}, refusalPayload{Step: RefusalLeftUndoneInvalid, Detail: detail}, refusalEvidence{}, time.Now().UTC())
		return err
	})
	if pub == nil {
		t.Fatalf("%s left the offered call open; want an answer", RefusalLeftUndoneInvalid)
	}
	if pub.Answer.Kind != "refused" || pub.Answer.Stage != "left-undone" {
		t.Fatalf("answer = kind %q stage %q, want refused/left-undone", pub.Answer.Kind, pub.Answer.Stage)
	}
	if !strings.Contains(pub.Answer.Text, detail) {
		t.Fatalf("answer text lacks the refusal detail:\n%s", pub.Answer.Text)
	}
}

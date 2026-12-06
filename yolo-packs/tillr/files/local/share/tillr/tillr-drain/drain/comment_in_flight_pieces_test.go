package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/designsettle"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const inFlightDoc = "docs/design/example.md"

type inFlightFixture struct {
	f      refusalLoopFixture
	l      *Loop
	server string
}

func newInFlightFixture(t *testing.T, planStage string) (*inFlightFixture, func()) {
	f, l, _ := commentFixture(t, "")
	number := 1
	server := stubReview(t, &number)
	writeForkFile(t, filepath.Join(f.root, "docs/design/example-plan.md"), "---\nstage: "+planStage+"\n---\n\n# Plan\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "docs: fixture plan")
	for _, id := range []string{"item-example-a", "item-example-b"} {
		id := id
		fixtureWrite(t, f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id,title,state,design_doc,updated_at) VALUES(?,?,?,?,0)`, id, id, StateInQueue, inFlightDoc)
			return err
		})
	}
	return &inFlightFixture{f: f, l: l, server: server.URL}, server.Close
}

func (x *inFlightFixture) setState(t *testing.T, id, state string) {
	t.Helper()
	fixtureWrite(t, x.f, func(tx *store.Tx) error {
		if state == StateInProgress {
			if _, err := tx.Exec(`DROP TRIGGER IF EXISTS items_sm_update`); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id=?`, state, id)
		return err
	})
}

func (x *inFlightFixture) gate(t *testing.T, id string) (handled bool, err error, result *LoopResult) {
	t.Helper()
	result = &LoopResult{}
	handled, err = x.l.gateAgainstDesignComment(context.Background(), Candidate{ItemID: id, RunID: "run-" + id, LaneID: "lane-1"}, result)
	return handled, err, result
}

func (x *inFlightFixture) items(t *testing.T, like string) []string {
	t.Helper()
	var ids []string
	s, err := store.OpenRead(context.Background(), x.f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, e := r.Query(`SELECT item_id FROM items WHERE item_id LIKE ? ORDER BY item_id`, like)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				return e
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

// A prose-only comment: the candidate waits while the batch is open, then lands untouched.
// Nothing is refused, no follow-up is filed, and main keeps its commits.
func TestCommentInFlightProseOnlyWastesNoWork(t *testing.T) {
	x, done := newInFlightFixture(t, "DECIDED")
	defer done()
	id := takeFixtureComment(t, x.f, x.server)
	tip := runGit(t, x.f.root, "rev-parse", TrunkRef)
	handled, err, result := x.gate(t, "item-example-b")
	if !handled || err != errCommentInFlightHeld || result.Rejected != 0 {
		t.Fatalf("open batch: handled=%v err=%v rejected=%d", handled, err, result.Rejected)
	}
	fixtureWrite(t, x.f, func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, id, "answered", "fixture", x.l.cfg.Now())
		return err
	})
	if handled, err, result = x.gate(t, "item-example-b"); handled || err != nil || result.Rejected != 0 {
		t.Fatalf("settled prose comment must let the candidate land: handled=%v err=%v rejected=%d", handled, err, result.Rejected)
	}
	x.setState(t, "item-example-a", StateLanded)
	if err := x.l.fileCommentFollowups(context.Background(), id, inFlightDoc, commentOutcome{Outcome: 2, PlanStage: "DECIDED", PlanCurrent: true}); err != nil {
		t.Fatal(err)
	}
	if got := x.items(t, "item-followup-%"); len(got) != 0 {
		t.Fatalf("prose-only comment filed follow-ups: %v", got)
	}
	if got := runGit(t, x.f.root, "rev-parse", TrunkRef); got != tip {
		t.Fatalf("main moved: %s -> %s", tip, got)
	}
}

// A requirement-changing comment after an earlier slice landed: the landed slice is never
// reverted and gets one follow-up (idempotently); the in-gate slice is sent back.
func TestCommentInFlightRequirementChangeReworksAndFollowsUp(t *testing.T) {
	x, done := newInFlightFixture(t, "SKETCH")
	defer done()
	x.setState(t, "item-example-a", StateLanded)
	id := takeFixtureComment(t, x.f, x.server)
	tip := runGit(t, x.f.root, "rev-parse", TrunkRef)
	if handled, err, _ := x.gate(t, "item-example-b"); !handled || err != errCommentInFlightHeld {
		t.Fatalf("open batch must hold: handled=%v err=%v", handled, err)
	}
	fixtureWrite(t, x.f, func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, id, "answered", "fixture", x.l.cfg.Now())
		return err
	})
	handled, err, result := x.gate(t, "item-example-b")
	if !handled || err != nil || result.Rejected != 1 || result.RefusedSteps[RefusalFence] != 1 {
		t.Fatalf("settled requirement change must send the candidate back: handled=%v err=%v result=%+v", handled, err, result)
	}
	out := commentOutcome{Outcome: 2, PlanStage: "SKETCH"}
	for i := 0; i < 2; i++ {
		if err := x.l.fileCommentFollowups(context.Background(), id, inFlightDoc, out); err != nil {
			t.Fatal(err)
		}
	}
	want := designsettle.FollowupItemID(inFlightDoc, "item-example-a", id)
	if got := x.items(t, "item-followup-%"); len(got) != 1 || got[0] != want {
		t.Fatalf("follow-ups = %v, want exactly [%s]", got, want)
	}
	var followupDoc string
	s, err := store.OpenRead(context.Background(), x.f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT design_doc FROM items WHERE item_id = ?`, want).Scan(&followupDoc)
	}); err != nil {
		_ = s.Close()
		t.Fatal(err)
	}
	_ = s.Close()
	if followupDoc != inFlightDoc {
		t.Fatalf("follow-up design_doc = %q, want %q", followupDoc, inFlightDoc)
	}
	if got := runGit(t, x.f.root, "rev-parse", TrunkRef); got != tip {
		t.Fatalf("main was rewritten: %s -> %s", tip, got)
	}
}

// A second comment before the first settles keeps the hold across both batches (D-DT8).
func TestCommentInFlightChainedBatchesKeepHold(t *testing.T) {
	x, done := newInFlightFixture(t, "DECIDED")
	defer done()
	first := takeFixtureComment(t, x.f, x.server)
	x.setState(t, first, StateInProgress) // a running batch is followed by a second one
	number := 2
	server := stubReview(t, &number)
	defer server.Close()
	second := takeFixtureComment(t, x.f, server.URL)
	if first == second {
		t.Fatalf("expected two batches, got one: %s", first)
	}
	closeBatch := func(id string) { x.setState(t, id, "closed") }
	closeBatch(first)
	if handled, err, _ := x.gate(t, "item-example-b"); !handled || err != errCommentInFlightHeld {
		t.Fatalf("hold must survive the first batch settling: handled=%v err=%v", handled, err)
	}
	closeBatch(second)
	if handled, err, _ := x.gate(t, "item-example-b"); handled || err != nil {
		t.Fatalf("hold must release once the last batch settles: handled=%v err=%v", handled, err)
	}
}

// A running worker of the commented design gets the comments in its scratch directory,
// including queued chained batches before they are staged.
func TestCommentInFlightForwardsToRunningWorker(t *testing.T) {
	x, done := newInFlightFixture(t, "DECIDED")
	defer done()
	id := takeFixtureComment(t, x.f, x.server)
	fixtureWrite(t, x.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('run-b','item-example-b','lane-1','fixture','running',0,0)`)
		return err
	})
	if err := x.l.forwardCommentsToRunningPieces(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	notePath := filepath.Join(x.l.laneDirPath("lane-1"), "scratch", "run-b", designsettle.OwnerCommentsFile)
	raw, err := os.ReadFile(notePath)
	if err != nil || !strings.Contains(string(raw), "Why this shape?") {
		t.Fatalf("forwarded note = %q, err=%v", raw, err)
	}
	x.setState(t, id, StateInProgress)
	number := 2
	server2 := stubReview(t, &number)
	defer server2.Close()
	_ = takeFixtureComment(t, x.f, server2.URL)
	if err := x.l.forwardOpenCommentsToRunningPieces(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(notePath)
	if err != nil || !strings.Contains(string(raw), "Why this shape?") {
		t.Fatalf("forwarded note after second batch = %q, err=%v", raw, err)
	}
}

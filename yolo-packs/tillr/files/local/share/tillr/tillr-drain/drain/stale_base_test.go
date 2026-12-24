package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestInvalidStaleStatemapRouteAppendsNothing(t *testing.T) {
	f, l := passFixture(t, "item-a")
	ctx := context.Background()

	err := fixtureWriteError(f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ""})
		return err
	})
	if !errors.Is(err, holdlifecycle.ErrUndeclaredTransition) {
		t.Fatalf("invalid raise_fault err = %v, want ErrUndeclaredTransition", err)
	}

	err = fixtureWriteError(f, func(tx *store.Tx) error {
		return appendStaleBaseFindingTx(ctx, tx, staleBase{
			ItemID: "item-a",
			RunID:  "run-a",
		}, l.cfg.Now().UTC(), holdlifecycle.SettleStaleBaseInput{
			ItemID:        "item-a",
			RunID:         "run-a",
			LaneClean:     true,
			WorkPreserved: true,
			RestartSafe:   true,
		})
	})
	if !errors.Is(err, holdlifecycle.ErrUndeclaredTransition) {
		t.Fatalf("invalid settle_stale_base err = %v, want ErrUndeclaredTransition", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if len(faults) != 0 {
			t.Fatalf("invalid routes appended item faults: %+v", faults)
		}
		var stale int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.stale-base'`).Scan(&stale); err != nil {
			return err
		}
		if stale != 0 {
			t.Fatalf("invalid route appended %d stale findings", stale)
		}
		return nil
	})
}

// writeBlock writes an item's whole-file definition (its body_ref names no anchor).
func writeBlock(t *testing.T, root, id, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "briefs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(root, "briefs", id+".md"), "<!-- tillr: item id=\""+id+"\" paths=\"tools/"+id+"/\" -->\n"+text+"\n")
}

func commitBlock(t *testing.T, root, id, text string) string {
	t.Helper()
	writeBlock(t, root, id, text)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "block "+id+": "+text)
	return runGit(t, root, "rev-parse", TrunkRef)
}

func decisionFor(t *testing.T, l *Loop, id string) plannedApplication {
	t.Helper()
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == id {
			return p
		}
	}
	t.Fatalf("%s missing from the plan", id)
	return plannedApplication{}
}

func staleBaseEvents(t *testing.T, f refusalLoopFixture) []string {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	ids := []string{}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT object_id FROM events WHERE kind=? ORDER BY seq`, staleBaseKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func conflictOf(t *testing.T, f refusalLoopFixture, id string) (item.Conflict, bool) {
	t.Helper()
	var (
		c  item.Conflict
		ok bool
	)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		cs, err := item.ReadConflicts(tx.Reader())
		c, ok = cs[id]
		return err
	})
	return c, ok
}

// The planner syncs an item's block at the trunk tip. A proved commit carrying an
// older version (or none) of that block is not a base the item may be staged on: the
// claim cuts its lane from the oldest trunk commit that carries the block, without
// waiting for a proof and without taking the rest of the unproved range.
func TestLaneBaseCutsALaneFromTheCommitCarryingItsBlock(t *testing.T) {
	for _, mode := range []string{"amended", "added"} {
		t.Run(mode, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET body_ref = 'briefs/' || item_id || '.md'`)
				return err
			})
			green := runGit(t, f.root, "rev-parse", TrunkRef)
			if mode == "amended" {
				green = commitBlock(t, f.root, "item-a", "- **c1:** the first version")
			}
			runGit(t, f.root, "update-ref", GreenRef, green)
			carrier := commitBlock(t, f.root, "item-a", "- **c1:** the amended version the planner synced")
			runGit(t, f.root, "commit", "--allow-empty", "-qm", "later unproved trunk work")
			tip := runGit(t, f.root, "rev-parse", TrunkRef)
			p := decisionFor(t, l, "item-a")
			if p.decision.Action != ActionDispatch {
				t.Fatalf("an item whose block is newer than green waits: %+v", p.decision)
			}
			ok, work, err := l.applyPlan(context.Background(), p, tip, l.cfg.Now())
			if err != nil || !ok || work == nil {
				t.Fatalf("claim: %v %v %+v", err, ok, work)
			}
			if work.BaseSHA != carrier {
				t.Fatalf("base=%s want the commit carrying the block %s (green %s, tip %s)", work.BaseSHA, carrier, green, tip)
			}
		})
	}
}

func TestLaneBaseKeepsGreenWhenItCarriesTheBlock(t *testing.T) {
	f, l := passFixture(t, "item-a")
	green := commitBlock(t, f.root, "item-a", "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, green)
	commitBlock(t, f.root, "item-b", "- **c1:** another item's block")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), decisionFor(t, l, "item-a"), tip, l.cfg.Now())
	if err != nil || !ok || work.BaseSHA != green {
		t.Fatalf("claim moved off green: %v %v %+v", err, ok, work)
	}
}

func TestLaneBaseTipPolicyDoesNotWaitForTheBlock(t *testing.T) {
	f, l := passFixture(t, "item-a")
	green := commitBlock(t, f.root, "item-a", "- **c1:** the first version")
	runGit(t, f.root, "update-ref", GreenRef, green)
	commitBlock(t, f.root, "item-a", "- **c1:** amended")
	if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config", "tillr", "gate-policy.json"), `{"lane_base":"tip"}`)
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "tip policy")
	l.gatePolicy.LaneBase = "tip"
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch {
		t.Fatalf("tip policy held: %+v", d)
	}
}

// staleDispatch claims item-a on a proved commit carrying the block's first version
// while the planner has already read an amendment, which the trunk then commits. It
// returns the claimed work and the commit that carried the amendment.
func staleDispatch(t *testing.T, f refusalLoopFixture, l *Loop, id string) (*pendingWork, string) {
	t.Helper()
	base := commitBlock(t, f.root, id, "- **c1:** the first version")
	runGit(t, f.root, "update-ref", GreenRef, base)
	writeBlock(t, f.root, id, "- **c1:** the amended version the planner synced")
	p := decisionFor(t, l, id)
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok || work == nil || work.BaseSHA != base {
		t.Fatalf("claim: %v %v %+v", err, ok, work)
	}
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "commit the amendment the planner read")
	return work, runGit(t, f.root, "rev-parse", TrunkRef)
}

func settleBlocked(t *testing.T, f refusalLoopFixture, l *Loop, d Decision, base string) {
	t.Helper()
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	outcome := l.settle(context.Background(), d, rec, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: My item block is missing from the staged base.\n"+ReportFooter+" blocked\n", base, "tick", l.cfg.Now(), &LoopResult{}, &PassTiming{}, nil, false)
	if outcome.err != nil || outcome.stop != "" {
		t.Fatalf("settle: %+v", outcome)
	}
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}
}

// A worker that stops because its base lacks its own block is reporting the staging,
// not the item: no design or owner conflict, and the next dispatch restages it.
func TestStaleBaseBlockedReportRestagesWithoutAConflict(t *testing.T) {
	f, l := passFixture(t, "item-a")
	if s, err := store.Open(context.Background(), f.storePath, true); err != nil {
		t.Fatal(err)
	} else {
		seedRefusalItemWithBodyRef(t, s, "item-a", l.cfg.Now(), "briefs/item-a.md")
		s.Close()
	}
	work, amended := staleDispatch(t, f, l, "item-a")
	settleBlocked(t, f, l, work.Decision, work.BaseSHA)
	if c, ok := conflictOf(t, f, "item-a"); ok {
		t.Fatalf("a stale-base report became a conflict: %+v", c)
	}
	if got := staleBaseEvents(t, f); len(got) != 1 || got[0] != work.Decision.RunRequest.RunID {
		t.Fatalf("stale-base record: %v", got)
	}
	// The proved commit still lacks the amendment. The restage does not wait for the
	// proof: it is cut from the commit that carries the block.
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.Reason != ReasonRestagedStaleBase {
		t.Fatalf("stale base not restaged: %+v", p.decision)
	}
	ok, next, err := l.applyPlan(context.Background(), p, amended, l.cfg.Now())
	if err != nil || !ok || next.BaseSHA != amended {
		t.Fatalf("restage claim: %v %v %+v", err, ok, next)
	}
}

// A report on a base that carried the block is the worker's real question.
func TestBlockedReportOnASufficientBaseStillRaisesAConflict(t *testing.T) {
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'briefs/' || item_id || '.md'`)
		return err
	})
	base := commitBlock(t, f.root, "item-a", "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, base)
	p := decisionFor(t, l, "item-a")
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", err, ok)
	}
	commitBlock(t, f.root, "item-b", "- **c1:** an unrelated block")
	settleBlocked(t, f, l, work.Decision, base)
	if c, ok := conflictOf(t, f, "item-a"); !ok || c.Status != "raised" || c.WaitingOn != "design" {
		t.Fatalf("real block report lost its conflict: %+v", c)
	}
	if got := staleBaseEvents(t, f); len(got) != 0 {
		t.Fatalf("sufficient base recorded stale: %v", got)
	}
}

// An owner conflict already raised from a stale base is answered by the loop at its
// next pass; a conflict raised on a base that carried the block is left to the owner.
func TestStaleBaseReleasesAnExistingOwnerConflict(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	if s, err := store.Open(context.Background(), f.storePath, true); err != nil {
		t.Fatal(err)
	} else {
		seedRefusalItemWithBodyRef(t, s, "item-a", l.cfg.Now(), "briefs/item-a.md")
		seedRefusalItemWithBodyRef(t, s, "item-b", l.cfg.Now(), "briefs/item-b.md")
		s.Close()
	}
	// item-b's block is in the proved commit staleDispatch records.
	commitBlock(t, f.root, "item-b", "- **c1:** item-b's only version")
	staleWork, amended := staleDispatch(t, f, l, "item-a")
	pb := decisionFor(t, l, "item-b")
	ok, realWork, err := l.applyPlan(context.Background(), pb, amended, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("claim item-b: %v %v", err, ok)
	}
	if realWork.BaseSHA != staleWork.BaseSHA {
		t.Fatalf("item-b base=%s want %s", realWork.BaseSHA, staleWork.BaseSHA)
	}
	for _, w := range []*pendingWork{staleWork, realWork} {
		d := w.Decision
		rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if err := applyTerminal(tx, rec); err != nil {
				return err
			}
			status, waiting := "owner", "owner"
			if d.ItemID == "item-b" {
				status, waiting = "whale", "whale"
			}
			return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-" + d.RunRequest.RunID, ItemID: d.ItemID, RunID: d.RunRequest.RunID, BodyRef: "briefs/" + d.ItemID + ".md", Text: "# run report\nneeds escalation", Status: status, WaitingOn: waiting, BlockedCriteria: []string{}}, l.cfg.Now())
		})
		if err := l.markExamined(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.releaseStaleBaseConflicts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.WaitingOn != "build" || !strings.Contains(c.Text, "Stale base") {
		t.Fatalf("stale owner conflict not answered: %+v", c)
	}
	if c, _ := conflictOf(t, f, "item-b"); c.Status != "whale" || c.WaitingOn != "whale" {
		t.Fatalf("real whale conflict touched: %+v", c)
	}
	if got := staleBaseEvents(t, f); len(got) != 1 || got[0] != staleWork.Decision.RunRequest.RunID {
		t.Fatalf("stale-base record: %v", got)
	}
	// A second pass reads nothing new and writes nothing.
	before := eventCount(t, f.storePath)
	if err := l.releaseStaleBaseConflicts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, f.storePath); got != before {
		t.Fatalf("second pass wrote %d event(s)", got-before)
	}
	pa := decisionFor(t, l, "item-a")
	if pa.decision.Action != ActionDispatch || pa.decision.Reason != ReasonConflictAnswered {
		t.Fatalf("released conflict did not restage: %+v", pa.decision)
	}
	if ok, next, err := l.applyPlan(context.Background(), pa, amended, l.cfg.Now()); err != nil || !ok || next.BaseSHA != amended {
		t.Fatalf("restage base: %v %v %+v (want %s)", err, ok, next, amended)
	}
	if d := decisionFor(t, l, "item-b").decision; d.Action != ActionHold || d.Reason != ReasonConflictWhale {
		t.Fatalf("whale hold lost: %+v", d)
	}
}

// A design run answering a conflict whose raising run was staged on a stale base is
// not asked to rule on it: the loop answers the conflict as a restage, whatever the
// design run reported, rather than handing it to the owner.
func TestStaleBaseDesignRunReportDoesNotReachTheOwner(t *testing.T) {
	f, l := passFixture(t, "item-a")
	if s, err := store.Open(context.Background(), f.storePath, true); err != nil {
		t.Fatal(err)
	} else {
		seedRefusalItemWithBodyRef(t, s, "item-a", l.cfg.Now(), "briefs/item-a.md")
		s.Close()
	}
	l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"design": {"fixture"}}
	work, amended := staleDispatch(t, f, l, "item-a")
	d := work.Decision
	rec := run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), EndCause: run.EndNormalExit, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{ConflictID: "conflict-" + rec.RunID, ItemID: "item-a", RunID: rec.RunID, BodyRef: "briefs/item-a.md", Text: "# run report\nblock missing", Status: "raised", WaitingOn: "design", BlockedCriteria: []string{}}, l.cfg.Now())
	})
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	p := decisionFor(t, l, "item-a")
	if p.decision.Action != ActionDispatch || p.decision.BlockConflict == nil {
		t.Fatalf("design seat not dispatched: %+v", p.decision)
	}
	ok, design, err := l.applyPlan(context.Background(), p, amended, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("design claim: %v %v", err, ok)
	}
	// The design seat is not cut from the same stale proved commit either.
	if design.BaseSHA != amended {
		t.Fatalf("design base=%s want %s", design.BaseSHA, amended)
	}
	settleBlocked(t, f, l, design.Decision, design.BaseSHA)
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.WaitingOn != "build" {
		t.Fatalf("stale-base conflict reached %s/%s: %+v", c.Status, c.WaitingOn, c)
	}
	if next := decisionFor(t, l, "item-a").decision; next.Action != ActionDispatch || next.Reason != ReasonConflictAnswered {
		t.Fatalf("answered stale base did not restage: %+v", next)
	}
}

func TestReopenedSyncDesignItemUsesPlanSeatAndFloorsBaseAtPriorLanding(t *testing.T) {
	f, l := passFixture(t, "item-design-seat-profiles")
	l.gatePolicy.LaneBase = "green"
	l.cfg.Policy.Seats = map[string]string{"design": "fixture", "plan": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"design": {"fixture"}, "plan": {"fixture"}}

	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "seat-profiles.md"), "---\nstage: DRAFT\n---\n# Seat profiles\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "draft design doc")
	green := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, green)

	// Attempt 3 landed DECIDED on trunk while refs/tillr/green still lags at green.
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "seat-profiles.md"), "---\nstage: DECIDED\nstatus: accepted\n---\n# Seat profiles\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "land decided design doc")
	priorLanding := runGit(t, f.root, "rev-parse", TrunkRef)

	frozenGraph := `{"name":"single-worker","version":1,"stages":[{"id":"work","kind":"agent","seat":"design","access":"write"}],"edges":[]}`
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat='plan', body_ref='docs/design/seat-profiles.md' WHERE item_id='item-design-seat-profiles'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES('item-design-seat-profiles', 'single-worker@v1', 'implicit', ?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow, source=excluded.source, graph=excluded.graph`, frozenGraph); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES('l-3', 'item-design-seat-profiles', 'run-3', 'v-3', 'landed', ?, ?, ?, ?, 1)`, green, priorLanding, green, priorLanding)
		return err
	})

	p := decisionFor(t, l, "item-design-seat-profiles")
	if p.decision.Action != ActionDispatch {
		t.Fatalf("reopened sync-design item decision = %+v, want dispatch", p.decision)
	}
	if p.decision.Workflow == nil || len(p.decision.Workflow.Stages) == 0 || p.decision.Workflow.Stages[0].Seat != "plan" {
		t.Fatalf("reopened workflow stages = %+v, want work stage seat=plan", p.decision.Workflow)
	}
	ok, work, err := l.applyPlan(context.Background(), p, priorLanding, l.cfg.Now())
	if err != nil || !ok || work == nil {
		t.Fatalf("applyPlan reopened item: ok=%v work=%+v err=%v", ok, work, err)
	}
	if work.BaseSHA != priorLanding || work.Decision.NodeBaseSHA != priorLanding {
		t.Fatalf("reopened base = (%s, %s), want prior landing %s (not lagging green %s)", work.BaseSHA, work.Decision.NodeBaseSHA, priorLanding, green)
	}
}

func TestBlockBaseDoesNotRegressGreenPastPriorLanding(t *testing.T) {
	f, l := passFixture(t, "item-design-seat-profiles")
	l.gatePolicy.LaneBase = "green"
	l.cfg.Policy.Seats = map[string]string{"plan": "fixture", "build": "fixture", "verify": "fixture"}
	l.cfg.Policy.SeatLists = map[string][]string{"plan": {"fixture"}, "build": {"fixture"}, "verify": {"fixture"}}

	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs", "design", "seat-profiles.md"), "---\nstage: DECIDED\n---\n# Seat profiles\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "prior landing")
	priorLanding := runGit(t, f.root, "rev-parse", TrunkRef)

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "newer proved green")
	newerGreen := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, newerGreen)

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "unproved tip")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET seat='plan', body_ref='docs/design/seat-profiles.md' WHERE item_id='item-design-seat-profiles'`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES('l-3', 'item-design-seat-profiles', 'run-3', 'v-3', 'landed', ?, ?, ?, ?, 1)`, priorLanding, priorLanding, priorLanding, priorLanding)
		return err
	})

	p := decisionFor(t, l, "item-design-seat-profiles")
	if p.decision.Action != ActionDispatch {
		t.Fatalf("decision = %+v, want dispatch", p.decision)
	}
	ok, work, err := l.applyPlan(context.Background(), p, tip, l.cfg.Now())
	if err != nil || !ok || work == nil {
		t.Fatalf("applyPlan: ok=%v work=%+v err=%v", ok, work, err)
	}
	if work.BaseSHA != newerGreen || work.Decision.NodeBaseSHA != newerGreen {
		t.Fatalf("base = (%s, %s), want newer green %s (not regressed to %s)", work.BaseSHA, work.Decision.NodeBaseSHA, newerGreen, priorLanding)
	}
}

func TestStaleGreenWithLandedBlockedByDependency(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-t1", "item-t2")
	l.gatePolicy.LaneBase = "green"

	staleGreen := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, staleGreen)

	// Populate cached trunk at staleGreen before item-t1 lands (simulating rolling-unknown).
	if _, err := l.refreshTrunkCache(ctx, staleGreen); err != nil {
		t.Fatalf("refreshTrunkCache: %v", err)
	}

	// item-t1 lands after staleGreen.
	if err := os.MkdirAll(filepath.Join(f.root, "internal", "dep"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "internal", "dep", "dep.go"), "package dep\n")
	runGit(t, f.root, "add", "internal/dep/dep.go")
	runGit(t, f.root, "commit", "-qm", "item-t1 landed")
	c1 := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-t1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-t2','item-t1','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-t1','item-t1','run-t1','v-t1','landed',?,?,?,?,1)`, staleGreen, c1, staleGreen, c1)
		return err
	})

	// 1) Pure pass after NoteTrunkLanding holds item-t2 on trunk-unproved instead of dispatching on staleGreen.
	l.actors.NoteTrunkLanding(c1)
	l.actors.Active.Store(true)
	t.Cleanup(func() { l.actors.Active.Store(false) })
	var gen string
	plans, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
	if err != nil {
		t.Fatalf("passPlansMode: %v", err)
	}
	var found bool
	for _, p := range plans {
		if p.decision.ItemID == "item-t2" {
			found = true
			if p.decision.Action != ActionHold || p.decision.Reason != ReasonTrunkUnproved {
				t.Fatalf("purePass item-t2 decision = %+v, want hold on %s (not dispatched on stale green %s)", p.decision, ReasonTrunkUnproved, staleGreen)
			}
		}
	}
	if !found {
		t.Fatalf("item-t2 missing from plans: %+v", plans)
	}
	l.actors.Active.Store(false)

	// 2) When selecting base_sha directly (e.g. LaneBase=tip or BlockBaseAt), base_sha is at/after c1, never staleGreen.
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, bErr := blockBaseAt(ctx, r, f.root, staleGreen, c1, "item-t2")
		if bErr != nil {
			t.Fatalf("blockBaseAt: %v", bErr)
		}
		if got != c1 {
			t.Fatalf("blockBaseAt = %s, want %s (not stale green %s)", got, c1, staleGreen)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStageRefusesResettingWorktreeBackwardPastLandedBlockedBy(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-t3", "item-t4")
	staleGreen := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, staleGreen)

	// item-t3 lands creating internal/storegc/gc.go after staleGreen.
	if err := os.MkdirAll(filepath.Join(f.root, "internal", "storegc"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "internal", "storegc", "gc.go"), "package storegc\n")
	runGit(t, f.root, "add", "internal/storegc/gc.go")
	runGit(t, f.root, "commit", "-qm", "item-t3 landed")
	c3 := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-t3'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-t4','item-t3','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-t3','item-t3','run-t3','v-t3','landed',?,?,?,?,1)`, staleGreen, c3, staleGreen, c3)
		return err
	})

	// Stage item-t4's worktree initially at c3.
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	specAtC3 := StageSpec{
		LaneID:     "item-t4",
		ItemID:     "item-t4",
		RunID:      "run-t4-1",
		Backend:    "fixture",
		BaseSHA:    c3,
		WorkingDir: WorktreeDir,
		TimeoutMS:  60000,
	}
	if err := stager.Stage(ctx, specAtC3); err != nil {
		t.Fatalf("initial Stage at c3: %v", err)
	}
	wt := filepath.Join(f.laneRoot, "item-t4", WorktreeDir)
	if _, err := os.Stat(filepath.Join(wt, "internal", "storegc", "gc.go")); err != nil {
		t.Fatalf("expected internal/storegc/gc.go at c3: %v", err)
	}

	// Attempt to re-stage onto staleGreen: must refuse without resetting the worktree backward.
	specStale := specAtC3
	specStale.RunID = "run-t4-2"
	specStale.BaseSHA = staleGreen
	var lr *LaneRefusalError
	if err := stager.Stage(ctx, specStale); !errors.As(err, &lr) || lr.Reason != ReasonStaleBase {
		t.Fatalf("Stage on staleGreen = %v, want %s refusal", err, ReasonStaleBase)
	}
	if head := runGit(t, wt, "rev-parse", "HEAD"); head != c3 {
		t.Fatalf("worktree HEAD = %s, want %s (must not reset backward to staleGreen %s)", head, c3, staleGreen)
	}
	if _, err := os.Stat(filepath.Join(wt, "internal", "storegc", "gc.go")); err != nil {
		t.Fatalf("internal/storegc/gc.go was stripped: %v", err)
	}
}

func TestStageDispatchesWorkflowContinuationRebasesOntoLandedBlocker(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-blocker", "item-cont")
	var report bytes.Buffer
	l.cfg.Report = &report
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

	wf := &Workflow{
		Name: "two-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece1.txt"}}},
			{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
	}

	// Stage item-cont on its retained lane at oldBase and commit piece1 work (unlanded continuation commit).
	stager := &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	l.cfg.Stage = stager
	if err := stager.Stage(ctx, StageSpec{
		LaneID:     "item-cont",
		ItemID:     "item-cont",
		RunID:      "run-cont-1",
		Backend:    "fixture",
		BaseSHA:    oldBase,
		WorkingDir: WorktreeDir,
		TimeoutMS:  60000,
		Node:       &wf.Stages[0],
	}); err != nil {
		t.Fatalf("initial Stage at oldBase: %v", err)
	}
	laneDir := l.laneDirPath("item-cont")
	wt := l.laneTarget("item-cont")
	writeForkFile(t, filepath.Join(wt, "piece1.txt"), "piece 1 work\n")
	runGit(t, wt, "add", "piece1.txt")
	runGit(t, wt, "commit", "-qm", "piece1 work")
	p1Head := runGit(t, wt, "rev-parse", "HEAD")

	// item-blocker lands on trunk AFTER oldBase, with no trunk-green.json written to item-cont's lane.
	writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
	runGit(t, f.root, "add", "blocker.txt")
	runGit(t, f.root, "commit", "-qm", "item-blocker landed")
	blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-cont','item-blocker','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
			oldBase, blockerSHA, oldBase, blockerSHA)
		return err
	})

	d := Decision{
		Action:         ActionDispatch,
		ItemID:         "item-cont",
		LaneID:         "item-cont",
		Workflow:       wf,
		NodeIndex:      1,
		NodeBaseSHA:    p1Head,
		NodeStartRunID: "run-cont-1",
		Attempt:        1,
		RunRequest: &run.Request{
			RunID:      "run-cont-2",
			ItemID:     "item-cont",
			LaneID:     "item-cont",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{
			Decision: d,
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})
	staged, err := l.stageDispatches(ctx, []Decision{d}, blockerSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged = %d, want 1 (lane must stage and dispatch, not hold on stale-base)\n%s", len(staged), report.String())
	}
	if l.laneRefusedNow {
		t.Fatalf("laneRefusedNow = true, want false")
	}
	newHead := runGit(t, wt, "rev-parse", "HEAD")
	if staged[0].NodeBaseSHA != newHead || newHead == p1Head || newHead == blockerSHA {
		t.Fatalf("staged NodeBaseSHA = %s (HEAD=%s), want rebased commit distinct from %s and %s",
			staged[0].NodeBaseSHA, newHead, p1Head, blockerSHA)
	}
	if ok, err := containsCommit(ctx, f.root, blockerSHA, newHead); err != nil || !ok {
		t.Fatalf("rebased HEAD %s does not descend from landed blocker %s (ok=%v err=%v)", newHead, blockerSHA, ok, err)
	}
	if raw, err := os.ReadFile(filepath.Join(wt, "piece1.txt")); err != nil || string(raw) != "piece 1 work\n" {
		t.Fatalf("piece1.txt after rebase = %q, %v; want preserved continuation commit", string(raw), err)
	}
	if got := l.laneFile("item-cont", ItemBaseSHAFile); got != blockerSHA {
		t.Fatalf("ItemBaseSHAFile = %s, want %s", got, blockerSHA)
	}
	if got := l.laneFile("item-cont", BaseSHAFile); got != newHead {
		t.Fatalf("BaseSHAFile = %s, want %s", got, newHead)
	}
	briefRaw, err := os.ReadFile(filepath.Join(laneDir, BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	brief := string(briefRaw)
	if !strings.Contains(brief, "- **Base sha:** "+newHead) {
		t.Fatalf("brief missing updated Base sha %s:\n%s", newHead, brief)
	}
	if !strings.Contains(brief, "Base advanced:") {
		t.Fatalf("brief missing Base advanced note:\n%s", brief)
	}
}

func TestStageDispatchesWorkflowRestartAdvancesStaleBaseOntoLandedBlocker(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-blocker", "item-restart")
	var report bytes.Buffer
	l.cfg.Report = &report
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

	wf := &Workflow{
		Name: "two-piece", Version: 1,
		Stages: []WorkflowStage{
			{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece1.txt"}}},
			{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
		},
	}

	stager := &LaneStager{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		Now:      l.cfg.Now,
	}
	l.cfg.Stage = stager
	if err := stager.Stage(ctx, StageSpec{
		LaneID:     "item-restart",
		ItemID:     "item-restart",
		RunID:      "run-restart-1",
		Backend:    "fixture",
		BaseSHA:    oldBase,
		WorkingDir: WorktreeDir,
		TimeoutMS:  60000,
		Node:       &wf.Stages[0],
	}); err != nil {
		t.Fatalf("initial Stage at oldBase: %v", err)
	}

	// item-blocker lands on trunk AFTER oldBase.
	writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
	runGit(t, f.root, "add", "blocker.txt")
	runGit(t, f.root, "commit", "-qm", "item-blocker landed")
	blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-restart','item-blocker','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
			oldBase, blockerSHA, oldBase, blockerSHA)
		return err
	})

	// WorkflowRestart at NodeIndex 0 with NodeBaseSHA=oldBase (and no prior run commit)
	// previously set spec.BaseSHA=oldBase and hit refuseStaleBlockedByBase -> ReasonStaleBase.
	d := Decision{
		Action:          ActionDispatch,
		ItemID:          "item-restart",
		LaneID:          "item-restart",
		Workflow:        wf,
		NodeIndex:       0,
		NodeBaseSHA:     oldBase,
		WorkflowRestart: true,
		Attempt:         1,
		RunRequest: &run.Request{
			RunID:      "run-restart-2",
			ItemID:     "item-restart",
			LaneID:     "item-restart",
			Backend:    "fixture",
			WorkingDir: WorktreeDir,
			Command:    []string{"true"},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{
			Decision: d,
			BaseSHA:  oldBase,
		}, l.cfg.Now())
	})
	staged, err := l.stageDispatches(ctx, []Decision{d}, blockerSHA, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 {
		t.Fatalf("staged = %d, want 1 (must advance stale base onto landed blocker)\n%s", len(staged), report.String())
	}
	if l.laneRefusedNow {
		t.Fatalf("laneRefusedNow = true, want false")
	}
	if staged[0].NodeBaseSHA != blockerSHA {
		t.Fatalf("staged NodeBaseSHA = %s, want %s", staged[0].NodeBaseSHA, blockerSHA)
	}
	if got := runGit(t, l.laneTarget("item-restart"), "rev-parse", "HEAD"); got != blockerSHA {
		t.Fatalf("worktree HEAD = %s, want %s", got, blockerSHA)
	}
}

func TestRecheckLanesAdmitsStaleBaseItemLanesForLandedBlockers(t *testing.T) {
	t.Run("workflow_continuation", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-blocker", "item-cont")
		l.cfg.ItemWorktrees = true
		l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
		var report bytes.Buffer
		l.cfg.Report = &report

		wf := &Workflow{
			Name: "two-piece", Version: 1,
			Stages: []WorkflowStage{
				{ID: "piece1", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece1.txt"}}},
				{ID: "piece2", Kind: "agent", Seat: "build", Access: "write", WriteScope: WorkflowScope{Paths: []string{"piece2.txt"}}},
			},
			Edges: []WorkflowEdge{{From: "piece1", To: "piece2"}},
		}
		writeBlock(t, f.root, "item-cont", "continuation work")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "seed item-cont")
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

		stager := &LaneStager{
			Root:     f.root,
			Store:    f.storePath,
			LaneRoot: f.laneRoot,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			Now:      l.cfg.Now,
		}
		l.cfg.Stage = stager
		if err := stager.Stage(ctx, StageSpec{
			LaneID:     "item-cont",
			ItemID:     "item-cont",
			RunID:      "run-cont-1",
			Backend:    "fixture",
			BaseSHA:    oldBase,
			WorkingDir: WorktreeDir,
			TimeoutMS:  60000,
			Node:       &wf.Stages[0],
		}); err != nil {
			t.Fatalf("Stage piece1: %v", err)
		}
		wt := l.laneTarget("item-cont")
		writeForkFile(t, filepath.Join(wt, "piece1.txt"), "piece 1 work\n")
		runGit(t, wt, "add", "piece1.txt")
		runGit(t, wt, "commit", "-qm", "piece1 work")
		p1Head := runGit(t, wt, "rev-parse", "HEAD")

		// item-blocker lands on trunk AFTER oldBase.
		writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
		runGit(t, f.root, "add", "blocker.txt")
		runGit(t, f.root, "commit", "-qm", "item-blocker landed")
		blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET body_ref='briefs/item-cont.md' WHERE item_id='item-cont'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-cont','item-blocker','blocked_by')`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
				oldBase, blockerSHA, oldBase, blockerSHA); err != nil {
				return err
			}
			wfBytes, mErr := json.Marshal(wf)
			if mErr != nil {
				return mErr
			}
			if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id,workflow,source,graph) VALUES('item-cont','two-piece@v1','test',?) ON CONFLICT(item_id) DO UPDATE SET workflow=excluded.workflow,source=excluded.source,graph=excluded.graph`, string(wfBytes)); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-cont',1,'piece1','run-cont-1','passed')`); err != nil {
				return err
			}
			if err := applyTerminal(tx, run.Record{
				RunID:        "run-cont-1",
				ItemID:       "item-cont",
				LaneID:       "item-cont",
				Backend:      "fixture",
				State:        run.StateExited,
				ExitCode:     code(0),
				StartedAt:    l.cfg.Now().Format(time.RFC3339),
				FinishedAt:   l.cfg.Now().Format(time.RFC3339),
				ArtifactRefs: []run.ArtifactRef{},
				EndCause:     run.EndNormalExit,
			}); err != nil {
				return err
			}
			return appendEffect(tx, candidateReadyKind, "run-cont-1", Candidate{
				ItemID:   "item-cont",
				RunID:    "run-cont-1",
				LaneID:   "item-cont",
				Worktree: wt,
				BaseSHA:  oldBase,
				HeadSHA:  p1Head,
				Workflow: "two-piece@v1",
				WorkerSession: &WorkerSession{
					RunID:       "run-cont-1",
					BaseSHA:     oldBase,
					HeadSHA:     p1Head,
					NodeBaseSHA: oldBase,
					Workflow:    wf,
					NodeIndex:   0,
				},
			}, l.cfg.Now())
		})
		dPrev := Decision{
			Action:      ActionDispatch,
			ItemID:      "item-cont",
			LaneID:      "item-cont",
			Workflow:    wf,
			NodeIndex:   0,
			NodeBaseSHA: oldBase,
			Attempt:     1,
			RunRequest: &run.Request{
				RunID:      "run-cont-1",
				ItemID:     "item-cont",
				LaneID:     "item-cont",
				Backend:    "fixture",
				WorkingDir: WorktreeDir,
				Command:    []string{"true"},
			},
		}
		candPrev := Candidate{
			ItemID:   "item-cont",
			RunID:    "run-cont-1",
			LaneID:   "item-cont",
			Worktree: wt,
			BaseSHA:  oldBase,
			HeadSHA:  p1Head,
			Workflow: "two-piece@v1",
			WorkerSession: &WorkerSession{
				RunID:       "run-cont-1",
				BaseSHA:     oldBase,
				HeadSHA:     p1Head,
				NodeBaseSHA: oldBase,
				Workflow:    wf,
				NodeIndex:   0,
			},
		}
		if err := l.pinLane(ctx, "item-cont", "item-cont", "run-cont-1", p1Head); err != nil {
			t.Fatalf("pinLane: %v", err)
		}
		if err := l.recordRefusal(ctx, candPrev, "gate"); err != nil {
			t.Fatalf("recordRefusal: %v", err)
		}
		if err := l.markExamined(ctx, dPrev); err != nil {
			t.Fatalf("markExamined: %v", err)
		}

		// Simulate the lane having been taken out of rotation for stale-base.
		if err := l.takeLaneOutOfRotation(ctx, asLaneRefusal(laneRefusalf("item-cont", ReasonStaleBase, "re-stage onto "+shortSHA(blockerSHA), "lane item-cont base %s predates landed dependency item-blocker (%s)", shortSHA(oldBase), shortSHA(blockerSHA)))); err != nil {
			t.Fatalf("takeLaneOutOfRotation: %v", err)
		}
		if !l.outLanes()["item-cont"] {
			t.Fatalf("item-cont should be out of rotation before recheckLanes")
		}

		// recheckLanes must admit item-cont immediately (before laneRecheckInterval, unchanged fingerprint).
		if err := l.recheckLanes(ctx); err != nil {
			t.Fatalf("recheckLanes: %v", err)
		}
		if l.outLanes()["item-cont"] {
			t.Fatalf("item-cont not admitted back into rotation after recheckLanes")
		}

		plans := mustPlan(t, l)
		var contDecision *Decision
		for i := range plans {
			if plans[i].decision.ItemID == "item-cont" {
				d := plans[i].decision
				contDecision = &d
				break
			}
		}
		if contDecision == nil || !isDispatch(*contDecision) || contDecision.Reason == ReasonNoLane {
			t.Fatalf("item-cont plan = %+v, want dispatch/retry (not no-lane)", contDecision)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, dispatchStartedKind, contDecision.RunRequest.RunID, pendingWork{
				Decision: *contDecision,
				BaseSHA:  oldBase,
			}, l.cfg.Now())
		})

		staged, err := l.stageDispatches(ctx, []Decision{*contDecision}, blockerSHA, &LoopResult{})
		if err != nil {
			t.Fatalf("stageDispatches: %v", err)
		}
		if len(staged) != 1 {
			t.Fatalf("staged = %d, want 1\n%s", len(staged), report.String())
		}
		if l.laneRefusedNow {
			t.Fatalf("laneRefusedNow = true, want false")
		}
		newHead := runGit(t, wt, "rev-parse", "HEAD")
		if newHead == p1Head {
			t.Fatalf("HEAD stayed at %s, want rebased commit\nws=%+v\nitemBaseFile=%q\nbaseFile=%q\nreport:\n%s",
				p1Head, contDecision.Returned.WorkerSession, l.laneFile("item-cont", ItemBaseSHAFile), l.laneFile("item-cont", BaseSHAFile), report.String())
		}
		if ok, err := containsCommit(ctx, f.root, blockerSHA, newHead); err != nil || !ok {
			t.Fatalf("rebased HEAD %s does not descend from landed blocker %s (ok=%v err=%v)", newHead, blockerSHA, ok, err)
		}
		if l.hasLaneCondition("item-cont", ReasonStaleBase) {
			t.Fatalf("lane condition stale-base was not cleared after staging")
		}
	})

	t.Run("blocked_conflict_design", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-blocker", "item-conflict")
		l.cfg.ItemWorktrees = true
		l.cfg.Policy.Seats = map[string]string{"design": "fixture"}
		var report bytes.Buffer
		l.cfg.Report = &report

		writeBlock(t, f.root, "item-conflict", "conflict item body")
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "seed item-conflict")
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

		stager := &LaneStager{
			Root:     f.root,
			Store:    f.storePath,
			LaneRoot: f.laneRoot,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
			Now:      l.cfg.Now,
		}
		l.cfg.Stage = stager
		if err := stager.Stage(ctx, StageSpec{
			LaneID:     "item-conflict",
			ItemID:     "item-conflict",
			RunID:      "run-conflict-0",
			Backend:    "fixture",
			BaseSHA:    oldBase,
			WorkingDir: WorktreeDir,
			TimeoutMS:  60000,
		}); err != nil {
			t.Fatalf("Stage initial: %v", err)
		}

		// item-blocker lands on trunk AFTER oldBase.
		writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
		runGit(t, f.root, "add", "blocker.txt")
		runGit(t, f.root, "commit", "-qm", "item-blocker landed")
		blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state='blocked', body_ref='briefs/item-conflict.md' WHERE item_id='item-conflict'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-conflict','item-blocker','blocked_by')`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
				oldBase, blockerSHA, oldBase, blockerSHA); err != nil {
				return err
			}
			return item.RecordConflict(tx, item.Conflict{
				ConflictID:      "conflict-och3",
				ItemID:          "item-conflict",
				RunID:           "run-conflict-0",
				BodyRef:         "briefs/item-conflict.md",
				Text:            "needs design amendment",
				Status:          "raised",
				WaitingOn:       "design",
				ObjectorHeadSHA: oldBase,
				LastTakeInSHA:   oldBase,
			}, l.cfg.Now())
		})

		// Simulate the lane having been taken out of rotation for stale-base.
		if err := l.takeLaneOutOfRotation(ctx, asLaneRefusal(laneRefusalf("item-conflict", ReasonStaleBase, "re-stage onto "+shortSHA(blockerSHA), "lane item-conflict base %s predates landed dependency item-blocker (%s)", shortSHA(oldBase), shortSHA(blockerSHA)))); err != nil {
			t.Fatalf("takeLaneOutOfRotation: %v", err)
		}
		if !l.outLanes()["item-conflict"] {
			t.Fatalf("item-conflict should be out of rotation before recheckLanes")
		}

		// recheckLanes must admit item-conflict immediately.
		if err := l.recheckLanes(ctx); err != nil {
			t.Fatalf("recheckLanes: %v", err)
		}
		if l.outLanes()["item-conflict"] {
			t.Fatalf("item-conflict not admitted back into rotation after recheckLanes")
		}

		plans := mustPlan(t, l)
		var conflictDecision *Decision
		for i := range plans {
			if plans[i].decision.ItemID == "item-conflict" {
				d := plans[i].decision
				conflictDecision = &d
				break
			}
		}
		if conflictDecision == nil || conflictDecision.Action != ActionDispatch || conflictDecision.Reason == ReasonNoLane || conflictDecision.BlockConflict == nil {
			t.Fatalf("item-conflict plan = %+v, want ActionDispatch with BlockConflict (not no-lane)", conflictDecision)
		}

		staged, err := l.stageDispatches(ctx, []Decision{*conflictDecision}, blockerSHA, &LoopResult{})
		if err != nil {
			t.Fatalf("stageDispatches: %v", err)
		}
		if len(staged) != 1 {
			t.Fatalf("staged = %d, want 1\n%s", len(staged), report.String())
		}
		if l.laneRefusedNow {
			t.Fatalf("laneRefusedNow = true, want false")
		}
		if got := runGit(t, l.laneTarget("item-conflict"), "rev-parse", "HEAD"); got != blockerSHA {
			t.Fatalf("worktree HEAD = %s, want %s", got, blockerSHA)
		}
		if l.hasLaneCondition("item-conflict", ReasonStaleBase) {
			t.Fatalf("lane condition stale-base was not cleared after staging")
		}
	})

	t.Run("no_spin_after_failed_advance", func(t *testing.T) {
		ctx := context.Background()
		f, l := passFixture(t, "item-blocker", "item-blocker2", "item-spin")
		l.cfg.ItemWorktrees = true
		oldBase := runGit(t, f.root, "rev-parse", TrunkRef)

		writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
		runGit(t, f.root, "add", "blocker.txt")
		runGit(t, f.root, "commit", "-qm", "item-blocker landed")
		blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-spin','item-blocker','blocked_by')`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
				oldBase, blockerSHA, oldBase, blockerSHA)
			return err
		})

		refusal := asLaneRefusal(laneRefusalf("item-spin", ReasonStaleBase, "re-stage", "lane item-spin stale"))
		if err := l.takeLaneOutOfRotation(ctx, refusal); err != nil {
			t.Fatalf("takeLaneOutOfRotation: %v", err)
		}
		l.markStaleBaseAfterAdvance(ctx, refusal)

		// While the same blocker key holds, recheckLanes must keep the lane out of rotation.
		if err := l.recheckLanes(ctx); err != nil {
			t.Fatalf("recheckLanes: %v", err)
		}
		if !l.outLanes()["item-spin"] {
			t.Fatalf("item-spin should stay out of rotation when blocker key is unchanged")
		}

		// When a newer blocker lands, the blocker key changes and recheckLanes admits it again.
		writeForkFile(t, filepath.Join(f.root, "blocker2.txt"), "blocker 2 landed\n")
		runGit(t, f.root, "add", "blocker2.txt")
		runGit(t, f.root, "commit", "-qm", "item-blocker2 landed")
		blocker2SHA := runGit(t, f.root, "rev-parse", TrunkRef)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker2'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-spin','item-blocker2','blocked_by')`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker2','item-blocker2','run-blocker2','v-blocker2','landed',?,?,?,?,2)`,
				blockerSHA, blocker2SHA, blockerSHA, blocker2SHA)
			return err
		})

		if err := l.recheckLanes(ctx); err != nil {
			t.Fatalf("recheckLanes after second blocker: %v", err)
		}
		if l.outLanes()["item-spin"] {
			t.Fatalf("item-spin was not admitted after a new blocker landed")
		}
	})
}

func TestStaleBaseRestageDoesNotRedispatchOnIdenticalStaleGreen(t *testing.T) {
	setup := func(t *testing.T) (refusalLoopFixture, *Loop, *bytes.Buffer, string, string, *pendingWork) {
		t.Helper()
		ctx := context.Background()
		f, l := passFixture(t, "item-a")
		var report bytes.Buffer
		l.cfg.Report = &report
		l.gatePolicy.LaneBase = "green"
		if s, err := store.Open(ctx, f.storePath, true); err != nil {
			t.Fatal(err)
		} else {
			seedRefusalItemWithBodyRef(t, s, "item-a", l.cfg.Now(), "briefs/item-a.md")
			s.Close()
		}
		// staleGreen predates the new block file added on trunk HEAD.
		staleGreen := runGit(t, f.root, "rev-parse", TrunkRef)
		runGit(t, f.root, "update-ref", GreenRef, staleGreen)
		if _, err := l.refreshTrunkCache(ctx, staleGreen); err != nil {
			t.Fatalf("refreshTrunkCache(staleGreen): %v", err)
		}
		// Write the new block file uncommitted so the planner hashes it while claiming on staleGreen.
		writeBlock(t, f.root, "item-a", "- **c1:** file added on trunk after green")
		p := decisionFor(t, l, "item-a")
		ok, work, err := l.applyPlan(ctx, p, staleGreen, l.cfg.Now())
		if err != nil || !ok || work == nil || work.BaseSHA != staleGreen {
			t.Fatalf("initial claim on staleGreen: ok=%v work=%+v err=%v", ok, work, err)
		}
		// Commit the new file on trunk HEAD while refs/tillr/green stays at staleGreen.
		runGit(t, f.root, "add", ".")
		runGit(t, f.root, "commit", "-qm", "add briefs/item-a.md on trunk")
		newSHA := runGit(t, f.root, "rev-parse", TrunkRef)

		// Worker reports obstacle on the missing file and settles as stale-base.
		settleBlocked(t, f, l, work.Decision, work.BaseSHA)
		if !strings.Contains(report.String(), "reported blocked on a stale base") || !strings.Contains(report.String(), "on trunk from "+shortSHA(newSHA)) {
			t.Fatalf("expected stale-base log naming %s, got:\n%s", shortSHA(newSHA), report.String())
		}
		return f, l, &report, staleGreen, newSHA, work
	}

	t.Run("pure_pass_advances_past_stale_green", func(t *testing.T) {
		ctx := context.Background()
		_, l, _, staleGreen, newSHA, _ := setup(t)

		// Even in PurePass mode with refs/tillr/green still behind HEAD, the restage
		// must advance onto newSHA and never re-dispatch on staleGreen.
		l.actors.Active.Store(true)
		t.Cleanup(func() { l.actors.Active.Store(false) })
		var gen string
		plans, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
		if err != nil {
			t.Fatalf("passPlansMode: %v", err)
		}
		var plan plannedApplication
		var found bool
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				plan, found = p, true
				break
			}
		}
		if !found {
			t.Fatalf("item-a missing from plans")
		}
		if plan.decision.Action != ActionDispatch || plan.decision.Reason != ReasonRestagedStaleBase {
			t.Fatalf("restage decision = %+v, want dispatch/%s", plan.decision, ReasonRestagedStaleBase)
		}
		ok, next, err := l.applyPlan(ctx, plan, newSHA, l.cfg.Now())
		if err != nil || !ok || next == nil {
			t.Fatalf("restage applyPlan: ok=%v next=%+v err=%v", ok, next, err)
		}
		if next.BaseSHA == staleGreen {
			t.Fatalf("restage re-dispatched on identical stale green %s", staleGreen)
		}
		if next.BaseSHA != newSHA {
			t.Fatalf("restage BaseSHA = %s, want %s", next.BaseSHA, newSHA)
		}
	})

	t.Run("stale_cache_without_block_base_still_advances_to_required", func(t *testing.T) {
		ctx := context.Background()
		_, l, _, staleGreen, newSHA, _ := setup(t)

		// Simulate a stale PurePass cache where BlockBases is empty and Tip/Green still sit at staleGreen.
		l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: staleGreen, Green: staleGreen, Valid: true})
		l.actors.Active.Store(true)
		t.Cleanup(func() { l.actors.Active.Store(false) })
		var gen string
		plans, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
		if err != nil {
			t.Fatalf("passPlansMode: %v", err)
		}
		var plan plannedApplication
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				plan = p
				break
			}
		}
		ok, next, err := l.applyPlan(ctx, plan, staleGreen, l.cfg.Now())
		if err != nil || !ok || next == nil {
			t.Fatalf("restage applyPlan with stale cache: ok=%v next=%+v err=%v", ok, next, err)
		}
		if next.BaseSHA == staleGreen {
			t.Fatalf("restage with stale cache re-dispatched on identical stale green %s", staleGreen)
		}
		if next.BaseSHA != newSHA {
			t.Fatalf("restage with stale cache BaseSHA = %s, want %s", next.BaseSHA, newSHA)
		}
	})

	t.Run("holds_stale_base_when_no_newer_target_exists", func(t *testing.T) {
		ctx := context.Background()
		f, l, _, staleGreen, _, work := setup(t)

		// Record a stale-base finding with no RequiredBaseSHA (e.g. cannot advance past staleGreen)
		// and a stale PurePass cache still pointing at staleGreen.
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return recordStaleBase(tx, staleBase{
				RunID:    work.Decision.RunRequest.RunID,
				ItemID:   "item-a",
				BaseSHA:  staleGreen,
				TrunkSHA: staleGreen,
				Lacks:    "missing path without target",
			}, l.cfg.Now())
		})
		l.actors.SetCachedTrunk(bgactors.TrunkCache{Tip: staleGreen, Green: staleGreen, Valid: true})
		l.actors.Active.Store(true)
		t.Cleanup(func() { l.actors.Active.Store(false) })
		var gen string
		plans, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
		if err != nil {
			t.Fatalf("passPlansMode: %v", err)
		}
		var plan plannedApplication
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				plan = p
				break
			}
		}
		ok, _, err := l.applyPlan(ctx, plan, staleGreen, l.cfg.Now())
		if err != nil {
			t.Fatalf("applyPlan error: %v", err)
		}
		if ok {
			t.Fatalf("applyPlan dispatched on identical stale base %s instead of holding", staleGreen)
		}
		// Next pass must hold the item on ReasonStaleBase rather than re-dispatching.
		plans2, _, err := l.passPlansMode(ctx, l.cfg.Now(), &gen)
		if err != nil {
			t.Fatalf("second passPlansMode: %v", err)
		}
		var held bool
		for _, p := range plans2 {
			if p.decision.ItemID == "item-a" {
				held = true
				if p.decision.Action != ActionHold || p.decision.Reason != ReasonStaleBase {
					t.Fatalf("next pass decision = %+v, want hold/%s", p.decision, ReasonStaleBase)
				}
			}
		}
		if !held {
			t.Fatalf("item-a missing from second pass plans")
		}
	})
}

// A stale-base lane refusal after an advance read an older trunk tip is answered
// by the drain itself: the spec moves onto the landed dependency and the lane stages in
// the same pass, instead of leaving the lane out of rotation.
func TestStageDispatchesRestagesRefusedStaleBaseWithoutOperator(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-blocker", "item-fresh")
	var report bytes.Buffer
	l.cfg.Report = &report
	l.cfg.Stage = &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(f.root, "blocker.txt"), "blocker landed\n")
	runGit(t, f.root, "add", "blocker.txt")
	runGit(t, f.root, "commit", "-qm", "item-blocker landed")
	blockerSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-fresh','item-blocker','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
			oldBase, blockerSHA, oldBase, blockerSHA)
		return err
	})
	d := Decision{
		Action: ActionDispatch, ItemID: "item-fresh", LaneID: "item-fresh", FreshNodeStage: true, Attempt: 1,
		RunRequest: &run.Request{RunID: "run-fresh-1", ItemID: "item-fresh", LaneID: "item-fresh", Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: oldBase}, l.cfg.Now())
	})
	staged, err := l.stageDispatches(ctx, []Decision{d}, oldBase, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 1 || l.laneRefusedNow || l.outLanes()["item-fresh"] {
		t.Fatalf("staged=%d laneRefusedNow=%v out=%v, want the lane restaged and staged\n%s", len(staged), l.laneRefusedNow, l.outLanes(), report.String())
	}
	if head := runGit(t, l.laneTarget("item-fresh"), "rev-parse", "HEAD"); head != blockerSHA {
		t.Fatalf("lane HEAD = %s, want landed dependency %s", head, blockerSHA)
	}
}

// When the drain cannot restage a refused stale-base lane (the landed dependency's commit
// is not on the trunk), it holds the item with one clear-fault command instead of leaving
// the lane out of rotation with no mover.
func TestStageDispatchesHoldsRefusedStaleBaseItWithCommandWhenRestageCannotMove(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-blocker", "item-fresh")
	var report bytes.Buffer
	l.cfg.Report = &report
	l.cfg.Stage = &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: l.cfg.Now}
	oldBase := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "checkout", "-q", "-b", "side")
	writeForkFile(t, filepath.Join(f.root, "side.txt"), "off trunk\n")
	runGit(t, f.root, "add", "side.txt")
	runGit(t, f.root, "commit", "-qm", "side commit")
	sideSHA := runGit(t, f.root, "rev-parse", "HEAD")
	runGit(t, f.root, "checkout", "-q", "-")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-blocker'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_edges(item_id,blocked_by,kind) VALUES('item-fresh','item-blocker','blocked_by')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES('l-blocker','item-blocker','run-blocker','v-blocker','landed',?,?,?,?,1)`,
			oldBase, sideSHA, oldBase, sideSHA)
		return err
	})
	d := Decision{
		Action: ActionDispatch, ItemID: "item-fresh", LaneID: "item-fresh", FreshNodeStage: true, Attempt: 1,
		RunRequest: &run.Request{RunID: "run-fresh-1", ItemID: "item-fresh", LaneID: "item-fresh", Backend: "fixture", WorkingDir: WorktreeDir, Command: []string{"true"}},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, dispatchStartedKind, d.RunRequest.RunID, pendingWork{Decision: d, BaseSHA: oldBase}, l.cfg.Now())
	})
	staged, err := l.stageDispatches(ctx, []Decision{d}, oldBase, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 0 {
		t.Fatalf("staged=%d, want the item held", len(staged))
	}
	want := fmt.Sprintf("tillr drain clear-fault --store '%s' --item 'item-fresh' --fault ", f.storePath)
	if out := report.String(); !strings.Contains(out, "holding item-fresh (stale-base") || !strings.Contains(out, "automatic restage found no landed dependency") || !strings.Contains(out, want) {
		t.Fatalf("report lacks the hold and its one command %q:\n%s", want, out)
	}
}

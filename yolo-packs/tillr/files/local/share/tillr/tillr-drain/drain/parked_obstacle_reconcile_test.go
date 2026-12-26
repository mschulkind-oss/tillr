package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// parkedRun claims item-a, ends its run normally, and marks it examined without settling
// it: the record a lost settlement leaves behind (TILLR-472). offer, when set, is the
// obstacle the run parked with.
func parkedRun(t *testing.T, offer *landingOffer) (refusalLoopFixture, *Loop, *pendingWork, string) {
	t.Helper()
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	d := work.Decision
	rec := run.Record{
		RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: d.RunRequest.Backend,
		State: run.StateExited, ExitCode: countPtr(0), EndCause: run.EndNormalExit,
		StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	dir := run.DurableDir(l.laneDirPath(d.LaneID), rec.RunID)
	if offer != nil {
		if err := writeLandingArtifact(dir, landingOfferFile, *offer); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.markExamined(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got := nodeOutcomeOf(t, f, rec.RunID); got != "running" {
		t.Fatalf("fixture node outcome = %q, want running", got)
	}
	return f, l, work, filepath.Join(dir, landingOfferFile)
}

func definitionOffer(base string) *landingOffer {
	return &landingOffer{
		CallID: "call-parked", Tool: "obstacle", Base: base,
		Obstacle: &landingOfferObstacle{Kind: ObstacleDefinition, Fields: map[string]string{
			"criteria": "c1",
			"evidence": "c1 names a file the design retired",
		}},
	}
}

func nodeOutcomeOf(t *testing.T, f refusalLoopFixture, runID string) string {
	t.Helper()
	var outcome string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, runID).Scan(&outcome)
	})
	return outcome
}

func parkedEventCount(t *testing.T, f refusalLoopFixture) int {
	t.Helper()
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n)
	})
	return n
}

func reconcileParked(t *testing.T, l *Loop) {
	t.Helper()
	if _, err := l.reconcileBeforeAdmission(context.Background(), l.cfg.Now().UTC()); err != nil {
		t.Fatalf("reconcileBeforeAdmission: %v", err)
	}
}

// A run that parked on an obstacle and whose settlement was lost holds its item on
// run-link-missing. The next pass routes the obstacle, from disk or from the store alone,
// and neither a second pass nor a restarted loop routes it again.
func TestParkedObstacleIsRoutedAfterALostSettlement(t *testing.T) {
	for _, source := range []string{"disk", "store"} {
		t.Run(source, func(t *testing.T) {
			f, l, work, path := parkedRun(t, definitionOffer(""))
			runID := work.Decision.RunRequest.RunID
			offer := definitionOffer(work.BaseSHA)
			if err := writeLandingArtifact(filepath.Dir(path), landingOfferFile, *offer); err != nil {
				t.Fatal(err)
			}
			if source == "store" {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return appendLandingCallEvent(tx, callOffered, offer.CallID, landingCall{landingOffer: *offer, ItemID: "item-a", RunID: runID, Tool: "obstacle"}, l.cfg.Now().UTC())
				})
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if d := decisionFor(t, l, "item-a").decision; d.Action != ActionHold || !strings.HasPrefix(d.Reason, ReasonRunLinkMissing) {
				t.Fatalf("before reconciliation: %s %s, want held on %s", d.Action, d.Reason, ReasonRunLinkMissing)
			}

			reconcileParked(t, l)

			if got := nodeOutcomeOf(t, f, runID); got != "blocked" {
				t.Fatalf("node outcome = %q, want blocked", got)
			}
			c, ok := conflictOf(t, f, "item-a")
			if !ok || c.RunID != runID || c.Status != "raised" || c.WaitingOn != "design" || !strings.Contains(c.Text, "design retired") {
				t.Fatalf("conflict = %+v (ok=%v), want this run's obstacle raised to design", c, ok)
			}
			if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch || d.Seat != "design" {
				t.Fatalf("after reconciliation: %s %s seat %s, want design dispatched", d.Action, d.Reason, d.Seat)
			}
			before := parkedEventCount(t, f)
			reconcileParked(t, l)
			restarted := f.loop(t, &obstacleSteps{recordingSteps: &recordingSteps{}}, &itemContentStager{})
			reconcileParked(t, restarted)
			if after := parkedEventCount(t, f); after != before {
				t.Fatalf("later passes appended %d events, want none", after-before)
			}
		})
	}
}

// A design answer that already settled the run's conflict is kept: only the node closes.
func TestParkedObstacleKeepsAnAnsweredConflict(t *testing.T) {
	f, l, work, _ := parkedRun(t, definitionOffer("0000000000000000000000000000000000000000"))
	runID := work.Decision.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-" + runID, ItemID: "item-a", RunID: runID, Text: "the obstacle",
			Status: "answered", WaitingOn: "build", BlockedCriteria: []string{"c1"},
			DesignRunID: "run-design", DesignAnswer: "build it as written", DesignAnswerRunID: "run-design",
		}, l.cfg.Now().UTC())
	})
	reconcileParked(t, l)
	if got := nodeOutcomeOf(t, f, runID); got != "blocked" {
		t.Fatalf("node outcome = %q, want blocked", got)
	}
	if c, _ := conflictOf(t, f, "item-a"); c.Status != "answered" || c.DesignAnswer != "build it as written" {
		t.Fatalf("answered conflict was changed: %+v", c)
	}
}

// A request amended after the run parked supersedes its obstacle: the item is released to
// build again and design is not asked twice.
func TestParkedObstacleIsSupersededByALaterAmendment(t *testing.T) {
	f, l, work, _ := parkedRun(t, definitionOffer("0000000000000000000000000000000000000000"))
	runID := work.Decision.RunRequest.RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, item.AmendedKind, "item", "item-a", map[string]string{"item_id": "item-a"}, l.cfg.Now().UTC())
	})
	reconcileParked(t, l)
	if got := nodeOutcomeOf(t, f, runID); got != "blocked" {
		t.Fatalf("node outcome = %q, want blocked", got)
	}
	if c, ok := conflictOf(t, f, "item-a"); ok {
		t.Fatalf("a superseded obstacle raised a conflict: %+v", c)
	}
	if d := decisionFor(t, l, "item-a").decision; strings.HasPrefix(d.Reason, ReasonRunLinkMissing) {
		t.Fatalf("item still held on %s", d.Reason)
	}
}

// An offer that cannot be validated is held once, by name, with its file left as it was.
func TestParkedObstacleHoldsAnUnusableOffer(t *testing.T) {
	cases := map[string]struct{ body, subcause string }{
		"unreadable": {`{"call_id":`, "unreadable-json"},
		"incomplete": {`{"call_id":"call-parked","tool":"obstacle","base":"abc","obstacle":{"kind":"definition","fields":{}}}`, "incomplete-offer"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f, l, work, path := parkedRun(t, definitionOffer("abc"))
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			reconcileParked(t, l)
			fault, held := ItemFault{}, false
			fixtureRead(t, f, func(r *store.Reader) error {
				fault, held = readFaultsForTest(t, r)["item-a"]
				return nil
			})
			if !held || fault.Reason != ReasonCandidateMismatch || !strings.HasPrefix(fault.Detail, "parked-obstacle-offer-invalid ("+tc.subcause+"):") {
				t.Fatalf("fault = %+v (held=%v), want %s", fault, held, tc.subcause)
			}
			if got := nodeOutcomeOf(t, f, work.Decision.RunRequest.RunID); got != "fault" {
				t.Fatalf("node outcome = %q, want fault", got)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != tc.body {
				t.Fatalf("offer file changed: %q, %v", raw, err)
			}
			before := parkedEventCount(t, f)
			reconcileParked(t, l)
			if after := parkedEventCount(t, f); after != before {
				t.Fatalf("second pass appended %d events", after-before)
			}
		})
	}
}

// A normal exit that left no obstacle is not this step's to explain: it stays held.
func TestOrdinaryUnlinkedExitStaysRunLinkMissing(t *testing.T) {
	f, l, work, _ := parkedRun(t, nil)
	before := parkedEventCount(t, f)
	reconcileParked(t, l)
	if after := parkedEventCount(t, f); after != before {
		t.Fatalf("reconciliation appended %d events", after-before)
	}
	if got := nodeOutcomeOf(t, f, work.Decision.RunRequest.RunID); got != "running" {
		t.Fatalf("node outcome = %q, want running", got)
	}
	if d := decisionFor(t, l, "item-a").decision; !strings.HasPrefix(d.Reason, ReasonRunLinkMissing) {
		t.Fatalf("reason = %s, want %s", d.Reason, ReasonRunLinkMissing)
	}
}

// The live settlement closes the implicit workflow's node with the obstacle it routes.
func TestSettledObstacleClosesItsNode(t *testing.T) {
	f, l, work := obstacleFixture(t, &obstacleSteps{}, "item-a")
	settleReport(t, f, l, work, "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: c1 names a file the design retired\nRESULT: blocked\n")
	if _, ok := conflictOf(t, f, "item-a"); !ok {
		t.Fatal("the obstacle raised no conflict")
	}
	if got := nodeOutcomeOf(t, f, work.Decision.RunRequest.RunID); got != "blocked" {
		t.Fatalf("node outcome = %q, want blocked", got)
	}
}

// duplicateSiblingLane is a lane that forked before two trunk commits: the design commit it
// also carries as a sibling copy, and a later commit recorded as its item base. The lane's
// own commit writes work.txt with body.
func duplicateSiblingLane(t *testing.T, body string) (f refusalLoopFixture, l *Loop, trunkTip, head string) {
	t.Helper()
	f, l, _, _ = staleItemBaseLane(t, nil)
	worktree := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(worktree, "design.md"), "the answer\n")
	runGit(t, worktree, "add", "design.md")
	runGit(t, worktree, "commit", "-qm", "docs: design answer")
	sibling := runGit(t, worktree, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(worktree, "work.txt"), body)
	runGit(t, worktree, "add", "work.txt")
	runGit(t, worktree, "commit", "-qm", "feat: the work")
	head = runGit(t, worktree, "rev-parse", "HEAD")

	runGit(t, f.root, "cherry-pick", sibling)
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "other\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "feat: other work")
	trunkTip = runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), trunkTip+"\n")
	return f, l, trunkTip, head
}

// A lane whose only reason to be off its item base is a design commit the trunk already
// has under another SHA is replayed onto that base, keeping its own work.
func TestStaleItemBaseDropsALandedSiblingAndKeepsTheWork(t *testing.T) {
	f, l, trunkTip, head := duplicateSiblingLane(t, "work\n")
	worktree := l.laneTarget("lane-1")
	if _, err := l.settleRebasedBaseForRecovery(context.Background(), "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settleRebasedBaseForRecovery: %v", err)
	}
	if got := runGit(t, worktree, "log", "--format=%s", trunkTip+"..HEAD"); got != "feat: the work" {
		t.Fatalf("commits over the item base = %q, want only the work", got)
	}
	if got := runGit(t, worktree, "merge-base", trunkTip, "HEAD"); got != trunkTip {
		t.Fatalf("lane does not descend from its item base: merge-base %s", got)
	}
	if got := runGit(t, f.root, "rev-parse", preservedPrefix+"lane-tip-"+head); got != head {
		t.Fatalf("preserved original head = %s, want %s", got, head)
	}
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		if got := l.laneFile("lane-1", name); got != trunkTip {
			t.Fatalf("%s = %s, want %s", name, got, trunkTip)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("item held: %+v", fault)
		}
		return nil
	})
}

// When the lane's own work conflicts with the trunk the replay is undone and the existing
// preserve-and-hold path takes the lane as it was.
func TestStaleItemBaseConflictingReplayRestoresTheLaneAndHolds(t *testing.T) {
	f, l, _, head := duplicateSiblingLane(t, "work\n")
	writeForkFile(t, filepath.Join(f.root, "work.txt"), "someone else's work\n")
	runGit(t, f.root, "add", "work.txt")
	runGit(t, f.root, "commit", "-qm", "feat: conflicting work")
	trunkTip := runGit(t, f.root, "rev-parse", TrunkRef)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), trunkTip+"\n")
	_, err := l.settleRebasedBaseForRecovery(context.Background(), "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), errItemFaultHeld.Error()) {
		t.Fatalf("error = %v, want errItemFaultHeld", err)
	}
	worktree := l.laneTarget("lane-1")
	if got := runGit(t, worktree, "rev-parse", "HEAD"); got != head {
		t.Fatalf("lane HEAD = %s, want it restored to %s", got, head)
	}
	if op, err := l.inProgressGitOperation(context.Background(), worktree); err != nil || op != "" {
		t.Fatalf("Git operation left in progress: %q, %v", op, err)
	}
}

// earlierNodeLane is duplicateSiblingLane with an unlanded commit from an earlier node between
// the landed design commit and the current node's work. The lane's base_sha names that earlier
// node, so the current node's diff must start after it.
func earlierNodeLane(t *testing.T) (f refusalLoopFixture, l *Loop, trunkTip, head, earlier string) {
	t.Helper()
	f, l, _, _ = staleItemBaseLane(t, nil)
	worktree := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(worktree, "design.md"), "the answer\n")
	runGit(t, worktree, "add", "design.md")
	runGit(t, worktree, "commit", "-qm", "docs: design answer")
	sibling := runGit(t, worktree, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(worktree, "earlier.txt"), "earlier node\n")
	runGit(t, worktree, "add", "earlier.txt")
	runGit(t, worktree, "commit", "-qm", "feat: earlier node")
	earlier = runGit(t, worktree, "rev-parse", "HEAD")
	writeForkFile(t, filepath.Join(worktree, "work.txt"), "work\n")
	runGit(t, worktree, "add", "work.txt")
	runGit(t, worktree, "commit", "-qm", "feat: the work")
	head = runGit(t, worktree, "rev-parse", "HEAD")

	runGit(t, f.root, "cherry-pick", sibling)
	writeForkFile(t, filepath.Join(f.root, "other.txt"), "other\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "feat: other work")
	trunkTip = runGit(t, f.root, "rev-parse", TrunkRef)
	laneDir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(laneDir, ItemBaseSHAFile), trunkTip+"\n")
	writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), earlier+"\n")
	return f, l, trunkTip, head, earlier
}

// A lane with one landed duplicate and one unlanded earlier-node commit is replayed onto its
// on-trunk item base. The earlier-node commit is kept, base_sha moves to its replayed copy so
// the current node's diff holds only its own work, and the item is not held (D-OD24 rules 1-3).
func TestStaleItemBaseReplayKeepsEarlierNodeCommits(t *testing.T) {
	ctx := context.Background()
	f, l, trunkTip, head, earlier := earlierNodeLane(t)
	worktree := l.laneTarget("lane-1")
	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settleRebasedBaseForRecovery: %v", err)
	}
	if got := runGit(t, worktree, "log", "--reverse", "--format=%s", trunkTip+"..HEAD"); got != "feat: earlier node\nfeat: the work" {
		t.Fatalf("commits over the item base = %q, want the earlier node then the work", got)
	}
	nodeBase := l.laneFile("lane-1", BaseSHAFile)
	if nodeBase == earlier || nodeBase == "" {
		t.Fatalf("base_sha = %s, want the replayed copy of the earlier node (not %s)", nodeBase, earlier)
	}
	if got := runGit(t, worktree, "log", "-1", "--format=%s", nodeBase); got != "feat: earlier node" {
		t.Fatalf("base_sha names %q, want the replayed earlier node", got)
	}
	if got := runGit(t, worktree, "log", "--reverse", "--format=%s", nodeBase+"..HEAD"); got != "feat: the work" {
		t.Fatalf("current node's commits = %q, want only the work", got)
	}
	if got := l.laneFile("lane-1", ItemBaseSHAFile); got != trunkTip {
		t.Fatalf("item_base_sha = %s, want %s", got, trunkTip)
	}
	if got := runGit(t, f.root, "rev-parse", preservedPrefix+"lane-tip-"+head); got != head {
		t.Fatalf("preserved original head = %s, want %s", got, head)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		if fault, held := readFaultsForTest(t, r)["item-a"]; held {
			t.Fatalf("item held: %+v", fault)
		}
		return nil
	})
}

// staleBaseHoldDetail returns the detail of item-a's active stale-base hold.
func staleBaseHoldDetail(t *testing.T, f refusalLoopFixture) string {
	t.Helper()
	var detail string
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held := readFaultsForTest(t, r)["item-a"]
		if !held {
			t.Fatal("item-a is not held")
		}
		detail = fault.Detail
		return nil
	})
	return detail
}

// onTrunkUnlandedLane is a clean lane with one unlanded commit and no landed duplicate. Its
// item base is the trunk tip, which it does not contain, so its only way off the base is that commit.
func onTrunkUnlandedLane(t *testing.T) (f refusalLoopFixture, l *Loop, trunkTip string) {
	t.Helper()
	f, l, _, trunkTip = staleItemBaseLane(t, nil)
	worktree := l.laneTarget("lane-1")
	writeForkFile(t, filepath.Join(worktree, "work.txt"), "work\n")
	runGit(t, worktree, "add", "work.txt")
	runGit(t, worktree, "commit", "-qm", "feat: the work")
	return f, l, trunkTip
}

// When the item base is on trunk, the hold names a rebase onto that base and never restage-lane,
// which restageEvidence refuses for such a base. Following the printed rebase settles without
// raising the hold again (D-OD24 rule 5).
func TestStaleItemBaseOnTrunkHoldNamesRebaseNotRestage(t *testing.T) {
	ctx := context.Background()
	f, l, trunkTip := onTrunkUnlandedLane(t)
	worktree := l.laneTarget("lane-1")
	_, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC())
	if err == nil || !strings.Contains(err.Error(), errItemFaultHeld.Error()) {
		t.Fatalf("error = %v, want errItemFaultHeld", err)
	}
	detail := staleBaseHoldDetail(t, f)
	if strings.Contains(detail, "tillr-drain restage-lane") {
		t.Fatalf("hold names restage-lane for an item base on trunk: %s", detail)
	}
	if !strings.Contains(detail, "rebase the lane onto item_base_sha "+trunkTip) {
		t.Fatalf("hold does not name the rebase onto %s: %s", trunkTip, detail)
	}
	// Follow the printed text: rebase the clean lane onto its item base, then settle again.
	runGit(t, worktree, "rebase", "-q", trunkTip)
	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", "run-item-a-a1", "", trunkTip, l.cfg.Now().UTC()); err != nil {
		t.Fatalf("settle after the printed rebase raised %v, want no hold", err)
	}
	if got := runGit(t, worktree, "log", "--format=%s", trunkTip+"..HEAD"); got != "feat: the work" {
		t.Fatalf("commits over the item base = %q, want the work", got)
	}
}

// The recovery text follows the item base's ancestry (D-OD22 rule 8, D-OD24 rule 5): restage-lane
// only for an item base off trunk, a rebase for one on trunk and off HEAD, and neither for one on
// both trunk and HEAD.
func TestStaleBaseRecoveryAdviceFollowsItemBaseAncestry(t *testing.T) {
	const base = "0123456789abcdef0123456789abcdef01234567"
	off := staleBaseRecoveryAdvice("item-a", "run-1", base, false, false)
	if !strings.Contains(off, "tillr-drain restage-lane --item item-a --run run-1") {
		t.Fatalf("off-trunk advice does not name restage-lane: %s", off)
	}
	onTrunk := staleBaseRecoveryAdvice("item-a", "run-1", base, true, false)
	if strings.Contains(onTrunk, "tillr-drain restage-lane") || !strings.Contains(onTrunk, "rebase the lane onto item_base_sha "+base) {
		t.Fatalf("on-trunk advice = %s, want a rebase onto %s and no restage-lane", onTrunk, base)
	}
	both := staleBaseRecoveryAdvice("item-a", "run-1", base, true, true)
	if strings.Contains(both, "tillr-drain restage-lane") || strings.Contains(both, "rebase the lane") {
		t.Fatalf("on-trunk-and-HEAD advice = %s, want neither restage-lane nor a rebase", both)
	}
}

// A landing offer made before the replay names the head and base the lane had then. It is
// still that run's candidate, not an offer without a commit.
func TestLandingOfferSurvivesALandedSiblingReplay(t *testing.T) {
	_, l, trunkTip, head := duplicateSiblingLane(t, "work\n")
	runID := "run-item-a-a1"
	offered := l.laneFile("lane-1", BaseSHAFile)
	seedRunRecordFiles(t, l.cfg.Root, "", runID, "", "")
	d := Decision{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{ItemID: "item-a", RunID: runID, LaneID: "lane-1", Backend: "fixture", Command: []string{"fixture"}}}
	offer := landingOffer{CallID: "call-land", Commit: head, Base: offered}
	if _, err := l.validateLandingOffer(context.Background(), d, run.Record{RunID: runID}, trunkTip, offer); err != nil {
		t.Fatalf("validateLandingOffer: %v", err)
	}
	if got := runGit(t, l.laneTarget("lane-1"), "log", "--format=%s", trunkTip+"..HEAD"); got != "feat: the work" {
		t.Fatalf("commits over the item base = %q, want only the work", got)
	}
}

// A parked obstacle whose call ID another run already recorded is held once, and the hold
// names both the recording run and the parked candidate. The existing record is not rewritten,
// and repeated or restarted passes append nothing.
func TestParkedObstacleHoldsADuplicateCallIDNamingBothCandidates(t *testing.T) {
	f, l, work, path := parkedRun(t, definitionOffer(""))
	runID := work.Decision.RunRequest.RunID
	offer := definitionOffer(work.BaseSHA)
	if err := writeLandingArtifact(filepath.Dir(path), landingOfferFile, *offer); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callOffered, offer.CallID, landingCall{landingOffer: *offer, ItemID: "item-b", RunID: "other-run", Tool: "obstacle"}, l.cfg.Now().UTC())
	})
	before := parkedEventCount(t, f)
	reconcileParked(t, l)
	fault, held := ItemFault{}, false
	fixtureRead(t, f, func(r *store.Reader) error {
		fault, held = readFaultsForTest(t, r)["item-a"]
		return nil
	})
	for _, want := range []string{"parked-obstacle-offer-invalid (duplicate-call-id):", "other-run", "item-b", runID, offer.CallID} {
		if !held || fault.Reason != ReasonCandidateMismatch || !strings.Contains(fault.Detail, want) {
			t.Fatalf("fault = %+v (held=%v), want detail naming %q", fault, held, want)
		}
	}
	if got := nodeOutcomeOf(t, f, runID); got != "fault" {
		t.Fatalf("node outcome = %q, want fault", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		var owner string
		if err := r.QueryRow(`SELECT COUNT(*), COALESCE(MAX(json_extract(payload,'$.run_id')),'') FROM events WHERE kind=? AND object_type='call' AND object_id=?`, callOffered, offer.CallID).Scan(&count, &owner); err != nil {
			return err
		}
		if count != 1 || owner != "other-run" {
			t.Fatalf("call records = %d owned by %q, want the one record of other-run", count, owner)
		}
		return nil
	})
	if raw, err := os.ReadFile(path); err != nil || len(raw) == 0 {
		t.Fatalf("offer file removed: %v", err)
	}
	reconcileParked(t, l)
	// The first pass records the hold and the investigation it admits; repeated passes add nothing.
	first := parkedEventCount(t, f)
	if first <= before {
		t.Fatal("the first pass recorded no hold")
	}
	restarted := f.loop(t, &obstacleSteps{recordingSteps: &recordingSteps{}}, &itemContentStager{})
	reconcileParked(t, restarted)
	if after := parkedEventCount(t, f); after != first {
		t.Fatalf("repeated passes appended %d events, want none after the first pass", after-first)
	}
}

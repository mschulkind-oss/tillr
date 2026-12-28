package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func seedRefRun(t *testing.T, f refusalLoopFixture, id, item string, at int) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO lanes (lane_id,state) VALUES ('lane-1','idle')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO dispatches (decision_id,item_id,lane_id,run_id,action,reason,dispatched_at) VALUES (?,?,?,?,'dispatch','ready',?)`, "dec-"+id, item, "lane-1", id, at); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES (?,?,'lane-1','fixture','finished',?,?,'[]',1)`, id, item, at, at+1)
		return err
	})
}
func seedRefLanding(t *testing.T, f refusalLoopFixture, id, item, head, after string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings (landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after) VALUES (?,?,?,'verdict','landed',?,?,?,?)`, "landing-"+id, item, id, head, head, head, after)
		return err
	})
}
func sweepFixture(t *testing.T, f refusalLoopFixture, dry bool) []RefDisposition {
	t.Helper()
	return sweepFixtureEnv(t, f, dry, nil)
}

func sweepFixtureEnv(t *testing.T, f refusalLoopFixture, dry bool, gitEnv []string) []RefDisposition {
	t.Helper()
	refs, err := SweepRefs(context.Background(), RefSweepRequest{Root: f.root, Store: f.storePath, DryRun: dry, GitEnv: gitEnv})
	if err != nil {
		t.Fatal(err)
	}
	return refs
}
func refExists(t *testing.T, f refusalLoopFixture, ref string) bool {
	t.Helper()
	return runGit(t, f.root, "for-each-ref", "--format=%(refname)", ref) != ""
}

func TestRefSweepCoordinatesWithLandingBeforeEnumeratingRefs(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	scratch := scratchUnderDurable(t)
	// Deleting the last loose marker can remove its directory while a sibling
	// lander creates another marker. Both operations must hold land.lock.
	script := fmt.Sprintf(`#!/usr/bin/env python3
import fcntl, os, sys
if 'for-each-ref' in sys.argv or 'update-ref' in sys.argv:
    with open(%q, 'a+') as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            pass
        else:
            print('ref sweep is not coordinated with landing', file=sys.stderr)
            sys.exit(91)
os.execv(%q, [%q] + sys.argv[1:])
`, filepath.Join(f.root, ".git", "land.lock"), real, real)
	if err := writeForkSafe(filepath.Join(scratch, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	sweepFixtureEnv(t, f, false, []string{"PATH=" + scratch + string(os.PathListSeparator) + os.Getenv("PATH")})
}

func TestRefSweepKeepsOffTrunkPinsAfterSquashAndKeepsOperatorRefs(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, "base.txt"), "candidate\n")
	runGit(t, lane, "commit", "-qam", "candidate")
	head := runGit(t, lane, "rev-parse", "HEAD")
	// A different parent and message produce a squash commit, not an ancestor.
	tree := runGit(t, lane, "rev-parse", "HEAD^{tree}")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	squash := runGit(t, f.root, "commit-tree", tree, "-p", base, "-m", "squash candidate")
	runGit(t, f.root, "reset", "--hard", squash)
	for i, id := range []string{"attempt-one", "conflict-fix", "attempt-two"} {
		seedRefRun(t, f, id, "item-a", i)
		runGit(t, f.root, "update-ref", "refs/tillr/runs/"+id, head)
	}
	seedRefLanding(t, f, "attempt-two", "item-a", head, squash)
	runGit(t, f.root, "update-ref", "refs/tillr/landed/attempt-two", squash)
	runGit(t, f.root, "update-ref", "refs/tillr/held/item-a", head)
	runGit(t, f.root, "update-ref", "refs/tillr/recovery/item-b", base)
	before := runGit(t, f.root, "for-each-ref", "refs/tillr")
	plan := sweepFixture(t, f, true)
	if got := runGit(t, f.root, "for-each-ref", "refs/tillr"); got != before {
		t.Fatal("dry run changed refs")
	}
	removed := 0
	operators := 0
	for _, ref := range plan {
		if ref.Remove {
			removed++
		}
		if operatorRef(ref.Ref) {
			operators++
			if ref.Remove || !strings.Contains(ref.Reason, "operator owns") || !strings.Contains(ref.Reason, "item state=in-queue") || !strings.Contains(ref.Reason, "trunk contains commit=") {
				t.Fatalf("operator disposition: %+v", ref)
			}
		}
		if strings.Contains(ref.Ref, "/runs/") {
			switch {
			case strings.HasSuffix(ref.Ref, "/attempt-two"):
				if !ref.Remove || !strings.HasPrefix(ref.Reason, "run has a recorded landing") {
					t.Fatalf("landed squash pin disposition: %+v", ref)
				}
			case ref.Remove || !strings.Contains(ref.Reason, "retryable unexamined or pending run needs this pin"):
				t.Fatalf("off-trunk retryable pin disposition: %+v", ref)
			}
		}
	}
	if removed != 2 || operators != 2 {
		t.Fatalf("plan: %+v", plan)
	}
	sweepFixture(t, f, false)
	for _, id := range []string{"attempt-one", "conflict-fix"} {
		if got := runGit(t, f.root, "rev-parse", pinRef(id)); got != head {
			t.Fatalf("off-trunk pin %s = %s, want %s", id, got, head)
		}
	}
	if refExists(t, f, pinRef("attempt-two")) {
		t.Fatal("recorded landing run pin remains")
	}
	if refExists(t, f, "refs/tillr/landed/attempt-two") {
		t.Fatal("recorded marker remains")
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/held/item-a"); got != head {
		t.Fatal("held ref moved")
	}
	if got := runGit(t, f.root, "rev-parse", "refs/tillr/recovery/item-b"); got != base {
		t.Fatal("recovery ref moved")
	}
	runGit(t, f.root, "cat-file", "-e", head)
	if ancestry := runGit(t, f.root, "rev-list", TrunkRef); strings.Contains(ancestry, head) {
		t.Fatal("fixture didn't squash")
	}
	for _, ref := range sweepFixture(t, f, false) {
		if ref.Remove {
			t.Fatal("second sweep removed a ref:", ref)
		}
	}
}

func TestRefSweepKeepsReopenedItemsUnlandedPin(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	landed := runGit(t, f.root, "rev-parse", TrunkRef)
	seedRefLanding(t, f, "first", "item-a", landed, landed)
	finishByHand(t, f, "closed")
	finishByHand(t, f, "in-queue")
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	writeForkFile(t, filepath.Join(lane, "base.txt"), "reopened candidate\n")
	runGit(t, lane, "commit", "-qam", "reopened candidate")
	head := runGit(t, lane, "rev-parse", "HEAD")
	seedRefRun(t, f, "second", "item-a", 2)
	runGit(t, f.root, "update-ref", pinRef("first"), landed)
	runGit(t, f.root, "update-ref", pinRef("second"), head)
	runGit(t, lane, "reset", "--hard", landed)
	sweepFixture(t, f, false)
	if refExists(t, f, pinRef("first")) {
		t.Fatal("landed pin was not swept")
	}
	if !refExists(t, f, pinRef("second")) || runGit(t, f.root, "rev-parse", pinRef("second")) != head {
		t.Fatal("sweep lost the reopened item's unlanded candidate")
	}
}

func TestRefSweepRetiresSetAsideResetBaseWithItsItem(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	seedRefRun(t, f, "attempt", "item-a", 1)
	for _, name := range []string{"attempt", "attempt-set-aside-base", "unknown-set-aside-base"} {
		runGit(t, f.root, "update-ref", "refs/tillr/runs/"+name, head)
	}
	// Before settlement both pointers must survive for crash recovery.
	sweepFixture(t, f, false)
	if !refExists(t, f, "refs/tillr/runs/attempt-set-aside-base") {
		t.Fatal("retryable reset destination lost")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`)
		return err
	})
	sweepFixture(t, f, false)
	for _, name := range []string{"attempt", "attempt-set-aside-base"} {
		if refExists(t, f, "refs/tillr/runs/"+name) {
			t.Fatal("finished item's pin remains:", name)
		}
	}
	if !refExists(t, f, "refs/tillr/runs/unknown-set-aside-base") {
		t.Fatal("unknown reset destination deleted")
	}
}

func TestDrainRetiresSetAsideResetBaseAfterClosure(t *testing.T) {
	t.Parallel()
	p := newPendingTerminalFixture(t, true, "")
	l := p.replacement(t, &terminalSteps{})
	ref, err := l.SetAside(context.Background(), "item-a", "needs rework")
	if err != nil {
		t.Fatal(err)
	}
	if !refExists(t, p.f, ref+"-set-aside-base") {
		t.Fatal("set-aside did not retain reset destination")
	}
	fixtureWrite(t, p.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-a'`)
		return err
	})
	result, err := p.replacement(t, &terminalSteps{}).Run(context.Background())
	if err != nil || result.Stop != StopQueueDrained {
		t.Fatalf("drain: %+v / %v", result, err)
	}
	if refExists(t, p.f, ref+"-set-aside-base") {
		t.Fatal("closed set-aside item's reset pointer remains after drain")
	}
	if got := runGit(t, p.f.root, "rev-parse", ref); got != p.head {
		t.Fatalf("closed set-aside item's unlanded run pin = %s, want retained %s", got, p.head)
	}
	if err := exec.Command("git", "-C", p.f.root, "merge-base", "--is-ancestor", p.head, TrunkRef).Run(); err == nil {
		t.Fatalf("retained set-aside head %s is already on trunk", p.head)
	}
}

func TestRefSweepKeepsLiveLaneRetryableAndUnrecordedMarker(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	seedRefRun(t, f, "live", "item-a", 1)
	seedRefRun(t, f, "earlier-conflict-attempt", "item-a", 0)
	seedRefRun(t, f, "retry", "item-b", 2)
	finishByHand(t, f, "closed")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='leased', retention_state='leased',run_id='live' WHERE lane_id='lane-1'`)
		return err
	})
	for _, ref := range []string{"refs/tillr/runs/live", "refs/tillr/runs/earlier-conflict-attempt", "refs/tillr/runs/retry", "refs/tillr/landed/unrecorded"} {
		runGit(t, f.root, "update-ref", ref, head)
	}
	for _, ref := range sweepFixture(t, f, false) {
		if ref.Remove {
			t.Fatalf("unsafe deletion: %+v", ref)
		}
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET state='idle', retention_state='free',run_id=NULL`)
		return err
	})
	sweepFixture(t, f, false)
	if refExists(t, f, "refs/tillr/runs/live") || refExists(t, f, "refs/tillr/runs/earlier-conflict-attempt") {
		t.Fatal("closed pins not removed after lane release")
	}
	if !refExists(t, f, "refs/tillr/runs/retry") || !refExists(t, f, "refs/tillr/landed/unrecorded") {
		t.Fatal("retry evidence removed")
	}
}

func TestRefSweepKeepsRunsThatHaveNoItemLink(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	seedRefRun(t, f, "known", "item-a", 1)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES('unassociated',NULL,'lane-1','fixture','finished',1,2,'[]',1)`)
		return err
	})
	runGit(t, f.root, "update-ref", "refs/tillr/runs/unassociated", runGit(t, f.root, "rev-parse", TrunkRef))
	for _, ref := range sweepFixture(t, f, false) {
		if strings.HasPrefix(ref.Ref, "refs/heads/tillr/") {
			if ref.Remove {
				t.Fatalf("attached lane branch removed: %+v", ref)
			}
			continue
		}
		if ref.Remove || !strings.Contains(ref.Reason, "unknown run") {
			t.Fatalf("unassociated run: %+v", ref)
		}
	}
}

func TestRefSweepBoundsExaminedRetryPins(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	for i := 0; i < RetryPinLimit+3; i++ {
		id := fmt.Sprintf("attempt-%02d", i)
		seedRefRun(t, f, id, "item-a", i)
		runGit(t, f.root, "update-ref", "refs/tillr/runs/"+id, head)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, examinationDoneKind, id, struct{}{}, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))
		})
	}
	seedRefRun(t, f, "unexamined-old-attempt", "item-a", -1)
	runGit(t, f.root, "update-ref", "refs/tillr/runs/unexamined-old-attempt", head)
	sweepFixture(t, f, false)
	if got := strings.Fields(runGit(t, f.root, "for-each-ref", "--format=%(refname)", "refs/tillr/runs")); len(got) != RetryPinLimit+1 {
		t.Fatalf("retry pins: %v", got)
	}
	if refExists(t, f, "refs/tillr/runs/attempt-00") {
		t.Fatal("oldest attempt retained")
	}
}

func TestRefSweepForkMarkerSurvivesSiblingBoundaryComparison(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t, "item-a", "item-b")
	// Claim a sibling exactly as the loop does, with its bracket still open.
	plans := mustPlan(t, l)
	var sibling plannedApplication
	for _, p := range plans {
		if p.decision.ItemID == "item-b" {
			sibling = p
		}
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), sibling, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch sibling: %t %v", ok, err)
	}
	runGit(t, f.root, "update-ref", "refs/heads/patch/fixture", base)
	target := filepath.Join(f.laneRoot, "lane-2", WorktreeDir)
	before, err := l.snapshot(context.Background(), []string{target}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tree := runGit(t, f.root, "rev-parse", base+"^{tree}")
	head := runGit(t, f.root, "commit-tree", tree, "-p", base, "-m", "fork delivery")
	seedRefRun(t, f, "fork", "item-a", 1)
	seedRefLanding(t, f, "fork", "item-a", head, head)
	marker := "refs/tillr/landed/fork"
	runGit(t, f.root, "update-ref", marker, head)
	runGit(t, f.root, "update-ref", "refs/heads/patch/fixture", head)
	sweepFixture(t, f, false)
	if !refExists(t, f, marker) {
		t.Fatal("fork marker removed before sibling boundary")
	}
	after, err := l.snapshot(context.Background(), []string{target}, nil)
	if err != nil {
		t.Fatal(err)
	}
	violations, observed, err := CompareRunObserved(before, after)
	if err != nil || len(violations) != 0 || len(observed) != 0 {
		t.Fatalf("fork delivery boundary: %v %v %v", violations, observed, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ReleaseLaneByRun(tx, work.Decision.LaneID, work.Decision.RunRequest.RunID, false, l.cfg.Now())
		return err
	})
	if err := l.markExamined(context.Background(), work.Decision); err != nil {
		t.Fatal(err)
	}
	sweepFixture(t, f, false)
	if refExists(t, f, marker) {
		t.Fatal("fork marker remains after all siblings settle")
	}
}

func TestRefSweepForkMarkerDoesNotWaitForSupersededHistory(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	seedRefLanding(t, f, "fork-final", "item-a", head, head)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"fork-before-conflict", "fork-final"} {
			work := pendingWork{Decision: Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: id, ItemID: "item-a"}}}
			if err := appendEffect(tx, dispatchStartedKind, id, work, time.Now().UTC()); err != nil {
				return err
			}
		}
		return appendEffect(tx, examinationDoneKind, "fork-final", struct{}{}, time.Now().UTC())
	})
	marker := "refs/tillr/landed/fork-final"
	runGit(t, f.root, "update-ref", marker, head)
	sweepFixture(t, f, false)
	if refExists(t, f, marker) {
		t.Fatal("dead superseded attempt kept drained fork marker")
	}
}

func TestRefSweepNeverDereferencesSymbolicPinsIntoOperatorRefs(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	for _, name := range []string{"held", "recovery"} {
		id := "symbolic-" + name
		seedRefRun(t, f, id, "item-a", 1)
		operator := "refs/tillr/" + name + "/item-a"
		runGit(t, f.root, "update-ref", operator, head)
		runGit(t, f.root, "symbolic-ref", "refs/tillr/runs/"+id, operator)
	}
	finishByHand(t, f, "closed")
	sweepFixture(t, f, false)
	for _, name := range []string{"held", "recovery"} {
		if !refExists(t, f, "refs/tillr/"+name+"/item-a") {
			t.Fatal("symbolic pin deletion removed operator's", name, "ref")
		}
		if got := runGit(t, f.root, "rev-parse", "refs/tillr/"+name+"/item-a"); got != head {
			t.Fatal("operator ref changed")
		}
		if !refExists(t, f, "refs/tillr/runs/symbolic-"+name) {
			t.Fatal("unexpected symbolic ref was not retained for diagnosis")
		}
	}
}

func TestRefSweepDeletionDoesNotFollowAnAliasCreatedAfterEnumeration(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	seedRefRun(t, f, "sampled", "item-a", 1)
	finishByHand(t, f, "closed")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	pin, held := "refs/tillr/runs/sampled", "refs/tillr/held/item-a"
	runGit(t, f.root, "update-ref", pin, head)
	runGit(t, f.root, "update-ref", held, head)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(scratchUnderDurable(t), "git-wrapper")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(bin, "git")
	flag := filepath.Join(bin, "moved")
	// Model an external Git writer replacing a direct pin after it was sampled.
	writeForkFile(t, wrapper, fmt.Sprintf("#!/bin/sh\n%q \"$@\"\nstatus=$?\nif test \"$3\" = for-each-ref && ! test -f %q; then\n %q -C %q symbolic-ref %q %q || exit $?\n : > %q\nfi\nexit \"$status\"\n", realGit, flag, realGit, f.root, pin, held, flag))
	if err := os.Chmod(wrapper, 0755); err != nil {
		t.Fatal(err)
	}
	sweepFixtureEnv(t, f, false, []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")})
	if !refExists(t, f, held) {
		t.Fatal("concurrent alias caused deletion of operator ref")
	}
	if got := runGit(t, f.root, "rev-parse", held); got != head {
		t.Fatal("operator ref changed")
	}
	if refExists(t, f, pin) {
		t.Fatal("sampled pin was not deleted without dereferencing")
	}
}

func TestRefSweepOrdinaryMarkerDoesNotWaitForSibling(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	seedRefLanding(t, f, "ordinary", "item-a", head, head)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state, retention_state,run_id) VALUES('lane-2','leased', 'leased','sibling')`); err != nil {
			return err
		}
		return appendEffect(tx, "land.landing", "ordinary", map[string]string{"run_id": "ordinary", "item_id": "item-a", "result": "landed", "base_ref": "main"}, time.Now().UTC())
	})
	marker := "refs/tillr/landed/ordinary"
	runGit(t, f.root, "update-ref", marker, head)
	sweepFixture(t, f, false)
	if refExists(t, f, marker) {
		t.Fatal("ordinary squash marker waited for sibling despite durable receipt")
	}
}

func TestSavedEditCleanupDoesNotDeleteAnOperatorRefThroughAnAlias(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	seedRefRun(t, f, "saved-alias", "item-a", 1)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	writeForkFile(t, filepath.Join(l.lanePath("lane-1"), "base.txt"), "saved bytes\n")
	if stop := l.abandon(context.Background(), "lane-1", "saved-alias", l.headOf(context.Background(), "lane-1")); stop != "" {
		t.Fatal(stop)
	}
	ref := preservedPrefix + "saved-alias"
	head := runGit(t, f.root, "rev-parse", ref)
	operator := "refs/tillr/held/item-a"
	runGit(t, f.root, "update-ref", operator, head)
	runGit(t, f.root, "update-ref", "-d", ref)
	runGit(t, f.root, "symbolic-ref", ref, operator)
	finishByHand(t, f, "closed")
	if err := l.prunePreservedWork(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !refExists(t, f, operator) {
		t.Fatal("saved-edit pruning deleted operator's held ref")
	}
	if got := runGit(t, f.root, "rev-parse", operator); got != head {
		t.Fatal("operator ref changed")
	}
}

func TestRefSweepPassSurvivesVanishedRefAndRetriesFailures(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"vanished", "git failure"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f := newRefusalLoopFixture(t, "item-a")
			l := f.loop(t, &recordingSteps{}, &itemContentStager{})
			var report strings.Builder
			l.cfg.Report = &report
			seedRefRun(t, f, "saved", "item-a", 1)
			writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
			writeForkFile(t, filepath.Join(l.lanePath("lane-1"), "base.txt"), "saved bytes\n")
			if stop := l.abandon(ctx, "lane-1", "saved", l.headOf(ctx, "lane-1")); stop != "" {
				t.Fatal(stop)
			}
			finishByHand(t, f, "closed")
			ref := preservedPrefix + "saved"
			pin := "refs/tillr/runs/saved"
			runGit(t, f.root, "update-ref", pin, runGit(t, f.root, "rev-parse", TrunkRef))
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := scratchUnderDurable(t)
			flag := filepath.Join(bin, "injected")
			inject := fmt.Sprintf("%q -C %q show-ref --verify --quiet %q || exit 92\n %q -C %q update-ref -d %q || exit $?", realGit, f.root, ref, realGit, f.root, ref)
			if mode == "git failure" {
				inject = "echo 'injected sweep failure' >&2; exit 91"
			}
			script := fmt.Sprintf(`#!/bin/sh
if test "$3 $4" = "update-ref --stdin" && ! test -f %q; then
 : > %q
 %s
fi
exec %q "$@"
`, flag, flag, inject, realGit)
			if err := writeForkSafe(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			l.cfg.ChildEnv = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
			if stop, err := l.passMode(ctx, &LoopResult{}); stop != StopQueueDrained || err != nil {
				t.Fatalf("pass stopped: %q, %v", stop, err)
			}
			if _, err := os.Stat(flag); err != nil {
				t.Fatal("sweep did not reach injected race/failure:", err)
			}
			if mode == "git failure" {
				if !strings.Contains(report.String(), "injected sweep failure") || !refExists(t, f, ref) || !refExists(t, f, pin) {
					t.Fatalf("failed sweep was not reported or deleted refs: %s", &report)
				}
				if stop, err := l.passMode(ctx, &LoopResult{}); stop != StopQueueDrained || err != nil {
					t.Fatalf("next pass stopped: %q, %v", stop, err)
				}
			}
			if refExists(t, f, ref) || refExists(t, f, pin) {
				t.Fatal("settled refs remain")
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				saved, err := ReadPreservedWork(r)
				if err == nil && (len(saved) != 1 || !saved[0].Pruned) {
					t.Fatalf("missing pruning event: %+v", saved)
				}
				return err
			})
		})
	}
}

func TestRefSweepSettlesSavesInSeparateRepository(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	repo := scratchUnderDurable(t)
	// A separate target need not have the main repository's trunk branch.
	runGit(t, repo, "init", "-qb", "foreign")
	runGit(t, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-qm", "fixture")
	head := runGit(t, repo, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"already-gone", "still-present"} {
			p := PreservedWork{RunID: id, ItemID: "item-a", Repository: repo, Ref: preservedPrefix + id}
			if err := appendEffect(tx, workPreservedKind, id, p, l.cfg.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	runGit(t, repo, "update-ref", preservedPrefix+"still-present", head)
	finishByHand(t, f, "closed")
	if err := l.pruneRunRefs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := runGit(t, repo, "for-each-ref", preservedPrefix); got != "" {
		t.Fatal("settled saved edits remain:", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		saved, err := ReadPreservedWork(r)
		if err == nil && (len(saved) != 2 || !saved[0].Pruned || !saved[1].Pruned) {
			t.Fatalf("missing prune receipts: %+v", saved)
		}
		return err
	})
}

func TestRefSweepSavedEditsUseExistingRetention(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	seedRefRun(t, f, "saved", "item-a", 1)
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), FenceFile), "")
	writeForkFile(t, filepath.Join(l.lanePath("lane-1"), "base.txt"), "uncommitted work\n")
	if stop := l.abandon(context.Background(), "lane-1", "saved", l.headOf(context.Background(), "lane-1")); stop != "" {
		t.Fatal(stop)
	}
	ref := preservedPrefix + "saved"
	sweepFixture(t, f, false)
	if !refExists(t, f, ref) {
		t.Fatal("retryable saved edits removed")
	}
	finishByHand(t, f, "closed")
	sweepFixture(t, f, true)
	if !refExists(t, f, ref) {
		t.Fatal("dry run removed saved edits")
	}
	sweepFixture(t, f, false)
	if refExists(t, f, ref) {
		t.Fatal("finished saved edits remain")
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		saved, err := ReadPreservedWork(r)
		if err == nil && (len(saved) != 1 || !saved[0].Pruned) {
			t.Fatalf("missing pruning event: %+v", saved)
		}
		return err
	})
	for _, ref := range sweepFixture(t, f, false) {
		if ref.Remove {
			t.Fatal("repeat removed:", ref)
		}
	}
}

func TestRefSweepKeepsRebasingLaneAndCollectsAbandonedBranch(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"--merge", "--apply"} {
		t.Run(backend, func(t *testing.T) {
			f := newRefusalLoopFixture(t, "item-a")
			lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
			branch := runGit(t, lane, "symbolic-ref", "HEAD")
			writeForkFile(t, filepath.Join(lane, "base.txt"), "lane\n")
			runGit(t, lane, "commit", "-qam", "lane change")
			head := runGit(t, lane, "rev-parse", "HEAD")
			abandoned := branch + "-abandoned"
			runGit(t, f.root, "update-ref", abandoned, head)
			writeForkFile(t, filepath.Join(f.root, "base.txt"), "trunk\n")
			runGit(t, f.root, "commit", "-qam", "trunk change")
			cmd := exec.Command("git", "-C", lane, "rebase", backend, TrunkRef)
			if out, err := cmd.CombinedOutput(); err == nil || runGit(t, lane, "ls-files", "-u") == "" || runGit(t, lane, "rev-parse", "--abbrev-ref", "HEAD") != "HEAD" {
				t.Fatalf("expected detached rebase conflict: %v: %s", err, out)
			}
			for _, ref := range sweepFixture(t, f, true) {
				if ref.Ref == branch && ref.Remove {
					t.Errorf("dry run would delete rebasing branch: %+v", ref)
				}
			}
			sweepFixture(t, f, false)
			if !refExists(t, f, branch) || refExists(t, f, abandoned) {
				t.Fatalf("expected only the rebasing branch to survive: %s", runGit(t, f.root, "branch", "-v"))
			}
			runGit(t, lane, "rebase", "--abort")
			assertLaneClean(t, lane, head)
		})
	}
}

func TestRefSweepStopsOnUnreadableRebaseHeadName(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	branch := runGit(t, lane, "symbolic-ref", "HEAD")
	head := runGit(t, lane, "rev-parse", "HEAD")
	abandoned := branch + "-abandoned"
	runGit(t, f.root, "update-ref", abandoned, head)
	runGit(t, lane, "switch", "--detach")
	headName := filepath.Join(runGit(t, lane, "rev-parse", "--absolute-git-dir"), "rebase-merge", "head-name")

	// Let planning see two unused branches. At the final worktree check,
	// a directory in place of head-name makes the read fail even as root.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := scratchUnderDurable(t)
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case " $*" in
  *" worktree list --porcelain")
    marker=%q
    if [ -d "$marker" ]; then
      mkdir -p %q
    else
      mkdir "$marker"
    fi ;;
esac
exec %q "$@"
`, filepath.Join(bin, "listed"), headName, realGit)
	if err := writeForkSafe(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	checkFailure := func(gitEnv []string) []RefDisposition {
		t.Helper()
		refs, err := SweepRefs(context.Background(), RefSweepRequest{Root: f.root, Store: f.storePath, GitEnv: gitEnv})
		if !errors.Is(err, syscall.EISDIR) || !strings.Contains(err.Error(), headName) {
			t.Errorf("expected read error for %s, got %v", headName, err)
		}
		for _, ref := range []string{branch, abandoned} {
			if !refExists(t, f, ref) || runGit(t, f.root, "rev-parse", ref) != head {
				t.Errorf("sweep lost or moved %s", ref)
			}
		}
		return refs
	}
	plan := checkFailure([]string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")})
	for _, ref := range []string{branch, abandoned} {
		if !slices.ContainsFunc(plan, func(d RefDisposition) bool { return d.Ref == ref && d.Remove }) {
			t.Fatalf("expected %s scheduled for deletion before the recheck: %+v", ref, plan)
		}
	}
	// The next sweep encounters the same directory before it can plan.
	if refs := checkFailure(nil); len(refs) != 0 {
		t.Fatalf("planned despite unreadable rebase metadata: %+v", refs)
	}

	if err := os.Remove(headName); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, headName, branch+"\n")
	sweepFixture(t, f, false)
	if runGit(t, f.root, "rev-parse", branch) != head || refExists(t, f, abandoned) {
		t.Fatal("with readable metadata only the rebasing branch should survive")
	}
}

func TestRefSweepRechecksCheckoutBeforeDeletingUnchangedBranch(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	lane := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
	branch := runGit(t, lane, "symbolic-ref", "HEAD")
	runGit(t, lane, "switch", "--detach")
	refs := sweepFixture(t, f, true)
	var planned *RefDisposition
	for i := range refs {
		if refs[i].Ref == branch {
			planned = &refs[i]
		}
	}
	if planned == nil || !planned.Remove {
		t.Fatalf("expected detached branch to be scheduled for deletion: %+v", refs)
	}
	runGit(t, lane, "switch", strings.TrimPrefix(branch, "refs/heads/"))
	if err := deleteSettledRefs(context.Background(), f.root, refs); err != nil {
		t.Fatal(err)
	}
	if planned.Remove || !refExists(t, f, branch) {
		t.Fatalf("did not retain branch after checkout at the sampled SHA: %+v", planned)
	}
}

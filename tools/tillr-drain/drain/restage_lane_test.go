package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// restageScenario is a clean lane holding one unlanded commit whose item_base_sha is on neither
// the lane HEAD nor the rewritten trunk, with the stale-base hold already recorded (the shape
// TILLR-506 reproduces). No candidate is recorded for the run: the lane is the only record.
type restageScenario struct {
	f        refusalLoopFixture
	l        *Loop
	worktree string
	laneHead string
	oldBase  string
	newBase  string
	runID    string
}

const restageRun = "run-item-a-a1-n1"

func newRestageScenario(t *testing.T) restageScenario {
	t.Helper()
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	worktree := l.laneTarget("lane-1")
	trunkOld := runGit(t, f.root, "rev-parse", TrunkRef)
	// The item base is a commit neither the lane HEAD nor trunk contains, as in the incident
	// where the recorded base was on neither (TILLR-506).
	oldBase := runGit(t, f.root, "commit-tree", trunkOld+"^{tree}", "-m", "item base the lane was staged on")
	writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), oldBase+"\n")
	if err := os.MkdirAll(filepath.Join(worktree, "tools/item-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(worktree, "tools/item-a/rewrite-work.txt"), "useful work\n")
	runGit(t, worktree, "add", ".")
	runGit(t, worktree, "commit", "-qm", "useful off-trunk work")
	laneHead := runGit(t, worktree, "rev-parse", "HEAD")
	runGit(t, f.root, "update-ref", pinRef(restageRun), laneHead)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?,?,?,?,?,?,?,?)`,
			restageRun, "item-a", "lane-1", "fixture", "exited", 1, 2, "[]", 1)
		return err
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: restageRun, LaneID: "lane-1", HeadSHA: laneHead}, ReasonStaleBase,
		"item_base_sha is on neither lane HEAD nor rewritten trunk; class: "+staleBaseNoCandidateClassKey); err != nil {
		t.Fatal(err)
	}
	// Rewrite trunk to an unrelated root: the old base and the lane's unlanded commit are both off it.
	newBase := runGit(t, f.root, "commit-tree", oldBase+"^{tree}", "-m", "rewritten trunk")
	trunkRef := runGit(t, f.root, "rev-parse", "--symbolic-full-name", TrunkRef)
	runGit(t, f.root, "update-ref", trunkRef, newBase, trunkOld)
	return restageScenario{f: f, l: l, worktree: worktree, laneHead: laneHead, oldBase: oldBase, newBase: newBase, runID: restageRun}
}

// faultState returns the item's active fault sequence, or 0 when the item has no active fault.
func (s restageScenario) faultState(t *testing.T) (int64, string) {
	t.Helper()
	var seq int64
	var reason string
	fixtureRead(t, s.f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if f, ok := faults["item-a"]; ok {
			seq, reason = f.Seq, f.Reason
		}
		return nil
	})
	return seq, reason
}

// snapshot captures what a refused restage must leave unchanged.
type restageSnapshot struct {
	head, status, baseFile, itemBaseFile string
	fault                                int64
	preservedRef                         string
}

func (s restageScenario) snapshot(t *testing.T) restageSnapshot {
	t.Helper()
	seq, _ := s.faultState(t)
	return restageSnapshot{
		head:         runGit(t, s.worktree, "rev-parse", "HEAD"),
		status:       runGit(t, s.worktree, "status", "--porcelain", "--untracked-files=all"),
		baseFile:     readLaneFileForTest(t, filepath.Join(s.l.laneDirPath("lane-1"), BaseSHAFile)),
		itemBaseFile: readLaneFileForTest(t, filepath.Join(s.l.laneDirPath("lane-1"), ItemBaseSHAFile)),
		fault:        seq,
		preservedRef: runGitAllowEmpty(t, s.f.root, "for-each-ref", "--format=%(objectname)", preservedPrefix+"lane-tip-"+s.laneHead),
	}
}

func (s restageScenario) assertUnchanged(t *testing.T, before restageSnapshot) {
	t.Helper()
	after := s.snapshot(t)
	if after != before {
		t.Fatalf("refused restage changed state:\nbefore %+v\nafter  %+v", before, after)
	}
}

func readLaneFileForTest(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

// runGitAllowEmpty is runGit for a command that may print nothing, such as a missing ref.
func runGitAllowEmpty(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runGitAllowError(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

func actingRequest(s restageScenario, head string) RestageRequest {
	return RestageRequest{ItemID: "item-a", RunID: s.runID, Head: head, ItemBase: s.oldBase, Trunk: s.newBase, Why: "operator restage after rewrite", By: "operator"}
}

// TestRestageLaneCheckReadsEvidenceWithoutChange checks the first form: it prints the lane HEAD,
// item base and trunk, and changes nothing.
func TestRestageLaneCheckReadsEvidenceWithoutChange(t *testing.T) {
	ctx := context.Background()
	s := newRestageScenario(t)
	before := s.snapshot(t)
	res, err := s.l.RestageLane(ctx, RestageRequest{ItemID: "item-a", RunID: s.runID})
	if err != nil {
		t.Fatal(err)
	}
	if res.Acted || res.Head != s.laneHead || res.ItemBase != s.oldBase || res.Trunk != s.newBase {
		t.Fatalf("check form read %+v, want head %s item base %s trunk %s, not acted", res, s.laneHead, s.oldBase, s.newBase)
	}
	s.assertUnchanged(t, before)
}

// TestRestageLaneRestagesAndAuthorizesOneRetry is the supported path: it saves the unlanded
// HEAD, moves the lane and both base files to trunk, clears the hold, and authorizes one retry.
// It also repins the run ref to trunk first, as a fresh staging would, to show the saved work
// does not depend on that ref.
func TestRestageLaneRestagesAndAuthorizesOneRetry(t *testing.T) {
	for _, repin := range []bool{false, true} {
		name := "run-ref-unchanged"
		if repin {
			name = "run-ref-repinned-by-fresh-staging"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newRestageScenario(t)
			if repin {
				runGit(t, s.f.root, "update-ref", pinRef(s.runID), s.newBase)
			}
			seq, reason := s.faultState(t)
			if seq == 0 || reason != ReasonStaleBase {
				t.Fatalf("precondition: want an active stale-base hold, got seq %d reason %q", seq, reason)
			}
			res, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead))
			if err != nil {
				t.Fatalf("restage: %v", err)
			}
			if !res.Acted {
				t.Fatalf("restage did not act: %+v", res)
			}
			preservedRef := preservedPrefix + "lane-tip-" + s.laneHead
			if got := runGit(t, s.f.root, "rev-parse", preservedRef); got != s.laneHead {
				t.Fatalf("preserved ref %s = %s, want %s", preservedRef, got, s.laneHead)
			}
			if got := runGit(t, s.f.root, "show", preservedRef+":tools/item-a/rewrite-work.txt"); got != "useful work" {
				t.Fatalf("saved work = %q", got)
			}
			if got := runGit(t, s.worktree, "rev-parse", "HEAD"); got != s.newBase {
				t.Fatalf("lane HEAD = %s, want trunk %s", got, s.newBase)
			}
			for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
				if got := readLaneFileForTest(t, filepath.Join(s.l.laneDirPath("lane-1"), name)); got != s.newBase {
					t.Fatalf("%s = %s, want %s", name, got, s.newBase)
				}
			}
			if seq, _ := s.faultState(t); seq != 0 {
				t.Fatalf("stale-base hold still active at seq %d after restage", seq)
			}

			// One retry only: a repeat prints the recorded result, writes nothing, and authorizes no
			// second retry (D-OD22 rule 6).
			before := s.snapshot(t)
			rep, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead))
			if err != nil || !rep.Recorded || rep.Acted || rep.Head != s.laneHead || rep.Trunk != s.newBase {
				t.Fatalf("repeat restage = %+v, %v; want the recorded result", rep, err)
			}
			s.assertUnchanged(t, before)
			assertRetriesForRun(t, s.f, s.runID, 1)
		})
	}
}

// TestRestageLaneRefusesWithoutMutation covers the refusals D-OD22 rule 2 and rule 3 name. Each
// refused call must leave HEAD, the worktree, both base files, the hold and the preserved refs
// exactly as they were.
func TestRestageLaneRefusesWithoutMutation(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(t *testing.T, s restageScenario)
		req   func(s restageScenario) RestageRequest
		want  string
	}{
		{
			name: "changed-head-evidence",
			req:  func(s restageScenario) RestageRequest { return actingRequest(s, s.oldBase) },
			want: "evidence changed",
		},
		{
			name: "dirty-worktree",
			setup: func(t *testing.T, s restageScenario) {
				writeForkFile(t, filepath.Join(s.worktree, "dirty.txt"), "uncommitted\n")
			},
			req:  func(s restageScenario) RestageRequest { return actingRequest(s, s.laneHead) },
			want: "uncommitted or untracked",
		},
		{
			name: "preserved-ref-names-another-commit",
			setup: func(t *testing.T, s restageScenario) {
				runGit(t, s.worktree, "update-ref", preservedPrefix+"lane-tip-"+s.laneHead, s.oldBase)
			},
			req:  func(s restageScenario) RestageRequest { return actingRequest(s, s.laneHead) },
			want: "already names",
		},
		{
			name: "active-lane",
			setup: func(t *testing.T, s restageScenario) {
				// A lane leased to a run, and another live loop session still inside its pass
				// window: setAsideLaneHeld reports that as an active holder.
				owner, err := json.Marshal(LoopOwner{Domain: "other-host", UID: 4242})
				if err != nil {
					t.Fatal(err)
				}
				next := s.l.cfg.Now().UnixMilli() + 3600_000
				fixtureWrite(t, s.f, func(tx *store.Tx) error {
					if _, err := tx.Exec(`INSERT INTO lanes(lane_id,state,run_id) VALUES('lane-1','running','run-live') ON CONFLICT(lane_id) DO UPDATE SET state='running', run_id='run-live'`); err != nil {
						return err
					}
					_, err := tx.Exec(`INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,loop_owner) VALUES('sess-live',1,1,?,?)`, next, owner)
					return err
				})
			},
			req:  func(s restageScenario) RestageRequest { return actingRequest(s, s.laneHead) },
			want: "held",
		},
		{
			name: "partial-commit-flags",
			req: func(s restageScenario) RestageRequest {
				return RestageRequest{ItemID: "item-a", RunID: s.runID, Head: s.laneHead, Why: "x"}
			},
			want: "together",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newRestageScenario(t)
			if tc.setup != nil {
				tc.setup(t, s)
			}
			before := s.snapshot(t)
			_, err := s.l.RestageLane(ctx, tc.req(s))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("restage error = %v, want one containing %q", err, tc.want)
			}
			s.assertUnchanged(t, before)
		})
	}
}

// heldStaleLane settles a clean lane with unlanded work off its item base, so the drain itself
// raises the stale-base hold and saves the snapshot. onTrunk selects the shape: an item base that
// is the trunk tip the lane does not contain, or a base that is on neither trunk nor HEAD. The
// lane stays leased to the held run, as it does in a live loop.
func heldStaleLane(t *testing.T, onTrunk bool) (f refusalLoopFixture, l *Loop, head, runID string) {
	t.Helper()
	ctx := context.Background()
	f, l, trunkTip := onTrunkUnlandedLane(t)
	runID = "run-item-a-a1"
	if !onTrunk {
		off := runGit(t, f.root, "commit-tree", trunkTip+"^{tree}", "-m", "base from before a rewrite")
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), off+"\n")
	}
	head = runGit(t, l.laneTarget("lane-1"), "rev-parse", "HEAD")
	owner, err := l.currentLoopOwner()
	if err != nil {
		t.Fatal(err)
	}
	session, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// This loop's own live session must not count as another holder of the lane.
		if _, err := tx.Exec(`INSERT INTO drain_sessions(session_id,started_at,refreshed_at,next_pass_at,loop_owner) VALUES('sess-own',1,1,?,?)`, l.cfg.Now().UnixMilli()+3600_000, session); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE runs SET state='exited', exit_code=0 WHERE run_id=?`, runID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES('lane-1','leased','leased',?,NULL) ON CONFLICT(lane_id) DO UPDATE SET state='leased', retention_state='leased', run_id=excluded.run_id, leased_until=NULL`, runID)
		return err
	})
	if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunkTip, l.cfg.Now().UTC()); !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("settle error = %v, want errItemFaultHeld", err)
	}
	return f, l, head, runID
}

func staleBaseHeld(t *testing.T, f refusalLoopFixture) bool {
	t.Helper()
	held := false
	fixtureRead(t, f, func(r *store.Reader) error {
		_, held = readFaultsForTest(t, r)["item-a"]
		return nil
	})
	return held
}

// The loop clears a stale-base hold on a clean lane itself (operating ruling 3.11): the unlanded
// head is saved, the lane and both base files move to trunk, the lane is free, and one retry is
// authorized. Settling the lane again does not raise the hold.
func TestHeldStaleBaseLaneRestagesAutomatically(t *testing.T) {
	for name, onTrunk := range map[string]bool{"item-base-on-trunk": true, "item-base-off-trunk": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f, l, head, runID := heldStaleLane(t, onTrunk)
			var report strings.Builder
			l.cfg.Report = &report
			trunk := runGit(t, f.root, "rev-parse", TrunkRef)
			if err := l.restageHeldStaleBases(ctx); err != nil {
				t.Fatal(err)
			}
			if staleBaseHeld(t, f) {
				t.Fatalf("stale-base hold is still active: %s", report.String())
			}
			for _, ref := range []string{preservedPrefix + "lane-tip-" + head, preservedPrefix + runID + "^1"} {
				if got := runGit(t, f.root, "rev-parse", ref); got != head {
					t.Fatalf("%s = %s, want saved head %s", ref, got, head)
				}
			}
			assertLaneClean(t, l.laneTarget("lane-1"), trunk)
			for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
				if got := l.laneFile("lane-1", name); got != trunk {
					t.Fatalf("%s = %s, want trunk %s", name, got, trunk)
				}
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var retries int
				var by, laneState string
				if err := r.QueryRow(`SELECT COUNT(*), MAX(requested_by) FROM retries WHERE item_id='item-a' AND supersedes_run_id=?`, runID).Scan(&retries, &by); err != nil {
					return err
				}
				if retries != 1 || by != staleBaseRestageBy {
					t.Fatalf("retries = %d by %q, want one by %q", retries, by, staleBaseRestageBy)
				}
				if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id='lane-1'`).Scan(&laneState); err != nil {
					return err
				}
				if laneState != "idle" {
					t.Fatalf("lane state = %q, want idle", laneState)
				}
				return nil
			})
			if _, err := l.settleRebasedBaseForRecovery(ctx, "lane-1", "item-a", runID, "", trunk, l.cfg.Now().UTC()); err != nil {
				t.Fatalf("settling the restaged lane = %v, want no hold", err)
			}
			if err := l.restageHeldStaleBases(ctx); err != nil {
				t.Fatalf("second pass: %v", err)
			}
		})
	}
}

// Anything short of a clean, saved, inactive lane keeps the hold for the investigation and changes
// neither the lane nor its base files.
func TestHeldStaleBaseLaneStaysHeldWhenNotProvedSafe(t *testing.T) {
	cases := map[string]func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string){
		"dirty": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			writeForkFile(t, filepath.Join(l.laneTarget("lane-1"), "dirty.txt"), "uncommitted\n")
		},
		"head-moved-past-snapshot": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			runGit(t, l.laneTarget("lane-1"), "commit", "--allow-empty", "-qm", "later work")
		},
		"snapshot-missing": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			runGit(t, f.root, "update-ref", "-d", preservedPrefix+runID)
		},
		"lane-tip-ref-conflicts": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			runGit(t, f.root, "update-ref", preservedPrefix+"lane-tip-"+head, TrunkRef)
		},
		"run-still-active": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.active == nil {
				l.active = map[string]bool{}
			}
			l.active[runID] = true
		},
		"pool-lane-not-leased-to-the-run": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE lanes SET state='idle', run_id=NULL WHERE lane_id='lane-1'`)
				return err
			})
		},
		"already-restaged-automatically": func(t *testing.T, f refusalLoopFixture, l *Loop, head, runID string) {
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES('retry-old','item-a','run-item-a-a0',?,'x',1)`, staleBaseRestageBy)
				return err
			})
		},
	}
	refusals := map[string]string{
		"dirty":                           "uncommitted or untracked",
		"head-moved-past-snapshot":        "not lane HEAD",
		"snapshot-missing":                "no saved snapshot",
		"lane-tip-ref-conflicts":          "already names",
		"run-still-active":                "still being examined",
		"pool-lane-not-leased-to-the-run": "not leased to held run",
		"already-restaged-automatically":  "", // not tried again, so nothing is reported
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f, l, head, runID := heldStaleLane(t, true)
			var report strings.Builder
			l.cfg.Report = &report
			change(t, f, l, head, runID)
			worktree := l.laneTarget("lane-1")
			before := []string{runGit(t, worktree, "rev-parse", "HEAD"), runGitAllowEmpty(t, worktree, "status", "--porcelain"), l.laneFile("lane-1", BaseSHAFile), l.laneFile("lane-1", ItemBaseSHAFile)}
			if err := l.restageHeldStaleBases(context.Background()); err != nil {
				t.Fatal(err)
			}
			after := []string{runGit(t, worktree, "rev-parse", "HEAD"), runGitAllowEmpty(t, worktree, "status", "--porcelain"), l.laneFile("lane-1", BaseSHAFile), l.laneFile("lane-1", ItemBaseSHAFile)}
			if strings.Join(after, "|") != strings.Join(before, "|") {
				t.Fatalf("declined restage changed the lane:\nbefore %q\nafter  %q", before, after)
			}
			if !staleBaseHeld(t, f) {
				t.Fatal("hold was cleared without a proved restage")
			}
			if want := refusals[name]; (want == "") != (report.Len() == 0) || !strings.Contains(report.String(), want) {
				t.Fatalf("report = %q, want one naming %q", report.String(), want)
			}
		})
	}
}

// A loop that stops after the reset and before the retry is authorized finishes on a later pass.
func TestHeldStaleBaseRestageFinishesAfterInterruption(t *testing.T) {
	ctx := context.Background()
	f, l, head, runID := heldStaleLane(t, true)
	trunk := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", preservedPrefix+"lane-tip-"+head, head)
	if err := l.resetStaleBaseLaneToTrunk(ctx, "lane-1", runID, trunk); err != nil {
		t.Fatal(err)
	}
	if err := l.runTrunkProofStep(ctx, &LoopResult{}, false); err != nil { // the loop step that calls the restage
		t.Fatal(err)
	}
	if staleBaseHeld(t, f) {
		t.Fatal("interrupted restage left the hold active")
	}
	assertLaneClean(t, l.laneTarget("lane-1"), trunk)
}

// assertRetriesForRun checks how many retries supersede the run.
func assertRetriesForRun(t *testing.T, f refusalLoopFixture, runID string, want int) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id='item-a' AND supersedes_run_id=?`, runID).Scan(&n); err != nil {
			return err
		}
		if n != want {
			t.Fatalf("retries superseding %s = %d, want %d", runID, n, want)
		}
		return nil
	})
}

// addSnapshot saves the run's snapshot as a commit whose first parent is the lane HEAD, the shape
// the drain saves when a run ends with work, so the restage reads it as present.
func addSnapshot(t *testing.T, s restageScenario) {
	t.Helper()
	snap := runGit(t, s.f.root, "commit-tree", s.laneHead+"^{tree}", "-p", s.laneHead, "-m", "snapshot of the unlanded work")
	runGit(t, s.f.root, "update-ref", preservedPrefix+s.runID, snap)
}

// TestRestageLaneStopsBeforeResetWhenSavedRefsChange is the second check before the reset (D-OD22
// rule 4.2): a missing or repointed lane-tip ref or snapshot stops the restage, and HEAD, the
// worktree, both base files, the fault and the retry records stay as they were.
func TestRestageLaneStopsBeforeResetWhenSavedRefsChange(t *testing.T) {
	cases := map[string]func(t *testing.T, s restageScenario){
		"lane-tip-missing": func(t *testing.T, s restageScenario) {
			runGit(t, s.f.root, "update-ref", "-d", preservedPrefix+"lane-tip-"+s.laneHead)
		},
		"lane-tip-repointed": func(t *testing.T, s restageScenario) {
			runGit(t, s.f.root, "update-ref", preservedPrefix+"lane-tip-"+s.laneHead, s.oldBase)
		},
		"snapshot-missing": func(t *testing.T, s restageScenario) {
			runGit(t, s.f.root, "update-ref", "-d", preservedPrefix+s.runID)
		},
		"snapshot-repointed": func(t *testing.T, s restageScenario) {
			other := runGit(t, s.f.root, "commit-tree", s.laneHead+"^{tree}", "-p", s.oldBase, "-m", "another snapshot")
			runGit(t, s.f.root, "update-ref", preservedPrefix+s.runID, other)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newRestageScenario(t)
			addSnapshot(t, s)
			before := s.snapshot(t)
			setRestageHook(s.l, func(point string) error {
				if point == "after-intent" {
					change(t, s)
				}
				return nil
			})
			_, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead))
			if err == nil || !strings.Contains(err.Error(), "before the reset") {
				t.Fatalf("restage error = %v, want a refusal before the reset", err)
			}
			// The lane-tip ref saved before the intent stays (D-OD22 rule 3: refs already saved stay), so
			// only the saved-ref field is excluded from the comparison.
			before.preservedRef = ""
			after := s.snapshot(t)
			after.preservedRef = ""
			if after != before {
				t.Fatalf("refused restage changed state:\nbefore %+v\nafter  %+v", before, after)
			}
			assertRetriesForRun(t, s.f, s.runID, 0)
		})
	}
}

// TestRestageLaneRechecksSavedRefsAfterReset is the check before the retry is authorized (D-OD22
// rule 4.3): when the lane-tip ref or the snapshot no longer names its recorded commit after the
// reset, no retry is authorized and the stale-base hold stays.
func TestRestageLaneRechecksSavedRefsAfterReset(t *testing.T) {
	cases := map[string]func(t *testing.T, s restageScenario){
		"lane-tip-missing": func(t *testing.T, s restageScenario) {
			runGit(t, s.f.root, "update-ref", "-d", preservedPrefix+"lane-tip-"+s.laneHead)
		},
		"lane-tip-repointed": func(t *testing.T, s restageScenario) {
			runGit(t, s.f.root, "update-ref", preservedPrefix+"lane-tip-"+s.laneHead, s.oldBase)
		},
		"snapshot-missing": func(t *testing.T, s restageScenario) {
			runGit(t, s.f.root, "update-ref", "-d", preservedPrefix+s.runID)
		},
		"snapshot-repointed": func(t *testing.T, s restageScenario) {
			other := runGit(t, s.f.root, "commit-tree", s.laneHead+"^{tree}", "-p", s.oldBase, "-m", "another snapshot")
			runGit(t, s.f.root, "update-ref", preservedPrefix+s.runID, other)
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newRestageScenario(t)
			addSnapshot(t, s)
			seq, _ := s.faultState(t)
			setRestageHook(s.l, func(point string) error {
				if point == "after-reset" {
					change(t, s)
				}
				return nil
			})
			_, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead))
			if err == nil || !strings.Contains(err.Error(), "before the retry was authorized") {
				t.Fatalf("restage error = %v, want a refusal before the retry", err)
			}
			if got := runGit(t, s.worktree, "rev-parse", "HEAD"); got != s.newBase {
				t.Fatalf("lane HEAD = %s, want the reset to trunk %s", got, s.newBase)
			}
			if got, _ := s.faultState(t); got != seq {
				t.Fatalf("stale-base hold changed to seq %d, want it to stay at %d", got, seq)
			}
			assertRetriesForRun(t, s.f, s.runID, 0)
		})
	}
}

// TestRestageLaneFinishesInterruptedRestage stops a restage after its intent and after its reset,
// then runs it again: the second run finishes the restage with one retry, and a repeat after
// completion prints the recorded result and authorizes no second retry (D-OD22 rules 5 and 6).
func TestRestageLaneFinishesInterruptedRestage(t *testing.T) {
	for _, point := range []string{"after-intent", "after-reset"} {
		t.Run(point, func(t *testing.T) {
			ctx := context.Background()
			s := newRestageScenario(t)
			setRestageHook(s.l, func(p string) error {
				if p == point {
					return errors.New("loop stopped")
				}
				return nil
			})
			if _, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead)); err == nil || !strings.Contains(err.Error(), "loop stopped") {
				t.Fatalf("interrupted restage error = %v, want the stop", err)
			}
			if seq, _ := s.faultState(t); seq == 0 {
				t.Fatal("interrupted restage cleared the hold before its final transaction")
			}
			setRestageHook(s.l, nil)
			check, err := s.l.RestageLane(ctx, RestageRequest{ItemID: "item-a", RunID: s.runID})
			if err != nil || !check.Resumed || check.Head != s.laneHead || check.ItemBase != s.oldBase {
				t.Fatalf("check after interruption = %+v, %v; want a resumed intent for head %s", check, err, s.laneHead)
			}
			res, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead))
			if err != nil || !res.Acted {
				t.Fatalf("resumed restage = %+v, %v; want it acted", res, err)
			}
			if got := runGit(t, s.worktree, "rev-parse", "HEAD"); got != s.newBase {
				t.Fatalf("lane HEAD = %s, want trunk %s", got, s.newBase)
			}
			if seq, _ := s.faultState(t); seq != 0 {
				t.Fatalf("stale-base hold still active at seq %d", seq)
			}
			assertRetriesForRun(t, s.f, s.runID, 1)
			again, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead))
			if err != nil || !again.Recorded || again.Head != s.laneHead || again.PreservedRef != preservedPrefix+"lane-tip-"+s.laneHead {
				t.Fatalf("repeat after completion = %+v, %v; want the recorded result", again, err)
			}
			assertRetriesForRun(t, s.f, s.runID, 1)
		})
	}
}

func TestRestageHeldStaleBaseInvalidatesWorkflowNodeReuse(t *testing.T) {
	runCase := func(t *testing.T, withWriteStage bool) {
		ctx := context.Background()
		f, l := passFixture(t, "item-a")
		if l.cfg.Policy == nil {
			l.cfg.Policy = &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}}
		}
		l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
		writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), `{"gate":{"argv":["true"]}}`)
		wf := `{"name":"audible-deliver","version":1,"stages":[{"id":"0_prep","kind":"agent","seat":"build","access":"read_only","outputs":{"prep":"markdown"}},{"id":"1_implement_and_render","kind":"agent","seat":"build","access":"write","inputs":{"prep":"markdown"},"outputs":{"render_manifest":"json"}},{"id":"3_audio_judge","kind":"agent","seat":"build","access":"read_only","inputs":{"render_manifest":"json"}},{"id":"4_mechanical_gate","kind":"command","command_ref":"gate","access":"read_only"}],"edges":[{"from_node":"0_prep","from_output":"prep","to_node":"1_implement_and_render","to_input":"prep"},{"from_node":"1_implement_and_render","from_output":"render_manifest","to_node":"3_audio_judge","to_input":"render_manifest"},{"from_node":"3_audio_judge","to_node":"4_mechanical_gate"}],"exit":{"requires_nodes":["0_prep","1_implement_and_render","3_audio_judge","4_mechanical_gate"]}}`
		writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/audible-deliver@v1.json"), wf)
		runGit(t, f.root, "add", "config/tillr")
		runGit(t, f.root, "commit", "-qm", "audible-deliver workflow")

		l.cfg.Lanes = []string{"lane-1"}
		if err := l.stageLanes(ctx); err != nil {
			t.Fatal(err)
		}
		worktree := l.laneTarget("lane-1")
		trunkOld := runGit(t, f.root, "rev-parse", TrunkRef)
		oldBase := runGit(t, f.root, "commit-tree", trunkOld+"^{tree}", "-m", "old item base")
		writeForkFile(t, filepath.Join(l.laneDirPath("lane-1"), ItemBaseSHAFile), oldBase+"\n")
		if err := os.MkdirAll(filepath.Join(worktree, "tools/item-a"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(worktree, "tools/item-a/work.txt"), "work\n")
		runGit(t, worktree, "add", ".")
		runGit(t, worktree, "commit", "-qm", "off-trunk work")
		laneHead := runGit(t, worktree, "rev-parse", "HEAD")

		a5n4 := "run-item-a-a5-n4"
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET workflow='audible-deliver@v1' WHERE item_id='item-a'`); err != nil {
				return err
			}
			rows := []struct {
				node, runID, outcome string
			}{
				{"0_prep", "run-item-a-a5-n1", "passed"},
				{"4_mechanical_gate", a5n4, "running"},
			}
			if withWriteStage {
				rows = []struct {
					node, runID, outcome string
				}{
					{"0_prep", "run-item-a-a5-n1", "passed"},
					{"1_implement_and_render", "run-item-a-a5-n2", "passed"},
					{"3_audio_judge", "run-item-a-a5-n3", "passed"},
					{"4_mechanical_gate", a5n4, "running"},
				}
			}
			for _, row := range rows {
				if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',5,?,?,?)`, row.node, row.runID, row.outcome); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',5,'0_prep','run-item-a-a5-n1','prep','markdown','sha-p','prep.md')`); err != nil {
				return err
			}
			if withWriteStage {
				if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES('item-a',5,'1_implement_and_render','run-item-a-a5-n2','render_manifest','json','sha-m','manifest.json')`); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq) VALUES(?,?,?,?,?,?,?,?,?)`,
				a5n4, "item-a", "lane-1", "command", "exited", 1, 2, "[]", 1); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES('lane-1','leased','leased',?,NULL) ON CONFLICT(lane_id) DO UPDATE SET state='leased', retention_state='leased', run_id=excluded.run_id, leased_until=NULL`, a5n4)
			return err
		})
		snap := runGit(t, f.root, "commit-tree", laneHead+"^{tree}", "-p", laneHead, "-m", "snapshot")
		runGit(t, f.root, "update-ref", preservedPrefix+a5n4, snap)
		if err := l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: a5n4, LaneID: "lane-1", HeadSHA: laneHead}, ReasonStaleBase,
			"item_base_sha is on neither lane HEAD nor rewritten trunk; class: "+staleBaseNoCandidateClassKey); err != nil {
			t.Fatal(err)
		}
		newBase := runGit(t, f.root, "commit-tree", oldBase+"^{tree}", "-m", "rewritten trunk")
		trunkRef := runGit(t, f.root, "rev-parse", "--symbolic-full-name", TrunkRef)
		runGit(t, f.root, "update-ref", trunkRef, newBase, trunkOld)

		if err := l.restageHeldStaleBases(ctx); err != nil {
			t.Fatalf("restageHeldStaleBases: %v", err)
		}
		if staleBaseHeld(t, f) {
			t.Fatal("stale-base hold is still active after restageHeldStaleBases")
		}

		d := decisionFor(t, l, "item-a").decision
		if d.Action != ActionDispatch && d.Action != ActionRetry {
			t.Fatalf("decision after restage = %+v, want dispatch/retry", d)
		}
		if d.NodeIndex != 0 || len(d.ReusedNodes) > 0 || d.ReusedAttempt != 0 {
			t.Fatalf("decision after restage reused workflow state: NodeIndex=%d ReusedNodes=%v ReusedAttempt=%d, want (0, [], 0)",
				d.NodeIndex, d.ReusedNodes, d.ReusedAttempt)
		}
	}
	t.Run("prep-only", func(t *testing.T) { runCase(t, false) })
	t.Run("full-stages", func(t *testing.T) { runCase(t, true) })
}

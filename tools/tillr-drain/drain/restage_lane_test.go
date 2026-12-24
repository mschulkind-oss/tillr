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

			// One retry only: a repeat finds no active hold and changes nothing.
			before := s.snapshot(t)
			if _, err := s.l.RestageLane(ctx, actingRequest(s, s.laneHead)); err == nil || !strings.Contains(err.Error(), "no active") {
				t.Fatalf("repeat restage error = %v, want no-active-hold refusal", err)
			}
			if got := runGit(t, s.worktree, "rev-parse", "HEAD"); got != before.head {
				t.Fatalf("repeat restage moved HEAD")
			}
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

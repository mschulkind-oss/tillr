package drain

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// stageFailedCase is a claimed dispatch whose staging faults with stage-failed while its
// lane worktree is kept on disk.
type stageFailedCase struct {
	name     string
	lane     string
	stager   StageSpec
	decorate func(d *Decision)
}

// TestStageFailedHoldRetractsKeptLaneClaimFromPoolCap reproduces a claimed dispatch whose
// staging faults with stage-failed while its lane worktree is kept. The hold must retract
// the unlaunched claim in the same write, leave no runs row, keep the worktree on disk, and
// stop the failed claim counting against the ordinary, express, or desk pool caps.
func TestStageFailedHoldClosesExistingRunRecordAndReleasesPoolSlot(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	l := f.loop(t, &recordingSteps{}, stubStager{})
	const lane = "lane-1"
	const runID = "run-item-a-stage-failed"
	d := Decision{ItemID: "item-a", LaneID: lane, Action: ActionDispatch, Attempt: 1,
		RunRequest: &run.Request{ItemID: "item-a", LaneID: lane, RunID: runID, Backend: "fixture", WorkingDir: WorktreeDir}}
	at := time.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := run.LeaseLane(tx, lane, runID, nil, at); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq)
			VALUES(?,?,?,'fixture','running',?,0,'[]',1)`, runID, d.ItemID, lane, at.UnixMilli())
		return err
	})
	if err := appendJudgment(context.Background(), f.storePath, dispatchStartedKind, "run", runID, pendingWork{Decision: d}, at); err != nil {
		t.Fatal(err)
	}

	if err := l.holdStageFailed(context.Background(), d, "stage", errors.New("kept lane staging failed")); err != nil {
		t.Fatalf("holdStageFailed: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var state string
		var finished int64
		if err := r.QueryRow(`SELECT state, finished_at FROM runs WHERE run_id=?`, runID).Scan(&state, &finished); err != nil {
			return err
		}
		if !isTerminalRunState(state) || finished == 0 {
			t.Fatalf("failed run remains open: state=%q finished_at=%d", state, finished)
		}
		if laneState, leasedRun, _ := laneRow(t, f, lane); laneState == run.LaneStateLeased || leasedRun == runID {
			t.Fatalf("lane remains leased to failed run: state=%s run=%s", laneState, leasedRun)
		}
		works, err := readPending(r)
		if err != nil {
			return err
		}
		ordinary, expressPool, err := collectActiveAgentPools(r, at, works, nil, map[string]bool{"item-a": false})
		if err != nil {
			return err
		}
		if len(ordinary) != 0 || len(expressPool) != 0 {
			t.Fatalf("pool cap occupants after stage-failed: ordinary=%v express=%v", ordinary, expressPool)
		}
		return nil
	})
}

func TestStageFailedHoldRetractsKeptLaneClaimFromPoolCap(t *testing.T) {
	cases := []struct {
		name string
		lane string
		// stage fails at stage (ordinary/express) or at designer compaction (desk-*).
		desk bool
	}{
		{name: "ordinary lane stage fault", lane: "lane-1"},
		{name: "express lane stage fault", lane: "express-1"},
		{name: "desk compaction fault", lane: "desk-example", desk: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			itemID := "item-a"
			if tc.desk {
				// A comment item with no batch makes designer compaction fail (not defer).
				itemID = "item-comments-example-1"
			}
			f := newRefusalLoopFixture(t, itemID)
			var stager Stager = &unchangedFailingStager{err: errors.New("persistent staging fault")}
			if tc.desk {
				stager = stubStager{}
			}
			l := f.loop(t, &recordingSteps{}, stager)
			var report bytes.Buffer
			l.cfg.Report = &report
			lane := tc.lane
			ensureLaneDir(t, f, lane)
			base := strings.TrimSpace(runGit(t, l.laneTarget(lane), "rev-parse", "HEAD"))
			const runID = "run-item-a-kept"

			// The claim: the lane is leased to the run and the dispatch was started.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := run.LeaseLane(tx, lane, runID, nil, time.Now().UTC())
				return err
			})
			d := Decision{ItemID: itemID, LaneID: lane, Action: ActionDispatch, Attempt: 1,
				RunRequest: &run.Request{ItemID: itemID, LaneID: lane, RunID: runID, Backend: "fixture", WorkingDir: WorktreeDir}}
			if tc.desk {
				d.DeskDocument = "docs/design/example.md"
				d.DesignerSessionID = "c7fc65d5-0ebc-4a35-8581-641cf9747625"
				d.DesignerReason = "resumed-compacted"
				d.RunRequest.Command = []string{filepath.Join(f.root, "missing-adapter")}
			}
			if err := appendJudgment(context.Background(), f.storePath, dispatchStartedKind, "run", runID, pendingWork{Decision: d}, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			worktreeFile := filepath.Join(l.laneTarget(lane), "kept-work.txt")
			if err := os.WriteFile(worktreeFile, []byte("kept\n"), 0o644); err != nil {
				t.Fatal(err)
			}

			// Two identical staging failures: the second holds the item as stage-failed.
			for i := 0; i < 2; i++ {
				if _, err := l.stageDispatches(context.Background(), []Decision{d}, base, &LoopResult{}); err != nil {
					t.Fatalf("stageDispatches pass %d: %v", i+1, err)
				}
			}

			s, err := store.Open(context.Background(), f.storePath, false)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				faults, err := ReadItemFaults(r)
				if err != nil {
					return err
				}
				if got := faults[itemID]; got.Reason != ReasonStageFailed || got.RunID != runID {
					t.Fatalf("%s fault = %+v, want stage-failed on %s", itemID, got, runID)
				}
				var runRows int
				if err := r.QueryRow(`SELECT COUNT(*) FROM runs WHERE run_id=?`, runID).Scan(&runRows); err != nil {
					return err
				}
				if runRows != 0 {
					t.Fatalf("runs rows for %s = %d, want none (unlaunched claim is not an attempt)", runID, runRows)
				}
				var dispatchRows int
				if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches WHERE run_id=?`, runID).Scan(&dispatchRows); err != nil {
					return err
				}
				if dispatchRows != 0 {
					t.Fatalf("dispatch rows for %s = %d, want none", runID, dispatchRows)
				}
				var runningNodes int
				if err := r.QueryRow(`SELECT COUNT(*) FROM node_runs WHERE run_id=? AND outcome='running'`, runID).Scan(&runningNodes); err != nil {
					return err
				}
				if runningNodes != 0 {
					t.Fatalf("running node_runs for %s = %d, want none", runID, runningNodes)
				}
				if state, leasedRun, _ := laneRow(t, f, lane); state == run.LaneStateLeased || leasedRun == runID {
					t.Fatalf("lane %s = (%s, %s), want released from %s", lane, state, leasedRun, runID)
				}
				works, err := readPending(r)
				if err != nil {
					return err
				}
				express := map[string]bool{itemID: tc.lane == "express-1"}
				ordinary, expressPool, err := collectActiveAgentPools(r, time.Now().UTC(), works, nil, express)
				if err != nil {
					return err
				}
				if len(ordinary) != 0 || len(expressPool) != 0 {
					t.Fatalf("pool cap occupants = ordinary %v express %v, want none after stage-failed hold", ordinary, expressPool)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(worktreeFile); err != nil || string(got) != "kept\n" {
				t.Fatalf("kept worktree file = (%q, %v), want preserved", got, err)
			}

			// The cancel that follows a hold is safe to repeat.
			if err := l.cancelStagingIfNotReplaced(context.Background(), d); err != nil {
				t.Fatalf("cancelStagingIfNotReplaced after hold: %v", err)
			}
		})
	}
}

// ensureLaneDir gives a lane name its own directory on disk. Express and desk lanes are
// symlinks to a fixture lane worktree, so the kept worktree is the one the test writes.
func ensureLaneDir(t *testing.T, f refusalLoopFixture, lane string) {
	t.Helper()
	if lane == "lane-1" {
		return
	}
	if err := os.Symlink(filepath.Join(f.laneRoot, "lane-1"), filepath.Join(f.laneRoot, lane)); err != nil {
		t.Fatal(err)
	}
}

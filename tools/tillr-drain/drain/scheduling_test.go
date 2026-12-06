package drain

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type schedulingSteps struct {
	recordingSteps
	t           *testing.T
	fixture     refusalLoopFixture
	wall        bool
	blockedOnce sync.Once
	blocked     chan struct{}
	releaseOnce sync.Once
	release     chan struct{}
	thirdOnce   sync.Once
	third       chan struct{}
}

func (s *schedulingSteps) signalBlocked() { s.blockedOnce.Do(func() { close(s.blocked) }) }
func (s *schedulingSteps) signalRelease() { s.releaseOnce.Do(func() { close(s.release) }) }
func (s *schedulingSteps) signalThird()   { s.thirdOnce.Do(func() { close(s.third) }) }

func (s *schedulingSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.ItemID == "item-a" && req.Resume {
		s.signalBlocked()
		select {
		case <-s.release:
		case <-ctx.Done():
			return run.Record{}, "", ctx.Err()
		}
	}
	if req.ItemID == "item-c" {
		s.signalThird()
	}
	path := filepath.Join(s.fixture.laneRoot, req.LaneID, WorktreeDir)
	writeForkFile(s.t, filepath.Join(path, "candidate.txt"), req.RunID+"\n")
	runGit(s.t, path, "add", "candidate.txt")
	runGit(s.t, path, "commit", "-qm", "candidate")
	reportPath := filepath.Join(s.fixture.laneRoot, req.LaneID, req.RunID+"-report.md")
	writeForkFile(s.t, reportPath, "RESULT: done\n")
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, Resumed: req.Resume, ExitCode: countPtr(0), EndCause: run.EndNormalExit, StartedAt: time.Now().UTC().Format(time.RFC3339), FinishedAt: time.Now().UTC().Format(time.RFC3339), ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	st, err := store.Open(ctx, s.fixture.storePath, true)
	if err != nil {
		return rec, "", err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, "RESULT: done\n", err
}

func (s *schedulingSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	st, err := store.Open(ctx, s.fixture.storePath, true)
	if err != nil {
		return LandOutcome{}, err
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, StateLanded, c.ItemID)
		return err
	}); err != nil {
		return LandOutcome{}, err
	}
	return LandOutcome{Result: LandLanded, TrunkAfter: c.HeadSHA}, nil
}

func (s *schedulingSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if c.ItemID == "item-a" && !s.wall {
		s.signalBlocked()
		select {
		case <-s.release:
		case <-ctx.Done():
			return GateOutcome{}, ctx.Err()
		}
	}
	return GateOutcome{Outcome: GatePassed}, nil
}

func TestABlockedContinuationOrGateDoesNotHoldASiblingsNextItem(t *testing.T) {
	for _, wall := range []bool{true, false} {
		name := "gate"
		if wall {
			name = "continuation"
		}
		t.Run(name, func(t *testing.T) {
			f, l := passFixture(t, "item-a", "item-b", "item-c")
			l.cfg.Stage = &itemContentStager{root: f.root, laneRoot: f.laneRoot}
			steps := &schedulingSteps{t: t, fixture: f, wall: wall, blocked: make(chan struct{}), release: make(chan struct{}), third: make(chan struct{})}
			l.cfg.Steps = steps
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]'`)
				return err
			})
			plans := mustPlan(t, l)
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			for i := 0; i < 2; i++ {
				d := plans[i].decision
				ok, _, err := l.applyPlan(context.Background(), plans[i], base, l.cfg.Now())
				if err != nil || !ok {
					t.Fatalf("dispatch %v / %v", ok, err)
				}
				dir := l.laneDirPath(d.LaneID)
				seedRunRecordFiles(t, f.root, dir, d.RunRequest.RunID, "11111111-1111-4111-8111-111111111111", base)
				writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
				writeForkFile(t, filepath.Join(dir, ItemFenceFile), "candidate.txt\n")
				writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
				state := run.StateExited
				exit := 0
				if i == 0 && wall {
					state = run.StateTimedOut
					exit = 124
					writeForkFile(t, filepath.Join(dir, BriefFile), "the run's brief\n")
					writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
				} else {
					path := l.lanePath(d.LaneID)
					writeForkFile(t, filepath.Join(path, "candidate.txt"), "candidate\n")
					runGit(t, path, "add", "candidate.txt")
					runGit(t, path, "commit", "-qm", "candidate")
				}
				exitCode := countPtr(exit)
				endCause := run.EndNormalExit
				var refs []run.ArtifactRef
				if state == run.StateTimedOut {
					exitCode = nil
					endCause = ""
				} else {
					reportPath := filepath.Join(dir, d.RunRequest.RunID+"-report.md")
					writeForkFile(t, reportPath, "RESULT: done\n")
					refs = []run.ArtifactRef{{Kind: "report", Ref: reportPath}}
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return applyTerminal(tx, run.Record{RunID: d.RunRequest.RunID, ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", State: state, ExitCode: exitCode, EndCause: endCause, StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339), ArtifactRefs: refs})
				})
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan laneOutcome, 1)
			go func() { result, err := l.Run(ctx); ended <- laneOutcome{stop: result.Stop, err: err} }()
			select {
			case <-steps.blocked:
			case <-time.After(hangGuard):
				cancel()
				steps.signalRelease()
				<-ended
				t.Fatal("examination did not block")
			}
			thirdDispatched := false
			select {
			case <-steps.third:
				thirdDispatched = true
			case <-time.After(hangGuard):
			}
			steps.signalRelease()
			select {
			case outcome := <-ended:
				if outcome.err != nil || outcome.stop != StopQueueDrained {
					t.Fatalf("loop %s / %v", outcome.stop, outcome.err)
				}
			case <-time.After(hangGuard):
				cancel()
				<-ended
				t.Fatal("loop did not finish")
			}
			if !thirdDispatched {
				t.Fatal("sibling did not receive third item before blocked examination was released")
			}
		})
	}
}

func TestLaneReleasedHeldCandidateDoesNotConsumeFreeLane(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	plans := mustPlan(t, l)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	dB := plans[0].decision
	if ok, _, err := l.applyPlan(context.Background(), plans[0], base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch item-a: %v / %v", ok, err)
	}
	dir := l.laneDirPath(dB.LaneID)
	writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	path := l.lanePath(dB.LaneID)
	writeForkFile(t, filepath.Join(path, "candidate.txt"), "candidate\n")
	runGit(t, path, "add", "candidate.txt")
	runGit(t, path, "commit", "-qm", "candidate")
	head := runGit(t, path, "rev-parse", "HEAD")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET judge_mode = 'agent' WHERE item_id = ?`, dB.ItemID); err != nil {
			return err
		}
		if err := applyTerminal(tx, run.Record{
			RunID: dB.RunRequest.RunID, ItemID: dB.ItemID, LaneID: dB.LaneID, Backend: "fixture",
			State: run.StateExited, ExitCode: countPtr(0),
			StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		}); err != nil {
			return err
		}
		if err := appendEffect(tx, candidateReadyKind, dB.RunRequest.RunID, Candidate{
			ItemID: dB.ItemID, LaneID: dB.LaneID, RunID: dB.RunRequest.RunID,
			Worktree: path, BaseSHA: base, HeadSHA: head,
		}, l.cfg.Now()); err != nil {
			return err
		}
		return applyTerminal(tx, run.Record{
			RunID: judgeRunID(dB.RunRequest.RunID), ItemID: dB.ItemID, LaneID: dB.LaneID, Backend: "fixture",
			State:     run.StatePaused,
			StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{},
		})
	})
	// Occupy lane-1 with item-b and take lane-1 out of rotation so item-a has
	// laneOut=true, LaneBusyByOther=true, and pausedBlocked=true while lane-2 is free.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := run.ClaimLease(context.Background(), tx, run.Request{RunID: "run-item-b-a1", ItemID: "item-b", Backend: "fixture"}, "lane-1", l.cfg.Now())
		return err
	})
	l.cfg.Lanes = []string{"lane-2", "lane-3"}

	plans = mustPlan(t, l)
	byItem := map[string]Decision{}
	for _, p := range plans {
		byItem[p.decision.ItemID] = p.decision
	}
	if d := byItem["item-a"]; d.Action != ActionHold || d.Reason != ReasonNoLane {
		t.Fatalf("item-a = %+v, want ActionHold/%s", d, ReasonNoLane)
	}
	if d := byItem["item-b"]; d.Action != ActionDispatch || d.LaneID != "lane-2" {
		t.Fatalf("item-b = %+v, want ActionDispatch on lane-2", d)
	}
	if d := byItem["item-c"]; d.Action != ActionDispatch || d.LaneID != "lane-3" {
		t.Fatalf("item-c = %+v, want ActionDispatch on lane-3", d)
	}
}

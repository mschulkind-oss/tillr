package drain

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// captureStager records what conflictFix asked to stage and then refuses, so a test reads
// the staged base and the lane without launching an adapter.
type captureStager struct{ specs []StageSpec }

func (s *captureStager) Stage(_ context.Context, spec StageSpec) error {
	s.specs = append(s.specs, spec)
	return errors.New("capture stager: stop after recording the spec")
}

// conflictBaseFixture holds a worker's committed change to one file, and the trunk moved by
// another commit to the same file (conflicting) or to a different one (not conflicting).
func conflictBaseFixture(t *testing.T, conflicting bool) (*Loop, Candidate, string, *captureStager) {
	t.Helper()
	f, l := designSeatFixture(t)
	declareWorkerResumeFixture(t, l)
	l.cfg.Lanes = []string{"lane-1"}
	p := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := p.decision.LaneID
	dir := l.laneDirPath(lane)
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), base+"\n")
	if err := os.MkdirAll(RunDir(f.root, p.decision.RunRequest.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(RunDir(f.root, p.decision.RunRequest.RunID), SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
	writeForkFile(t, filepath.Join(dir, FenceFile), "shared.txt\n")
	target := l.laneTarget(lane)
	writeForkFile(t, filepath.Join(target, "shared.txt"), "the worker's line\n")
	runGit(t, target, "add", "shared.txt")
	runGit(t, target, "commit", "-qm", "worker change")
	head := runGit(t, target, "rev-parse", "HEAD")
	// The trunk moves under the worker, in the repository the lander merges in.
	trunkFile := "other.txt"
	if conflicting {
		trunkFile = "shared.txt"
	}
	writeForkFile(t, filepath.Join(f.root, trunkFile), "the trunk's line\n")
	runGit(t, f.root, "add", trunkFile)
	runGit(t, f.root, "commit", "-qm", "trunk moved")
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	c := Candidate{ItemID: "item-a", LaneID: lane, RunID: p.decision.RunRequest.RunID, Worktree: target, BaseSHA: base, HeadSHA: head, Request: p.decision.RunRequest}
	var err error
	if c.WorkerSession, err = l.captureWorkerSession(context.Background(), c); err != nil || c.WorkerSession == nil {
		t.Fatalf("snapshot: %+v %v", c.WorkerSession, err)
	}
	stager := &captureStager{}
	l.cfg.Stage = stager
	return l, c, base, stager
}

// mergeTreeOut is the lander's merge, whose conflict exit status is part of the answer.
func TestConflictFixHoldsWhenLaneCannotRecordLatestBase(t *testing.T) {
	l, candidate, _, _ := conflictBaseFixture(t, true)
	baseFile := filepath.Join(l.laneDirPath(candidate.LaneID), BaseSHAFile)
	if err := os.Remove(baseFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(baseFile, 0o755); err != nil {
		t.Fatal(err)
	}

	_, _, err := l.conflictFix(context.Background(), candidate, LandOutcome{
		Result:        LandSquashConflict,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in shared.txt"},
	}, &LoopResult{}, &PassTiming{})
	if !errors.Is(err, errItemFaultHeld) {
		t.Fatalf("conflictFix error = %v, want held item fault", err)
	}
	if got := runGit(t, candidate.Worktree, "rev-parse", "HEAD"); got != runGit(t, l.cfg.Root, "rev-parse", TrunkRef) {
		t.Fatalf("failed base write left lane at %s instead of trunk", got)
	}

	s, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, ok := faults[candidate.ItemID]
		if !ok || fault.Reason != ReasonSettleFailed || !strings.Contains(fault.Detail, BaseSHAFile) {
			return errors.New("missing settle-failed detail for " + BaseSHAFile)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func mergeTreeOut(root, base, trunk, head string) string {
	out, _ := exec.Command("git", "-C", root, "merge-tree", "--write-tree", "--merge-base="+base, trunk, head).CombinedOutput()
	return string(out)
}

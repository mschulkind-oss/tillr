package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

// An idle candidate with no examination claim and no lanes examining is picked up by the
// gate scheduler. A candidate still carrying a recorded examination claim with no examiner
// running is skipped by it, which is why such a candidate sat in candidate/judge forever;
// the why view now names that hold instead of "waiting for gate".
func TestIdleCandidateGatePickupRequiresNoExaminationClaim(t *testing.T) {
	f, l := passFixture(t, "item-a")
	steps := &countingJudgeSteps{storePath: f.storePath}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	stageFinishedCandidateOnLane(t, f, l, "item-a", "lane-1")

	var result LoopResult
	l.mu.Lock()
	l.gateLand.Gate.Active = true
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.gateLand.Gate.Active = false
		l.mu.Unlock()
	}()
	stop, err := l.pass(context.Background(), &result)
	if err != nil || stop != "" {
		t.Fatalf("pass: stop=%q err=%v", stop, err)
	}
	drainOwned(t, l, &result)

	candidates, err := l.findGateableCandidates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].ItemID != "item-a" {
		t.Fatalf("unclaimed idle candidate: gateable = %+v, want item-a picked up", candidates)
	}

	runID := candidates[0].RunID
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, runhistory.ExaminationClaimedKind, runID, LoopOwner{}, l.cfg.Now().UTC())
	})
	candidates, err = l.findGateableCandidates(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("candidate with examination claim and no examiner running: gateable = %+v, want none (explicit hold)", candidates)
	}
	l.scanAndGate(context.Background(), &result)
	l.examinations.Wait()
	if steps.gates.Load() != 0 {
		t.Fatalf("gate ran %d time(s) for a candidate holding an examination claim", steps.gates.Load())
	}
}

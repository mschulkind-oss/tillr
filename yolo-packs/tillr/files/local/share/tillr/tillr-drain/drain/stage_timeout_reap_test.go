package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type blockingStager struct {
	started chan struct{}
}

func (s *blockingStager) Stage(ctx context.Context, _ StageSpec) error {
	if s.started != nil {
		select {
		case <-s.started:
		default:
			close(s.started)
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func readStagePipeline(t *testing.T, root, runID string) []pipelineObservation {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(RunDir(root, runID), "pipeline.jsonl"))
	if err != nil {
		t.Fatalf("read pipeline.jsonl for %s: %v", runID, err)
	}
	var out []pipelineObservation
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var obs pipelineObservation
		if err := json.Unmarshal(line, &obs); err != nil {
			t.Fatalf("unmarshal pipeline.jsonl line %q: %v", string(line), err)
		}
		out = append(out, obs)
	}
	return out
}

func TestStageTimeoutBoundsWedgedStageAndReleasesLane(t *testing.T) {
	f, l := passFixture(t, "item-a")
	stager := &blockingStager{started: make(chan struct{})}
	l.cfg.Stage = stager
	l.cfg.StageTimeout = 100 * time.Millisecond

	p := mustPlan(t, l)[0]
	if p.decision.Action != ActionDispatch || p.decision.RunRequest == nil {
		t.Fatalf("initial plan = %+v, want ActionDispatch", p.decision)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok || work == nil {
		t.Fatalf("applyPlan: ok=%v work=%v err=%v", ok, work, err)
	}

	result := &LoopResult{}
	start := time.Now()
	ready, cancelled, err := l.stageAssignedRun(context.Background(), work.Decision, work.BaseSHA, l.cfg.Now().UTC(), result)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("stageAssignedRun returned error %v, want clean timeout retraction", err)
	}
	if ready != nil || !cancelled {
		t.Fatalf("stageAssignedRun = (ready=%v, cancelled=%v), want (nil, true)", ready, cancelled)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("stageAssignedRun took %s, expected bounded ~%s timeout", elapsed, l.cfg.StageTimeout)
	}
	if result.InfraFailures != 1 {
		t.Fatalf("result.InfraFailures = %d, want 1", result.InfraFailures)
	}

	// pipeline.jsonl must record both start and finished_at_ms + structured timed_out outcome.
	lines := readStagePipeline(t, f.root, p.decision.RunRequest.RunID)
	if len(lines) != 2 {
		t.Fatalf("pipeline.jsonl lines = %d (%+v), want 2", len(lines), lines)
	}
	if lines[0].Step != "stage" || lines[0].FinishedAtMS != nil {
		t.Fatalf("pipeline.jsonl start = %+v, want open stage", lines[0])
	}
	if lines[1].Step != "stage" || lines[1].FinishedAtMS == nil || lines[1].Outcome != "timed_out" || !strings.Contains(lines[1].Error, "stage timed out") {
		t.Fatalf("pipeline.jsonl finish = %+v, want timed_out with stage timeout error", lines[1])
	}

	// Lane must be released and item-a must remain in-queue for retry.
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var laneState string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id = ?`, p.decision.LaneID).Scan(&laneState); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle {
			t.Errorf("lane %s state = %q, want %q", p.decision.LaneID, laneState, run.LaneStateIdle)
		}
		var itemState string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&itemState); err != nil {
			return err
		}
		if itemState != "in-queue" {
			t.Errorf("item-a state = %q, want in-queue", itemState)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify store: %v", err)
	}

	next := mustPlan(t, l)
	if len(next) == 0 || next[0].decision.Action != ActionDispatch || next[0].decision.LaneID != p.decision.LaneID {
		t.Fatalf("after stage timeout, next plan = %+v, want ActionDispatch on freed %s", next, p.decision.LaneID)
	}
}

func TestReapDeadAndExpiredReapsWedgedStageRunWithNoLivePID(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.StageTimeout = 5 * time.Minute

	p := mustPlan(t, l)[0]
	if p.decision.Action != ActionDispatch || p.decision.RunRequest == nil {
		t.Fatalf("initial plan = %+v, want ActionDispatch", p.decision)
	}
	runID := p.decision.RunRequest.RunID
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok || work == nil {
		t.Fatalf("applyPlan: ok=%v work=%v err=%v", ok, work, err)
	}

	// Simulate the TILLR-133 state: unbounded lease (leased_until IS NULL),
	// open step=stage in pipeline.jsonl, no runs row, and no live tillr-run PID.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE lanes SET leased_until = NULL WHERE lane_id = ?`, p.decision.LaneID)
		return err
	})
	obs, err := pipelineStart(f.root, runID, "stage")
	if err != nil {
		t.Fatalf("pipelineStart: %v", err)
	}

	// Warm the GC projection once; the later time-only expiry must still run without a new event.
	if err := l.protectAttemptScratchRuns(context.Background(), map[string]bool{}); err != nil {
		t.Fatalf("warm GC obstacle projection: %v", err)
	}

	// Before StageTimeout elapses, periodic reap must NOT evict the active stage.
	beforeTimeout := time.UnixMilli(obs.StartedAtMS).UTC().Add(time.Minute)
	reaped, err := l.reapDeadAndExpired(context.Background(), beforeTimeout, nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired before timeout: %v", err)
	}
	if reaped {
		t.Fatal("reapDeadAndExpired prematurely reaped step=stage before StageTimeout")
	}

	// A second unchanged GC projection read is independent of time-based reaping.
	if err := l.protectAttemptScratchRuns(context.Background(), map[string]bool{}); err != nil {
		t.Fatalf("repeat GC obstacle projection: %v", err)
	}

	// Past StageTimeout, periodic reap must reap the wedged stage cleanly.
	afterTimeout := time.UnixMilli(obs.StartedAtMS).UTC().Add(l.cfg.StageTimeout + time.Second)
	reaped, err = l.reapDeadAndExpired(context.Background(), afterTimeout, nil)
	if err != nil {
		t.Fatalf("reapDeadAndExpired after timeout: %v", err)
	}
	if !reaped {
		t.Fatal("reapDeadAndExpired did not reap wedged step=stage run past StageTimeout")
	}

	// Verify pipeline.jsonl was closed with finished_at_ms, outcome="timed_out", and error.
	lines := readStagePipeline(t, f.root, runID)
	if len(lines) != 2 {
		t.Fatalf("pipeline.jsonl lines = %d (%+v), want 2", len(lines), lines)
	}
	if lines[1].Step != "stage" || lines[1].FinishedAtMS == nil || lines[1].Outcome != "timed_out" || !strings.Contains(lines[1].Error, "wedged in step=stage") {
		t.Fatalf("pipeline.jsonl finish = %+v, want timed_out with wedged error", lines[1])
	}

	// Verify lane was released and item-a returned to in-queue / dispatchable.
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var laneState string
		if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id = ?`, p.decision.LaneID).Scan(&laneState); err != nil {
			return err
		}
		if laneState != run.LaneStateIdle {
			t.Errorf("lane %s state = %q, want %q", p.decision.LaneID, laneState, run.LaneStateIdle)
		}
		var itemState string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&itemState); err != nil {
			return err
		}
		if itemState != "in-queue" {
			t.Errorf("item-a state = %q, want in-queue", itemState)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify store: %v", err)
	}

	next := mustPlan(t, l)
	if len(next) == 0 || next[0].decision.Action != ActionDispatch || next[0].decision.LaneID != p.decision.LaneID {
		t.Fatalf("after reaping wedged stage, next plan = %+v, want ActionDispatch on freed %s", next, p.decision.LaneID)
	}
}

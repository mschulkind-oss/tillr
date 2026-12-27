package drain

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// noVerdictSteps answers "error" -- the gate ran and reached no verdict -- for item-a's
// first `errors` gates, then passes. It records every candidate it was asked to gate.
type noVerdictSteps struct {
	recordingSteps
	errors int
	mu     sync.Mutex
	gated  []Candidate
}

func (s *noVerdictSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gated = append(s.gated, c)
	answer := GatePassed
	if c.ItemID == "item-a" && s.errors > 0 {
		s.errors--
		answer = GateErrored
	}
	s.mu.Unlock()
	return GateOutcome{Outcome: answer}, nil
}

func (s *noVerdictSteps) gatesOf(itemID string) []Candidate {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Candidate
	for _, c := range s.gated {
		if c.ItemID == itemID {
			out = append(out, c)
		}
	}
	return out
}

type landingNoVerdictSteps struct {
	*noVerdictSteps
	storePath string
}

func (s *landingNoVerdictSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	st, err := store.Open(ctx, s.storePath, true)
	if err != nil {
		return LandOutcome{}, err
	}
	defer st.Close()
	// A successful landing port leaves a receipt; otherwise recovery correctly
	// sees a finished run with no durable outcome after the candidate is released.
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, c.ItemID, c.RunID, c.HeadSHA, 1)
	}); err != nil {
		return LandOutcome{}, err
	}
	return LandOutcome{Result: LandLanded}, nil
}

// A gate that answers "error" reached no verdict, so nothing about the candidate was
// judged. The loop gives the same binding one automatic retry -- same commit, same lane --
// with no operator, no retry authorization and no count. A second inconclusive answer
// leaves the candidate held as gate-no-verdict rather than re-gating it forever.
func TestGateNoVerdictRegatesTheSameCandidate(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	steps := &noVerdictSteps{errors: 1}
	l.cfg.Steps = &landingNoVerdictSteps{noVerdictSteps: steps, storePath: f.storePath}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt"]'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	for _, p := range mustPlan(t, l) {
		d := p.decision
		ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("dispatch %v/%v", ok, err)
		}
		path := l.lanePath(d.LaneID)
		writeForkFile(t, filepath.Join(path, "candidate.txt"), d.ItemID+"\n")
		runGit(t, path, "add", "candidate.txt")
		runGit(t, path, "commit", "-qm", "candidate")
		head := runGit(t, path, "rev-parse", "HEAD")
		writeForkFile(t, filepath.Join(l.laneDirPath(d.LaneID), FenceFile), "candidate.txt\n")
		seedRunRecordFiles(t, f.root, l.laneDirPath(d.LaneID), d.RunRequest.RunID, "", base)
		c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID, Worktree: path, BaseSHA: base, HeadSHA: head}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			rec := run.Record{RunID: c.RunID, ItemID: c.ItemID, LaneID: c.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), FinishedAt: l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), ArtifactRefs: []run.ArtifactRef{}}
			if err := applyTerminal(tx, rec); err != nil {
				return err
			}
			return appendEffect(tx, candidateReadyKind, c.RunID, c, l.cfg.Now())
		})
	}
	result, err := l.Run(context.Background())
	if err != nil || result.Stop != StopQueueDrained || result.Landed != 2 {
		t.Fatalf("a no-verdict gate did not end in a landing on its own: %+v / %v", result, err)
	}
	gates := steps.gatesOf("item-a")
	if len(gates) != 2 {
		t.Fatalf("item-a was gated %d times, want one no-verdict answer and one judging retry", len(gates))
	}
	for _, c := range gates[1:] {
		if c.RunID != gates[0].RunID || c.LaneID != gates[0].LaneID || c.Worktree != gates[0].Worktree {
			t.Fatalf("re-gate moved the candidate: first %+v, again %+v", gates[0], c)
		}
	}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults["item-a"]; held {
			t.Errorf("a no-verdict gate held the item for an operator: %+v", fault)
		}
		var waits, retries int
		if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id='item-a' AND action=? AND reason=?`, ActionHold, ReasonGateNoVerdict).Scan(&waits); err != nil {
			return err
		}
		if waits == 0 {
			t.Errorf("no %s hold was recorded while the re-gate was pending", ReasonGateNoVerdict)
		}
		if err := r.QueryRow(`SELECT count(*) FROM retries`).Scan(&retries); err != nil {
			return err
		}
		if retries != 0 {
			t.Errorf("a re-gate needed %d retry authorization(s)", retries)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGateNoVerdictExhaustionLetsAnotherItemDispatch(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &noVerdictSteps{errors: 100}
	l.cfg.Steps = steps
	candidate := prepareReadyCandidate(t, f, l, "item-a")
	writeForkFile(t, filepath.Join(l.laneDirPath(candidate.LaneID), ItemFenceFile), "candidate.txt\n")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := l.Run(ctx)
		done <- err
	}()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !steps.ran("item-b") {
		select {
		case err := <-done:
			t.Fatalf("loop stopped before item-b dispatched: %v", err)
		case <-deadline.C:
			cancel()
			<-done
			t.Fatal("exhausted gate-no-verdict candidate kept the only lane from item-b")
		case <-ticker.C:
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := len(steps.gatesOf("item-a")); got != gateNoVerdictAttemptLimit {
		t.Fatalf("item-a gates = %d, want %d", got, gateNoVerdictAttemptLimit)
	}

	plans := mustPlan(t, l)
	for _, p := range plans {
		if p.decision.ItemID == "item-a" {
			if p.decision.Action != ActionHold || p.decision.Reason != ReasonGateNoVerdict {
				t.Fatalf("item-a plan = %+v, want %s hold", p.decision, ReasonGateNoVerdict)
			}
			return
		}
	}
	t.Fatal("planner omitted the exhausted item-a candidate")
}

func TestGateNoVerdictRetryBoundaryResetsOnCandidateCarry(t *testing.T) {
	f, l := passFixture(t, "item-a")
	candidate := prepareReadyCandidate(t, f, l, "item-a")
	candidate.Request = &run.Request{RunID: candidate.RunID, ItemID: candidate.ItemID, LaneID: candidate.LaneID}
	if err := l.holdGateNoVerdict(context.Background(), candidate); !errors.Is(err, errGateNoVerdict) {
		t.Fatalf("holdGateNoVerdict = %v, want %v", err, errGateNoVerdict)
	}
	prior, err := l.hasPriorGateNoVerdict(context.Background(), candidate)
	if err != nil || !prior {
		t.Fatalf("prior no-verdict = %v, %v; want true", prior, err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidatePreparedKind, candidate.RunID, candidate, l.cfg.Now().Add(time.Second))
	})
	prior, err = l.hasPriorGateNoVerdict(context.Background(), candidate)
	if err != nil || !prior {
		t.Fatalf("same-binding preparation erased no-verdict history: prior=%v err=%v", prior, err)
	}
	if err := l.holdGateNoVerdict(context.Background(), candidate); !errors.Is(err, errGateNoVerdict) {
		t.Fatalf("second holdGateNoVerdict = %v, want %v", err, errGateNoVerdict)
	}
	exhausted, err := l.gateNoVerdictExhausted(context.Background(), &candidate)
	if err != nil || !exhausted {
		t.Fatalf("same candidate binding exhausted=%v err=%v, want true", exhausted, err)
	}

	carried := candidate
	carried.BaseSHA = "rewritten-base"
	carried.HeadSHA = "rewritten-head"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffect(tx, candidateCarriedKind, candidate.RunID, carried, l.cfg.Now().Add(time.Second))
	})
	prior, err = l.hasPriorGateNoVerdict(context.Background(), carried)
	if err != nil {
		t.Fatal(err)
	}
	if prior {
		t.Fatal("pre-rewrite gate-no-verdict consumed the carried binding's retry")
	}
	exhausted, err = l.gateNoVerdictExhausted(context.Background(), &carried)
	if err != nil || exhausted {
		t.Fatalf("changed candidate binding exhausted=%v err=%v, want fresh attempts", exhausted, err)
	}
}

func TestGateNoVerdictStopsAfterOneRetry(t *testing.T) {
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = ''`)
		return err
	})
	candidate := prepareReadyCandidate(t, f, l, "item-a")
	steps := &noVerdictSteps{errors: 100}
	l.cfg.Steps = steps

	for i := 0; i < 2; i++ {
		if _, err := l.Run(context.Background()); err != nil {
			t.Fatalf("run %d: %v", i+1, err)
		}
	}
	gates := steps.gatesOf("item-a")
	if len(gates) != 2 {
		t.Fatalf("same candidate binding was gated %d times, want exactly one initial gate and one retry", len(gates))
	}
	for _, got := range gates {
		if got.BaseSHA != candidate.BaseSHA || got.HeadSHA != candidate.HeadSHA {
			t.Errorf("gate binding = %s..%s, want %s..%s", got.BaseSHA, got.HeadSHA, candidate.BaseSHA, candidate.HeadSHA)
		}
	}
	var heldEpoch int64
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT lease_epoch FROM lanes WHERE lane_id=?`, candidate.LaneID).Scan(&heldEpoch)
	})
	for i := 0; i < 3; i++ {
		if _, err := l.Run(context.Background()); err != nil {
			t.Fatalf("stable held pass %d: %v", i+1, err)
		}
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var got int64
		if err := r.QueryRow(`SELECT lease_epoch FROM lanes WHERE lane_id=?`, candidate.LaneID).Scan(&got); err != nil {
			return err
		}
		if got != heldEpoch {
			t.Errorf("held gate-no-verdict lane epoch advanced from %d to %d across stable passes (gate attempts now %d)", heldEpoch, got, len(steps.gatesOf("item-a")))
		}
		return nil
	})

	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, held := faults["item-a"]; held {
			t.Errorf("repeat no-verdict created an operator fault instead of a loop hold: %+v", fault)
		}
		var outcomes int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload, '$.base_sha')=? AND json_extract(payload, '$.head_sha')=?`, gateNoVerdictKind, candidate.RunID, candidate.BaseSHA, candidate.HeadSHA).Scan(&outcomes); err != nil {
			return err
		}
		if outcomes != gateNoVerdictAttemptLimit {
			t.Errorf("gate-no-verdict outcomes = %d, want %d", outcomes, gateNoVerdictAttemptLimit)
		}
		return nil
	})
}

// While the one re-gate is pending, the hold names the loop as its mover, never a person.
func TestGateNoVerdictHoldNamesTheLoop(t *testing.T) {
	t.Parallel()
	rule := holdrules.For(ReasonGateNoVerdict)
	if rule.Class != "waits on the loop" || rule.Where != "gate" {
		t.Fatalf("%s is shown as %+v, want the loop's own wait at the gate", ReasonGateNoVerdict, rule)
	}
}

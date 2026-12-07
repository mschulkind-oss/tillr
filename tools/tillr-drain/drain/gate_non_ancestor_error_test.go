package drain

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr/store"
)

type nonAncestorErrorSteps struct {
	recordingSteps
	mu    sync.Mutex
	gated int
}

func (s *nonAncestorErrorSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gated++
	detail := gateNonAncestorDetail(
		c.BaseSHA,
		c.HeadSHA,
		"tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: exit status 1",
		"",
	)
	return GateOutcome{
		Outcome:           GateErrored,
		ErrorDetail:       detail,
		PreconditionError: true,
	}, nil
}

func TestProcessStepsGateClassifiesNonAncestorRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := prepareReadyCandidate(t, f, l, "item-a")
	steps := &ProcessSteps{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Now:      l.cfg.Now,
		GateProgram: executable(t,
			`echo "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: exit status 1" >&2; exit 4`),
	}
	got, err := steps.Gate(context.Background(), c)
	if err != nil {
		t.Fatalf("Gate error: %v", err)
	}
	if got.Outcome != GateErrored || !got.PreconditionError || got.StartError {
		t.Fatalf("got = %+v, want Outcome=GateErrored PreconditionError=true StartError=false", got)
	}
	if !isGateNonAncestorDetail(got.ErrorDetail) {
		t.Fatalf("ErrorDetail = %q, want IsGateNonAncestorDetail", got.ErrorDetail)
	}
	for _, want := range []string{c.BaseSHA, c.HeadSHA, "--base must resolve to an ancestor of --head", "restage", "tillr drain retry"} {
		if !strings.Contains(got.ErrorDetail, want) {
			t.Errorf("ErrorDetail %q missing %q", got.ErrorDetail, want)
		}
	}

	steps.GateProgram = executable(t,
		`echo "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head" >&2; echo "killed by a signal: terminated" >&2; exit 4`)
	got, err = steps.Gate(context.Background(), c)
	if err != nil {
		t.Fatalf("Gate signal error: %v", err)
	}
	if got.Outcome != GateErrored || got.PreconditionError || got.ErrorDetail != "" {
		t.Fatalf("signal kill answered %+v, want ordinary gate-no-verdict (PreconditionError=false, ErrorDetail=\"\")", got)
	}
}

func TestGateNonAncestorErrorHoldsInsteadOfRegating(t *testing.T) {
	f, l := passFixture(t, "item-a")
	steps := &nonAncestorErrorSteps{}
	l.cfg.Steps = steps
	prepareReadyCandidate(t, f, l, "item-a")
	if _, err := l.Run(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if steps.gated != 1 {
		t.Fatalf("a non-ancestor precondition error was gated %d times, want exactly 1", steps.gated)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		fault, held := faults["item-a"]
		if !held || fault.Reason != ReasonCandidateMismatch || !isGateNonAncestorDetail(fault.Detail) {
			t.Errorf("item-a fault = %+v (held %v), want %s with non-ancestor detail", fault, held, ReasonCandidateMismatch)
		}
		var waits int
		if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id='item-a' AND reason=?`, ReasonGateNoVerdict).Scan(&waits); err != nil {
			return err
		}
		if waits != 0 {
			t.Errorf("recorded %d gate-no-verdict wait(s) for a non-ancestor precondition refusal", waits)
		}
		var startFailed int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind='alarm.raised' AND json_extract(payload, '$.alarm_kind')=?`, alarms.GateStartFailed).Scan(&startFailed); err != nil {
			return err
		}
		if startFailed != 0 {
			t.Errorf("recorded %d gate-start-failed alarm(s), want 0", startFailed)
		}
		return nil
	})
}

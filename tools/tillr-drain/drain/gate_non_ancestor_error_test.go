package drain

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-run/run"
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

type ancestryCheckingGateSteps struct {
	*gateBaseRecordingSteps
	mu         sync.Mutex
	refusals   int
	gatedPairs []Candidate
}

func (s *ancestryCheckingGateSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.mu.Lock()
	s.gatedPairs = append(s.gatedPairs, c)
	s.mu.Unlock()
	if err := exec.CommandContext(ctx, "git", "-C", c.Worktree, "merge-base", "--is-ancestor", c.BaseSHA, c.HeadSHA).Run(); err != nil {
		s.mu.Lock()
		s.refusals++
		s.mu.Unlock()
		return GateOutcome{
			Outcome:           GateErrored,
			ErrorDetail:       gateNonAncestorDetail(c.BaseSHA, c.HeadSHA, "tillr-gate checks: could not judge: --base must resolve to an ancestor of --head: exit status 1", ""),
			PreconditionError: true,
		}, nil
	}
	return s.gateBaseRecordingSteps.Gate(ctx, c)
}

// TILLR-15: a resumed session candidate whose commit sits on an older parent than its
// recorded BaseSHA must be replayed onto BaseSHA before gating (never looping on exit 4
// / gate-no-verdict), and when replay is disallowed it holds immediately as
// candidate-record-mismatch with zero gate-no-verdict waits.
func TestResumedSessionOffBaseCandidateReplaysAndNeverLoopsOnExit4(t *testing.T) {
	t.Run("replays onto recorded base before gate", func(t *testing.T) {
		f, l, baseSteps, c, _, report := ordinaryCandidateFixture(t)
		steps := &ancestryCheckingGateSteps{gateBaseRecordingSteps: baseSteps}
		l.cfg.Steps = steps

		// Advance trunk after the resumed session's commit parent so recorded BaseSHA
		// is no longer an ancestor of HeadSHA.
		writeForkFile(t, filepath.Join(f.root, "trunk-advanced.txt"), "trunk moved before resume\n")
		runGit(t, f.root, "add", "trunk-advanced.txt")
		runGit(t, f.root, "commit", "-qm", "chore: advance trunk before resumed session")
		newBase := runGit(t, f.root, "rev-parse", TrunkRef)

		origHead := c.HeadSHA
		c.BaseSHA = newBase
		c.Request = &run.Request{
			RunID:       c.RunID,
			ItemID:      c.ItemID,
			LaneID:      c.LaneID,
			Backend:     "fixture",
			Resume:      true,
			SessionTurn: true,
		}
		for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
			if err := os.WriteFile(filepath.Join(l.laneDirPath(c.LaneID), name), []byte(newBase+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := exec.Command("git", "-C", c.Worktree, "merge-base", "--is-ancestor", newBase, origHead).Run(); err == nil {
			t.Fatalf("fixture setup error: %s is already an ancestor of %s", shortSHA(newBase), shortSHA(origHead))
		}

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if err != nil || !landed {
			t.Fatalf("Verify = landed %v, err %v\n%s", landed, err, report.String())
		}
		if steps.refusals != 0 {
			t.Fatalf("ancestry-checking gate refused %d time(s), want 0 (candidate should be replayed before gating)", steps.refusals)
		}
		if len(steps.gatedPairs) != 1 {
			t.Fatalf("gate ran %d time(s), want 1", len(steps.gatedPairs))
		}
		got := steps.gatedPairs[0]
		if got.BaseSHA != newBase || got.HeadSHA == origHead {
			t.Fatalf("gated base=%s head=%s; want base=%s and replayed head != %s",
				shortSHA(got.BaseSHA), shortSHA(got.HeadSHA), shortSHA(newBase), shortSHA(origHead))
		}
		runGit(t, c.Worktree, "merge-base", "--is-ancestor", newBase, got.HeadSHA)
		fixtureRead(t, f, func(r *store.Reader) error {
			var waits int
			if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id=? AND reason=?`, c.ItemID, ReasonGateNoVerdict).Scan(&waits); err != nil {
				return err
			}
			if waits != 0 {
				t.Errorf("recorded %d gate-no-verdict wait(s), want 0", waits)
			}
			return nil
		})
	})

	t.Run("disallowed replay holds as candidate-record-mismatch without looping", func(t *testing.T) {
		f, l, baseSteps, c, _, _ := ordinaryCandidateFixture(t)
		steps := &ancestryCheckingGateSteps{gateBaseRecordingSteps: baseSteps}
		l.cfg.Steps = steps

		writeForkFile(t, filepath.Join(f.root, "trunk-advanced-bound.txt"), "trunk moved\n")
		runGit(t, f.root, "add", "trunk-advanced-bound.txt")
		runGit(t, f.root, "commit", "-qm", "chore: advance trunk for bound resumed session")
		newBase := runGit(t, f.root, "rev-parse", TrunkRef)

		c.BaseSHA = newBase
		c.WorkerHeadSHA = c.HeadSHA
		c.Request = &run.Request{
			RunID:       c.RunID,
			ItemID:      c.ItemID,
			LaneID:      c.LaneID,
			Backend:     "fixture",
			Resume:      true,
			SessionTurn: true,
		}

		var result LoopResult
		_, landed, err := l.Verify(context.Background(), c, &result, nil)
		if !errors.Is(err, errItemFaultHeld) || landed {
			t.Fatalf("Verify = landed %v, err %v, want errItemFaultHeld", landed, err)
		}
		if len(steps.gatedPairs) != 0 {
			t.Fatalf("gate ran %d time(s), want 0", len(steps.gatedPairs))
		}
		fixtureRead(t, f, func(r *store.Reader) error {
			faults, err := ReadItemFaults(r)
			if err != nil {
				return err
			}
			fault, held := faults[c.ItemID]
			if !held || fault.Reason != ReasonCandidateMismatch {
				t.Errorf("fault = %+v (held %v), want %s", fault, held, ReasonCandidateMismatch)
			}
			var waits int
			if err := r.QueryRow(`SELECT count(*) FROM dispatches WHERE item_id=? AND reason=?`, c.ItemID, ReasonGateNoVerdict).Scan(&waits); err != nil {
				return err
			}
			if waits != 0 {
				t.Errorf("recorded %d gate-no-verdict wait(s), want 0", waits)
			}
			return nil
		})
	})
}

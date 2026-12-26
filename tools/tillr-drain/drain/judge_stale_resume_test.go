package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// staleJudgeSession is the session id the fake harness reports as gone.
const staleJudgeSession = "62043222-24f6-4f6f-bea9-5aa0b4e1e7d8"

// judgeStaleResumeSteps lets the first judge finish with a form refusal, so the drain resumes
// that judge session. The resumed run then fails at startup because the harness no longer has
// the session (Claude Code's "No conversation found with session ID" diagnostic) and writes no
// verdict. Every later judge run is an ordinary run.
type judgeStaleResumeSteps struct {
	*judgeFormRefusalSteps
	staleResumes int
}

func (s *judgeStaleResumeSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	isJudge := req.Node == "judge" || strings.HasSuffix(req.RunID, "-judge") || strings.HasSuffix(req.RunID, "-judge-fresh") || req.NodeID == "evaluate" || strings.HasSuffix(req.NodeID, "/evaluate")
	switch {
	case !isJudge:
		return s.judgeRouteSteps.Run(ctx, req)
	case s.judgeCalls == 0:
		return s.judgeFormRefusalSteps.Run(ctx, req)
	case s.judgeCalls > 1 || !req.Resume:
		// Any later judge run is an ordinary run that passes.
		s.mu.Lock()
		s.judgeCalls++
		s.judgeRequests = append(s.judgeRequests, req)
		s.entries = nil
		s.mu.Unlock()
		return s.judgeRouteSteps.Run(ctx, req)
	}
	s.judgeCalls++
	s.staleResumes++
	s.mu.Lock()
	s.order = append(s.order, "judge")
	s.judgeRequests = append(s.judgeRequests, req)
	s.mu.Unlock()
	words := "No conversation found with session ID: " + staleJudgeSession + "\n"
	logPath := filepath.Join(s.t.TempDir(), "judge.log")
	writeForkFile(s.t, logPath, words)
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend,
		State: run.StateExited, ExitCode: countPtr(1), EndCause: run.EndNormalExit,
		StderrTail: words, StartedAt: "2026-12-25T10:00:00Z", FinishedAt: "2026-12-25T10:00:01Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "log", Ref: logPath}}}
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, words, nil
}

// A judge resumed into a session the harness no longer has must retry once in a fresh session
// and must not record verify-no-verdict or refuse the candidate.
func TestResumedJudgeStaleSessionRetriesFreshWithoutVerifyNoVerdict(t *testing.T) {
	f, l, baseSteps := judgeRouteFixture(t, "pass")
	steps := &judgeStaleResumeSteps{judgeFormRefusalSteps: &judgeFormRefusalSteps{judgeRouteSteps: baseSteps}}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 12; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
	}
	if steps.staleResumes != 1 {
		t.Fatalf("stale resumed judge runs = %d, want 1", steps.staleResumes)
	}
	if len(steps.judgeRequests) != 3 {
		t.Fatalf("judge requests = %d, want form refusal, stale resume, fresh retry", len(steps.judgeRequests))
	}
	if !steps.judgeRequests[1].Resume {
		t.Fatalf("second judge request did not resume the session")
	}
	retry := steps.judgeRequests[2]
	if retry.Resume || retry.SessionTurn || retry.ResumePrompt != "" {
		t.Fatalf("retry carries the stale session: resume=%v session_turn=%v prompt=%q", retry.Resume, retry.SessionTurn, retry.ResumePrompt)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var refusals int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.refusal' AND payload LIKE '%verify-no-verdict%'`).Scan(&refusals); err != nil {
			return err
		}
		if refusals != 0 {
			t.Errorf("verify-no-verdict refusals = %d, want 0", refusals)
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
			return err
		}
		if state != StateLanded {
			t.Errorf("item state = %s, want %s", state, StateLanded)
		}
		return nil
	})
}

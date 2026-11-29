package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// forkCommitsEvent reads the events resetForkWork recorded for finished commits.
func forkCommitsEvent(t *testing.T, f refusalLoopFixture, objectID string) string {
	t.Helper()
	var payload string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=?`, forkCommitsKind, objectID).Scan(&payload)
	})
	return payload
}

func TestResetForkWorkPreservesCommitsNoRefHolds(t *testing.T) {
	f, l, c := heldForkFixture(t)
	ctx := context.Background()
	// The fixture's candidate commit is on no ref but the checkout's own main.
	runGit(t, c.Worktree, "commit", "--allow-empty", "-qm", "second finished commit")
	tip := runGit(t, c.Worktree, "rev-parse", "HEAD")
	const runID = "run-new-attempt"

	if err := l.resetForkWork(ctx, c.Worktree, runID, c.BaseSHA); err != nil {
		t.Fatalf("resetForkWork: %v", err)
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != c.BaseSHA {
		t.Fatalf("HEAD = %s, want reset to %s", got, c.BaseSHA)
	}
	if got := runGit(t, c.Worktree, "for-each-ref", "--contains", tip, "--format=%(refname)"); got == "" {
		t.Fatalf("commits above the base are reachable from no ref after the reset")
	}
	payload := forkCommitsEvent(t, f, runID)
	for _, want := range []string{tip, c.HeadSHA, `"preserved"`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("event %s does not name %s", payload, want)
		}
	}
}

func TestResetForkWorkLeavesCommitsAnotherRefHolds(t *testing.T) {
	f, l, c := heldForkFixture(t)
	runGit(t, c.Worktree, "update-ref", pinRef("run-recorded"), c.HeadSHA)
	if err := l.resetForkWork(context.Background(), c.Worktree, "run-new-attempt", c.BaseSHA); err != nil {
		t.Fatalf("resetForkWork: %v", err)
	}
	var n int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind=?`, forkCommitsKind).Scan(&n)
	})
	if n != 0 {
		t.Fatalf("recorded %d fork-commit events for commits a pin already holds", n)
	}
}

func TestResetForkWorkRefusesUnownedCommits(t *testing.T) {
	f, l, c := heldForkFixture(t)
	err := l.resetForkWork(context.Background(), c.Worktree, "", c.BaseSHA)
	if err == nil || !strings.Contains(err.Error(), c.HeadSHA) {
		t.Fatalf("resetForkWork = %v, want a refusal naming %s", err, c.HeadSHA)
	}
	if got := runGit(t, c.Worktree, "rev-parse", "HEAD"); got != c.HeadSHA {
		t.Fatalf("refused reset still moved HEAD to %s", got)
	}
	if payload := forkCommitsEvent(t, f, "fork-"+c.HeadSHA); !strings.Contains(payload, c.HeadSHA) || !strings.Contains(payload, "refused") {
		t.Fatalf("refusal event = %s", payload)
	}
}

func TestJudgeRefusesLaneTipBeyondRecordedCandidateHead(t *testing.T) {
	f, l, s, c := prepareJudgeCandidate(t, "pass")
	runGit(t, c.Worktree, "commit", "--allow-empty", "-qm", "finished work the candidate does not record")
	tip := runGit(t, c.Worktree, "rev-parse", "HEAD")
	result := &LoopResult{}
	_, accepted, err := l.judgeCandidate(context.Background(), c, result)
	if err != nil || accepted || result.RefusedSteps[ReasonJudgeUnreadable] != 1 {
		t.Fatalf("judge: accepted=%t result=%+v err=%v, want a hold", accepted, result, err)
	}
	if got := strings.Join(s.order, ","); got != "worker" {
		t.Fatalf("a verifier ran against the stale candidate: %s", got)
	}
	var detail string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE payload LIKE ? ORDER BY seq DESC LIMIT 1`, "%differs from the recorded candidate head%").Scan(&detail)
	})
	if !strings.Contains(detail, tip) || !strings.Contains(detail, c.HeadSHA) {
		t.Fatalf("refusal event %s does not name %s and %s", detail, tip, c.HeadSHA)
	}
}

func TestPausedJudgeRestartRefusesLaneTipBeyondRecordedHead(t *testing.T) {
	f, l, s := judgeRouteFixture(t, "pass")
	persistFixtureJudgeSelection(t, f)
	l.cfg.Restart = &RestartConfig{}
	lane := l.laneDirPath("lane-1")
	session, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, BriefFile), "worker brief\n")
	writeForkFile(t, filepath.Join(lane, SessionIDFile), session+"\n")
	base := runGit(t, l.lanePath("lane-1"), "rev-parse", "HEAD")
	worker := run.Request{RunID: "run-item-a-a1", ItemID: "item-a", LaneID: "lane-1", Backend: "fixture"}
	if _, _, err := s.Run(context.Background(), worker); err != nil {
		t.Fatal(err)
	}
	candidate := Candidate{ItemID: worker.ItemID, LaneID: worker.LaneID, RunID: worker.RunID, Worktree: l.lanePath(worker.LaneID), BaseSHA: base, HeadSHA: s.workerHead}
	req := l.cfg.Policy.Request(worker.ItemID, worker.LaneID, worker.RunID+"-judge", "reviewer")
	build, _ := l.build.Hash()
	receipt := &JudgeReceipt{Build: build, Request: *req, WorkerBrief: []byte("worker brief\n"), WorkerSession: []byte(session + "\n")}
	receipt.Options.Head = candidate.HeadSHA
	receipt.Options.Tree = runGit(t, candidate.Worktree, "rev-parse", candidate.HeadSHA+"^{tree}")
	receipt.Options.ItemID = candidate.ItemID
	judgeSession, err := NewSessionID()
	if err != nil {
		t.Fatal(err)
	}
	receipt.JudgeSession = judgeSession
	receipt.Options.Actor = "run=" + req.RunID + ";session=" + judgeSession + ";route=" + req.Route()
	receipt.Options.JudgedActor = "run=" + candidate.RunID + ";session=" + session
	receipt.Options.At = l.cfg.Now()
	db, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		receipt.Options.EvaluatorBinding, err = item.ReadEvaluatorBinding(r, candidate.ItemID)
		return err
	}); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
	if err := writeJudgeReceipt(filepath.Join(RunDir(f.root, worker.RunID), judgeReceiptFile), receipt); err != nil {
		t.Fatal(err)
	}
	if err := l.stageJudge(context.Background(), candidate, receipt, judgeSession); err != nil {
		t.Fatal(err)
	}

	// Segment 1 started, paused for restart, and segment 2 has already been resumed.
	at := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffectOn(tx, judgeRequestKind, "run", req.RunID, map[string]any{
			"item_id":       candidate.ItemID,
			"writer_run_id": worker.RunID,
			"seat":          "review",
			"request":       *req,
		}, at); err != nil {
			return err
		}
		rec := run.Record{
			RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID,
			Backend: req.Backend, State: run.StatePaused, EndCause: run.EndRestart,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		}
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		return nil
	})

	runGit(t, candidate.Worktree, "commit", "--allow-empty", "-qm", "finished work the candidate does not record")
	tip := runGit(t, candidate.Worktree, "rev-parse", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	var res LoopResult
	if _, ok, err := l.judgeCandidate(ctx, candidate, &res); err != nil || ok || res.RefusedSteps[ReasonJudgeUnreadable] != 1 {
		t.Fatalf("judgeCandidate = ok=%v err=%v res=%+v, want a hold", ok, err, res)
	}
	if got := strings.Join(s.order, ","); got != "worker" {
		t.Fatalf("a verifier restarted against a stale candidate: %s", got)
	}
	var detail string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE payload LIKE ? ORDER BY seq DESC LIMIT 1`, "%differs from the recorded candidate head%").Scan(&detail)
	})
	if !strings.Contains(detail, tip) || !strings.Contains(detail, candidate.HeadSHA) {
		t.Fatalf("refusal event %s does not name %s and %s", detail, tip, candidate.HeadSHA)
	}
}

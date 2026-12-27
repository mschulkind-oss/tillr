package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Execute the real claim/resume/finish lifecycle, not a hand-written resume event.
type continuationSteps struct {
	recordingSteps
	t               *testing.T
	store, laneRoot string
	at              time.Time
	gates, lands    int
	process         *ProcessSteps
}

func (s *continuationSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if s.process != nil {
		return s.process.Run(ctx, req)
	}
	db, err := store.Open(ctx, s.store, true)
	if err != nil {
		return run.Record{}, "", err
	}
	defer db.Close()
	env, err := run.Exec(ctx, db, req, run.ExecOptions{LaneRoot: s.laneRoot, Now: s.at})
	if err != nil {
		return run.Record{}, "", err
	}
	var rec run.Record
	err = json.Unmarshal(env.Payload, &rec)
	return rec, logTail(rec.ArtifactRefs), err
}
func (s *continuationSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	s.gates++
	db, err := store.Open(ctx, s.store, true)
	if err != nil {
		return GateOutcome{}, err
	}
	defer db.Close()
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		return appendEffect(tx, GateVerdictKind, c.RunID, map[string]string{"result": "pass"}, s.at)
	})
	return GateOutcome{Outcome: GatePassed}, err
}
func (s *continuationSteps) Land(_ context.Context, _ Candidate) (LandOutcome, error) {
	s.lands++
	return LandOutcome{Result: LandLanded}, nil
}

func readContinuationWork(t *testing.T, f refusalLoopFixture) *pendingWork {
	t.Helper()
	db := openFixture(t, f.storePath)
	defer db.Close()
	var work *pendingWork
	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		works, err := readPending(r)
		work = works["item-a"]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return work
}

func continuationFixture(t *testing.T, command string) (refusalLoopFixture, *Loop, *continuationSteps, Decision) {
	t.Helper()
	return continuationDispatchFixture(t, command, true)
}

func continuationDispatchFixture(t *testing.T, command string, orphaned bool) (refusalLoopFixture, *Loop, *continuationSteps, Decision) {
	return continuationDispatchFixtureWithWorkflow(t, command, orphaned, true)
}

func continuationDispatchFixtureWithWorkflow(t *testing.T, command string, orphaned, keepWorkflow bool) (refusalLoopFixture, *Loop, *continuationSteps, Decision) {
	t.Helper()
	f, l, steps := continuationSetup(t, continuationRunBin(t))
	plan, ok := continuationPlan(mustPlan(t, l))
	if !ok || plan.decision.RunRequest == nil {
		t.Fatalf("missing continuation dispatch for item-a: %+v", plan.decision)
	}
	d := dispatchContinuation(context.Background(), t, f, l, steps, plan, command, orphaned, keepWorkflow)
	return f, l, steps, d
}

func continuationSetup(t *testing.T, runner string) (refusalLoopFixture, *Loop, *continuationSteps) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &continuationSteps{t: t, store: f.storePath, laneRoot: f.laneRoot, at: l.cfg.Now()}
	useContinuationProcess(steps, runner)
	steps.process.Root = f.root
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	dir := l.laneDirPath("lane-1")
	writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
	writeForkFile(t, filepath.Join(dir, BriefFile), "continue this attempt\n")
	writeForkFile(t, filepath.Join(dir, SessionIDFile), "33b5f2d2-0cd4-4a49-b293-c58f5635561f\n")
	return f, l, steps
}

func continuationPlan(plans []plannedApplication) (plannedApplication, bool) {
	for _, p := range plans {
		if p.decision.ItemID == "item-a" {
			return p, true
		}
	}
	return plannedApplication{}, false
}

func dispatchContinuation(ctx context.Context, t *testing.T, f refusalLoopFixture, l *Loop, steps *continuationSteps, plan plannedApplication, command string, orphaned, keepWorkflow bool) Decision {
	t.Helper()
	base, err := runGitContext(ctx, f.root, "rev-parse", TrunkRef)
	if err != nil {
		t.Fatal(err)
	}
	if !keepWorkflow {
		plan.decision.Workflow = nil
	}
	runDir := RunDir(f.root, plan.decision.RunRequest.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(runDir, BaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(runDir, ItemBaseSHAFile), base+"\n")
	writeForkFile(t, filepath.Join(runDir, SessionIDFile), "33b5f2d2-0cd4-4a49-b293-c58f5635561f\n")
	plan.decision.RunRequest.Command = []string{continuationShell(t), "-c", command}
	ok, _, err := l.applyPlan(ctx, plan, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("dispatch: %v / %v", ok, err)
	}
	if _, _, err := steps.Run(ctx, *plan.decision.RunRequest); err != nil {
		t.Fatal(err)
	}
	if orphaned {
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, loopOrphanedKind, plan.decision.RunRequest.RunID, struct{}{}, steps.at)
		})
	}
	return plan.decision
}

func settleContinuation(t *testing.T, l *Loop, result *LoopResult) {
	t.Helper()
	stop, err := l.pass(context.Background(), result)
	if err != nil || (stop != "" && stop != StopQueueDrained) {
		t.Fatalf("settlement pass: %s / %v", stop, err)
	}
	drainOwned(t, l, result)
}

// settleContinuationWithin is settleContinuation bound by ctx. It returns its failure instead of
// failing the test, and on any stop, error or cancellation it cancels and joins all owned work
// before returning, so no goroutine outlives the call.
func settleContinuationWithin(ctx context.Context, l *Loop, result *LoopResult) error {
	stop, err := l.pass(ctx, result)
	if err != nil {
		return errors.Join(fmt.Errorf("settlement pass: %w", err), cancelAndJoinOwned(l, result))
	}
	if stop != "" && stop != StopQueueDrained {
		return errors.Join(fmt.Errorf("settlement stopped: %s", stop), cancelAndJoinOwned(l, result))
	}
	return joinOwned(ctx, l, result)
}

// joinOwned waits for every owned transition in l.active, applying each completion, then joins
// the workers and examinations. A cancelled ctx or a failed completion cancels the rest.
func joinOwned(ctx context.Context, l *Loop, result *LoopResult) error {
	for ownedActive(l) > 0 {
		if c, ok := l.completions.TryPop(); ok {
			stop, err := l.takeCompletion(c, result)
			if err != nil {
				return errors.Join(fmt.Errorf("completion: %w", err), cancelAndJoinOwned(l, result))
			}
			if stop != "" {
				return errors.Join(fmt.Errorf("completion stopped: %s", stop), cancelAndJoinOwned(l, result))
			}
			continue
		}
		select {
		case <-l.completions.Wake():
		case <-ctx.Done():
			return errors.Join(ctx.Err(), cancelAndJoinOwned(l, result))
		}
	}
	l.workers.Wait()
	l.examinations.Wait()
	// Completions may have emptied active without reaching the ctx.Done select.
	return ctx.Err()
}

// cancelAndJoinOwned cancels every remaining owned transition under l.mu, drains the entries left
// in l.active under one shared ownedJoinGrace deadline, then joins the workers and examinations.
func cancelAndJoinOwned(l *Loop, result *LoopResult) error {
	l.mu.Lock()
	for _, cancel := range l.activeCancels {
		cancel()
	}
	l.mu.Unlock()
	deadline := time.Now().Add(ownedJoinGrace)
	var first error
	for ownedActive(l) > 0 {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			first = errors.Join(first, fmt.Errorf("%d owned transition(s) did not join within %s", ownedActive(l), ownedJoinGrace))
			break
		}
		c, ok := l.waitCompletion(remaining)
		if !ok {
			continue
		}
		if stop, err := l.takeCompletion(c, result); (stop != "" || err != nil) && first == nil {
			first = fmt.Errorf("cancelled completion %s / %v", stop, err)
		}
	}
	l.workers.Wait()
	l.examinations.Wait()
	return first
}

func ownedActive(l *Loop) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.active)
}

// runGitContext is runGit bound by ctx: the git child is killed when ctx ends, and the failure is
// returned instead of failing the test.
func runGitContext(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(clearGitRepoEnv(os.Environ()),
		"GIT_AUTHOR_NAME=tillr", "GIT_AUTHOR_EMAIL=tillr@example.invalid",
		"GIT_COMMITTER_NAME=tillr", "GIT_COMMITTER_EMAIL=tillr@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v in %s failed: %w\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func TestResumeReopensExaminedAttemptAndSettlesOnce(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"kill -TERM $$", "exit 0"} {
		t.Run(first, func(t *testing.T) {
			f, l, steps, d := continuationDispatchFixtureWithWorkflow(t, first, true, false)
			var result LoopResult
			settleContinuation(t, l, &result)
			before := readContinuationWork(t, f)
			if !before.Done || !before.Orphaned || steps.gates != 0 || steps.lands != 0 {
				t.Fatalf("first segment not examined without judgment: %+v", before)
			}
			req := *d.RunRequest
			req.Command = []string{continuationShell(t), "-c", "echo candidate > candidate.txt; git add candidate.txt; git commit -qm candidate"}
			steps.at = steps.at.Add(time.Second)
			resumed, err := Resume(context.Background(), ResumeConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Steps: steps, Now: func() time.Time { return steps.at }}, ResumeSpec{RunID: req.RunID, Request: &req})
			if err != nil || !resumed.Run.Resumed {
				t.Fatalf("resume: %+v / %v", resumed, err)
			}
			work := readContinuationWork(t, f)
			if work.Done || work.Orphaned || work.Candidate != nil {
				t.Fatalf("real continuation did not reopen examination: %+v", work)
			}
			if work.BaseSHA != before.BaseSHA || work.Decision.RunRequest.RunID != d.RunRequest.RunID || work.Decision.RunRequest.Resume {
				t.Fatal("continuation replaced original base/request/attempt")
			}
			for i := 0; i < 3; i++ {
				settleContinuation(t, l, &result)
			}
			if steps.gates != 1 || steps.lands != 1 || result.Dispatched != 0 {
				t.Fatalf("duplicate or missing settlement: gates=%d lands=%d %+v", steps.gates, steps.lands, result)
			}
			db := openFixture(t, f.storePath)
			defer db.Close()
			if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
				var runs, dispatches, retries int
				if err := r.QueryRow(`SELECT count(*) FROM runs`).Scan(&runs); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, dispatchStartedKind).Scan(&dispatches); err != nil {
					return err
				}
				if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, RetryAckKind).Scan(&retries); err != nil {
					return err
				}
				if runs != 1 || dispatches != 1 || retries != 0 {
					t.Errorf("attempt lifecycle duplicated: runs=%d dispatches=%d retries=%d", runs, dispatches, retries)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := Resume(context.Background(), ResumeConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Steps: steps}, ResumeSpec{RunID: req.RunID, Request: &req}); err == nil {
				t.Fatal("judged run resumed")
			}
		})
	}
}

// Replay the emitted segment events after examination; this is not a new execution.
func replayContinuation(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	db, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var replay []event.Event
	if err := db.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := r.Events(0)
		for _, e := range events {
			if e.Kind == run.AllocateKind || e.Kind == run.ResumeKind {
				replay = append(replay, e)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, e := range replay {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestResumeMultipleInterruptedSegmentsAndReplay(t *testing.T) {
	t.Parallel()
	f, l, steps, d := continuationDispatchFixtureWithWorkflow(t, "kill -TERM $$", true, false)
	var result LoopResult
	settleContinuation(t, l, &result)
	cfg := ResumeConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Steps: steps, Now: func() time.Time { return steps.at }}
	for i := 0; i < 2; i++ {
		steps.at = steps.at.Add(time.Second)
		if _, err := Resume(context.Background(), cfg, ResumeSpec{RunID: d.RunRequest.RunID, Request: d.RunRequest}); err != nil {
			t.Fatal(err)
		}
		if w := readContinuationWork(t, f); w.Done || w.Orphaned {
			t.Fatalf("segment %d did not reopen: %+v", i, w)
		}
		settleContinuation(t, l, &result)
		if w := readContinuationWork(t, f); !w.Done {
			t.Fatalf("segment %d not examined", i)
		}
		replayContinuation(t, f)
		if w := readContinuationWork(t, f); !w.Done {
			t.Fatalf("replay reopened segment %d", i)
		}
	}
	req := *d.RunRequest
	req.Command = []string{continuationShell(t), "-c", "echo candidate > candidate.txt; git add candidate.txt; git commit -qm candidate"}
	steps.at = steps.at.Add(time.Second)
	if _, err := Resume(context.Background(), cfg, ResumeSpec{RunID: req.RunID, Request: &req}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		settleContinuation(t, l, &result)
	}
	replayContinuation(t, f)
	if w := readContinuationWork(t, f); !w.Done {
		t.Fatal("judged replay reopened")
	}
	if steps.gates != 1 || steps.lands != 1 || result.Dispatched != 0 {
		t.Fatalf("settlement: gates=%d lands=%d %+v", steps.gates, steps.lands, result)
	}
}

func TestResumeDoesNotReopenJudgedOrLandedAttempt(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{GateVerdictKind, "land.landing", candidateGatedKind} {
		t.Run(kind, func(t *testing.T) {
			f, l, steps, d := continuationDispatchFixtureWithWorkflow(t, "exit 0", true, false)
			var result LoopResult
			settleContinuation(t, l, &result)
			if kind == "land.landing" {
				if err := event.Register(kind, "land"); err != nil {
					t.Fatal(err)
				}
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if kind == candidateGatedKind {
					return appendEffect(tx, kind, d.RunRequest.RunID, Candidate{RunID: d.RunRequest.RunID}, steps.at)
				}
				objectType, objectID := "run", d.RunRequest.RunID
				if kind == "land.landing" {
					objectType, objectID = "item", d.ItemID
				}
				payload, _ := json.Marshal(map[string]string{"run_id": d.RunRequest.RunID, "result": "landed"})
				_, err := tx.Append(event.Event{Kind: kind, ObjectType: objectType, ObjectID: &objectID, Payload: payload, At: steps.at})
				return err
			})
			// Bypass drain.Resume's refusal deliberately: even a real runner event
			// appended after judgment cannot resurrect an already examined attempt.
			req := *d.RunRequest
			req.Resume = true
			steps.at = steps.at.Add(time.Second)
			if _, _, err := steps.Run(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			if w := readContinuationWork(t, f); !w.Done {
				t.Fatalf("%s permitted reopening: %+v", kind, w)
			}
		})
	}
}

func TestResumeKeepsBoundaryFaultAndSupersedesSegmentCandidate(t *testing.T) {
	t.Parallel()
	f, l, steps, d := continuationDispatchFixtureWithWorkflow(t, "exit 0", true, false)
	var result LoopResult
	settleContinuation(t, l, &result)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := appendEffect(tx, candidateReadyKind, d.RunRequest.RunID, Candidate{RunID: d.RunRequest.RunID, HeadSHA: "stale"}, steps.at); err != nil {
			return err
		}
		return appendEffect(tx, BoundaryCheckKind, d.RunRequest.RunID, boundaryCheckPayload{Clean: false, Runs: []runRef{{RunID: d.RunRequest.RunID}}}, steps.at)
	})
	steps.at = steps.at.Add(time.Second)
	if _, err := Resume(context.Background(), ResumeConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Steps: steps, Now: func() time.Time { return steps.at }}, ResumeSpec{RunID: d.RunRequest.RunID, Request: d.RunRequest}); err != nil {
		t.Fatal(err)
	}
	w := readContinuationWork(t, f)
	if w.Done || w.Orphaned || w.Examining || w.Owner != nil || w.Candidate != nil || !w.BoundaryFailed {
		t.Fatalf("segment supersession lost attempt safety: %+v", w)
	}
	if got := mustPlan(t, l)[0].decision.Reason; got != StopHostBoundaryViolation {
		t.Fatalf("resume cleared boundary fault: %s", got)
	}
}

// The publisher exits with its real claim and unbounded lease intact, after
// tillr-land commits the receipt but before the loop consumes its answer.
func TestResumeReceiptPublisher(t *testing.T) {
	if os.Getenv("TILLR_TEST_RECEIPT_ROOT") == "" {
		t.Skip("child process only")
	}
	f := refusalLoopFixture{
		root:      os.Getenv("TILLR_TEST_RECEIPT_ROOT"),
		storePath: os.Getenv("TILLR_TEST_RECEIPT_STORE"),
		laneRoot:  os.Getenv("TILLR_TEST_RECEIPT_LANES"),
	}
	p := pendingTerminalFixture{f: f, runID: os.Getenv("TILLR_TEST_RECEIPT_RUN")}
	l := p.recoveryLandingLoop(t, os.Getenv("TILLR_TEST_RECEIPT_TOOLS"))
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	claim, err := l.claimCandidateLand(ctx, "item-a", p.runID, l.cfg.Now())
	if err != nil || !claim.claimed {
		t.Fatalf("land claim: %v / %v", claim.claimed, err)
	}
	owner, err := presence.CurrentOwner()
	w := readContinuationWork(t, f)
	if err != nil || owner == nil || w == nil || claim.work == nil ||
		claim.work.Candidate == nil || claim.work.Candidate.RunID != p.runID {
		t.Fatalf("publisher claim: owner=%+v work=%+v err=%v", owner, w, err)
	}
	if claim.decision.Workflow != nil {
		if !w.Examining || w.Owner == nil || *w.Owner != *owner {
			t.Fatalf("workflow publisher: examining=%t owner=%+v, want %+v", w.Examining, w.Owner, owner)
		}
	} else if w.Examiner == nil || *w.Examiner != *owner {
		t.Fatalf("publisher examiner=%+v, want %+v", w.Examiner, owner)
	}
	if state, id, expiry := laneRow(t, f, "lane-1"); state != run.LaneStateLeased || id != p.runID || expiry != "" {
		t.Fatalf("publisher lease: %s/%s/%s", state, id, expiry)
	}
	if out, err := l.cfg.Steps.Land(ctx, *claim.work.Candidate); err != nil || out.Result != LandLanded {
		t.Fatalf("land: %+v / %v", out, err)
	}
	fmt.Printf("%s%d\n", receiptPublisherPrefix, os.Getpid())
}

func TestResumeRestartAfterLandingReceipt(t *testing.T) {
	tools := buildRecoveryLandingTools(t)
	runner := continuationRunBin(t)
	for _, name := range []string{"ordinary", "resume"} {
		t.Run(name, func(t *testing.T) {
			got := replayReceipt(t, tools, runner, name)
			if got.Outcome != "pass" {
				t.Fatalf("%s: %s at turn %d: %s", name, got.Outcome, got.Turn, got.Code)
			}
			want := 11
			if name == "resume" {
				want = 14
			}
			if len(got.Turns) != want {
				t.Fatalf("%s: got %d turns, want %d", name, len(got.Turns), want)
			}
			if got.Case.RecoveryRounds != 8 {
				t.Fatalf("recovery bound = %d, want 8", got.Case.RecoveryRounds)
			}
			for i, turn := range got.Turns {
				round := max(0, i+1-(want-6))
				if turn.Action.Round != round {
					t.Fatalf("turn %d: round %d, want %d", i+1, turn.Action.Round, round)
				}
				wantReason := "before recovery"
				if round >= 4 {
					wantReason = "pass"
				} else if round > 0 {
					wantReason = "continue"
				}
				check := turn.Checks[len(turn.Checks)-1]
				if check.Code != "receipt.progress" || check.Outcome != "pass" || check.Reason != wantReason {
					t.Fatalf("turn %d: got %+v, want receipt.progress %s", i+1, check, wantReason)
				}
			}
		})
	}
}

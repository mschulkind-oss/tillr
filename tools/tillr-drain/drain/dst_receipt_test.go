package drain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/proctest"
	"github.com/mschulkind-oss/tillr/store"
)

// Both histories remove the workflow before dispatch. Neither demonstrates
// reachability through an unmodified planner or exercises the gate suite.
func receiptCase(name string) dst.Case {
	c := dst.Case{Schema: 1, FixtureVersion: 1, ID: "receipt-" + name, Scenario: "receipt", Scope: "controlled-no-workflow",
		Inputs: []string{name, "item-a", "lane-1"}, Actors: []string{"loop", "publisher", "replacement"}, Faults: []string{"publish-exit"},
		Checks: []string{"receipt.attempt", "receipt.candidate", "receipt.publication", "receipt.lease", "receipt.pending", "receipt.reuse", "receipt.completion", "receipt.progress"},
		Goals:  []dst.Goal{{Item: "item-a", State: StateLanded}}, RecoveryRounds: 8}
	c.Actions = []dst.Action{{Actor: "loop", Op: "dispatch", Arg: name}}
	if name == "resume" {
		c.Actions = append(c.Actions,
			dst.Action{Actor: "loop", Op: "examine-first"},
			dst.Action{Actor: "loop", Op: "advance", Arg: "1s"},
			dst.Action{Actor: "loop", Op: "resume"})
	}
	c.Actions = append(c.Actions,
		dst.Action{Actor: "loop", Op: "settle"},
		dst.Action{Actor: "loop", Op: "gate"},
		dst.Action{Actor: "loop", Op: "consume-gate"},
		dst.Action{Actor: "publisher", Op: "publish-exit"})
	for i, op := range []string{"replace", "reap", "reconcile-pending", "scan-land", "consume-land", "reconcile-final"} {
		c.Actions = append(c.Actions, dst.Action{Actor: "replacement", Op: op, Round: i + 1})
	}
	c.MaxSteps = len(c.Actions)
	return c
}

// Physical barriers, not eligibility decisions, determine which call is legal.
func receiptEnabled(o dst.Observation) []dst.Action {
	var next dst.Action
	switch o.Barrier {
	case "ordinary", "resume":
		next = dst.Action{Actor: "loop", Op: "dispatch", Arg: o.Barrier}
	case "interrupted":
		next = dst.Action{Actor: "loop", Op: "examine-first"}
	case "examination-returned":
		next = dst.Action{Actor: "loop", Op: "advance", Arg: "1s"}
	case "advanced":
		next = dst.Action{Actor: "loop", Op: "resume"}
	case "finished":
		next = dst.Action{Actor: "loop", Op: "settle"}
	case "settled":
		next = dst.Action{Actor: "loop", Op: "gate"}
	case "gate-queued":
		next = dst.Action{Actor: "loop", Op: "consume-gate"}
	case "gate-consumed":
		next = dst.Action{Actor: "publisher", Op: "publish-exit"}
	case "child-exited":
		next = dst.Action{Actor: "replacement", Op: "replace", Round: 1}
	case "replaced":
		next = dst.Action{Actor: "replacement", Op: "reap", Round: 2}
	case "reaped":
		next = dst.Action{Actor: "replacement", Op: "reconcile-pending", Round: 3}
	case "reconciled-pending":
		next = dst.Action{Actor: "replacement", Op: "scan-land", Round: 4}
	case "land-queued":
		next = dst.Action{Actor: "replacement", Op: "consume-land", Round: 5}
	case "land-consumed":
		next = dst.Action{Actor: "replacement", Op: "reconcile-final", Round: 6}
	case "reconciled-final":
		return []dst.Action{}
	default:
		return nil
	}
	return []dst.Action{next}
}

func validateReceiptCase(c dst.Case) error {
	if len(c.Inputs) == 0 || (c.Inputs[0] != "ordinary" && c.Inputs[0] != "resume") {
		return fmt.Errorf("unknown receipt fixture %q", c.Inputs)
	}
	want := receiptCase(c.Inputs[0])
	if err := validateCaseVocabulary(c, want); err != nil {
		return fmt.Errorf("receipt case %s: %w", c.ID, err)
	}
	return nil
}

func validateReceiptDiff(diff string) error {
	if diff == "" || diff == "clean" {
		return nil
	}
	if raw, err := hex.DecodeString(diff); err != nil || len(raw) != sha256.Size {
		return fmt.Errorf("expected clean or SHA-256 diff identity, got %q", diff)
	}
	return nil
}

func receiptManifest(t *testing.T) dst.Manifest {
	t.Helper()
	if err := validateReceiptDiff(os.Getenv("TILLR_DST_DIFF")); err != nil {
		t.Fatal(err)
	}
	var corpus []dst.Case
	for _, name := range []string{"ordinary", "resume"} {
		c, err := dst.ResolveCase(receiptCase(name))
		if err != nil {
			t.Fatal(err)
		}
		corpus = append(corpus, c)
	}
	raw, err := json.Marshal(corpus)
	if err != nil {
		t.Fatal(err)
	}
	return dst.Manifest{
		Revision: os.Getenv("TILLR_DST_REVISION"), Diff: os.Getenv("TILLR_DST_DIFF"),
		GitVersion: os.Getenv("TILLR_DST_GIT_VERSION"), CorpusDigest: fmt.Sprintf("%x", sha256.Sum256(raw)),
		MaxFaults: 1, GeneratorVersion: "fixed", Input: "fixed",
	}
}

func executeReceipt(t *testing.T, tools, runner string, c dst.Case, m dst.Manifest, expected *dst.Result) (dst.Result, string) {
	t.Helper()
	return executeReceiptWithin(t, receiptExecutionBudget, &receiptAdapter{t: t, tools: tools, runner: runner, fixture: c}, c, m, expected)
}

// executeReceiptWithin runs one execution bounded by budget. Before it returns, every owned
// transition of the adapter's loop has been cancelled and joined, so none outlives the execution.
func executeReceiptWithin(t *testing.T, budget time.Duration, a *receiptAdapter, c dst.Case, m dst.Manifest, expected *dst.Result) (dst.Result, string) {
	t.Helper()
	if err := validateReceiptCase(c); err != nil {
		t.Fatal(err)
	}
	var archive *dst.Artifact
	var dir string
	if root := os.Getenv("TILLR_DST_OUT"); root != "" {
		var err error
		archive, err = dst.NewArtifact(root, c, m, projectReceipt)
		if err != nil {
			t.Fatalf("driver: create archive: %v", err)
		}
		dir = archive.Dir
		t.Logf("archive=%s", dir)
	}
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer func() {
		cancel()
		if a.l != nil {
			if err := cancelAndJoinOwned(a.l, &a.result); err != nil {
				t.Errorf("driver: teardown: %v", err)
			}
		}
		if a.budgetBlock != nil {
			select {
			case <-a.budgetBlock.finished:
			case <-time.After(ownedJoinGrace):
				t.Errorf("driver: blocked owned work did not finish cancellation")
			}
		}
	}()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("revision=%s diff=%s git=%s case=%s", m.Revision, m.Diff, m.GitVersion, raw)
	r, err := dst.ReplayAgainst(ctx, c, a, receiptEnabled, checkReceipt, archive, expected, projectReceipt)
	if err != nil {
		t.Errorf("driver: archive: %v; %s/%s at turn %d: %s", err, r.Outcome, r.Code, r.Turn, r.Reason)
	}
	return r, dir
}

// Keep the comparison separate from both finalized executions. Only the
// fresh replay directory is writable, never the supplied evidence.
func compareReceipt(t *testing.T, first, fresh dst.Result, dir string) dst.Result {
	t.Helper()
	got := dst.Compare(first, fresh, projectReceipt)
	if dir != "" {
		raw, err := json.Marshal(struct {
			Outcome, Code, Reason string
			Turn                  int
		}{got.Outcome, got.Code, got.Reason, got.Turn})
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "comparison.json"), raw, 0600)
		}
		if err != nil {
			t.Errorf("driver: save comparison: %v", err)
		}
	}
	if got.Outcome != "pass" {
		raw, _ := json.Marshal([]dst.Result{first, fresh})
		t.Logf("%s turn %d: %s: %s; traces=%s", first.Case.ID, got.Turn, got.Code, got.Reason, raw)
	}
	return got
}

func replayReceipt(t *testing.T, tools, runner, name string) dst.Result {
	t.Helper()
	c, err := dst.ResolveCase(receiptCase(name))
	if err != nil {
		t.Fatal(err)
	}
	m := receiptManifest(t)
	var results []dst.Result
	var dir string
	for _, execution := range []string{"original", "replay"} {
		if !t.Run(execution, func(t *testing.T) {
			var expected *dst.Result
			if len(results) == 1 {
				expected = &results[0]
			}
			r, path := executeReceipt(t, tools, runner, c, m, expected)
			results = append(results, r)
			dir = path
		}) {
			t.Fatalf("%s: %s execution failed; replay skipped", c.ID, execution)
		}
	}
	if len(results) != 2 {
		raw, _ := json.Marshal(results)
		t.Fatalf("%s: require two executions, observed %d: %s", c.ID, len(results), raw)
	}
	got := compareReceipt(t, results[0], results[1], dir)
	if got.Outcome == "pass" {
		testReceiptControls(t, got)
		testReceiptProgressControls(t, got)
	}
	return got
}

func changedReceiptSource(saved, current dst.Manifest) bool {
	changed := func(before, after string) bool { return before != "" && after != "" && before != after }
	return changed(saved.Revision, current.Revision) || changed(strings.ToLower(saved.Diff), strings.ToLower(current.Diff))
}

func TestDSTReplayReceipt(t *testing.T) {
	path := os.Getenv("TILLR_DST_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_CASE to a saved case.json")
	}
	saved, first, err := dst.LoadArtifact(path, projectReceipt)
	if err != nil {
		t.Fatalf("unverified receipt archive: %v", err)
	}
	if err := validateReceiptCase(first.Case); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	if err := validateReceiptDiff(saved.Diff); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	if saved.GeneratorVersion != "fixed" || saved.Input != "fixed" || saved.MaxFaults != 1 {
		t.Fatal("unverified: unsupported receipt manifest")
	}
	current := receiptManifest(t)
	// Unknown provenance cannot establish that we are testing a repair.
	expected := &first
	if changedReceiptSource(saved, current) {
		expected = nil
	}
	fresh, dir := executeReceipt(t, buildRecoveryLandingTools(t), continuationRunBin(t), first.Case, current, expected)
	got := compareReceipt(t, first, fresh, dir)
	if expected == nil {
		t.Logf("source changed: %s/%s to %s/%s; comparison %s/%s at turn %d: %s", saved.Revision, saved.Diff, current.Revision, current.Diff, got.Outcome, got.Code, got.Turn, got.Reason)
		got = fresh
	}
	if got.Outcome != "pass" {
		t.Fatalf("%s: %s at turn %d: %s", got.Outcome, got.Code, got.Turn, got.Reason)
	}
}

type receiptAdapter struct {
	t               *testing.T
	tools, runner   string
	fixture         dst.Case
	previousBarrier string
	cursor          dst.Cursor
	p               pendingTerminalFixture
	l               *Loop
	steps           *continuationSteps
	decision        Decision
	result          LoopResult
	turn            int
	plans           func(*testing.T, *Loop) []plannedApplication
	budgetBlock     *receiptBudgetBlock
}

func (a *receiptAdapter) Start(ctx context.Context) (dst.Observation, error) {
	if err := validateReceiptCase(a.fixture); err != nil {
		return dst.Observation{}, err
	}
	if a.plans == nil {
		a.plans = mustPlan
	}
	a.p.f, a.l, a.steps = continuationSetup(a.t, a.runner)
	return a.observe(ctx, dst.Observation{Barrier: a.fixture.Inputs[0]}, receiptFacts{})
}

func (a *receiptAdapter) Step(ctx context.Context, act dst.Action) (dst.Observation, error) {
	a.turn++
	a.t.Logf("starting turn %d: %+v", a.turn, act)
	t, f := a.t, a.p.f
	var o dst.Observation
	var facts receiptFacts
	if act.Round > 0 {
		// Freeze eligibility before invoking the loop. Each physical barrier
		// here enables one participant, with no intervening delivery.
		enabled := receiptEnabled(dst.Observation{Barrier: a.previousBarrier})
		facts.Offered = []string{}
		for _, actor := range a.fixture.Actors {
			if slices.ContainsFunc(enabled, func(x dst.Action) bool { return x.Actor == actor }) {
				facts.Offered = append(facts.Offered, actor)
			}
		}
	}
	var err error
	switch act.Op {
	case "dispatch":
		command := "export GIT_AUTHOR_DATE=2026-11-15T00:00:00Z GIT_COMMITTER_DATE=2026-11-15T00:00:00Z; echo candidate > candidate.txt; git add candidate.txt; git commit -qm candidate; echo 'RESULT: done'"
		// A resumable segment needs a nonempty transcript before interruption;
		// otherwise the runner correctly starts a new session on resume.
		if act.Arg == "resume" {
			command = `if [ "$TILLR_SESSION_MODE" != resume ]; then echo interrupted-session; kill -TERM $$; fi; ` + command
		}
		p, ok := continuationPlan(a.plans(t, a.l))
		if !ok {
			o.Plan.Status = "missing-row"
			o.Barrier = "plan-returned"
			break
		}
		d := p.decision
		wait := p.plannedWaits[d.ItemID]
		o.Plan = dst.Plan{Status: "selected", Item: d.ItemID, Action: d.Action, Reason: d.Reason, Seat: d.Seat, Lane: d.LaneID,
			Waiter: wait.Waiter, WaitReason: wait.Reason, WaitSource: wait.Source}
		if d.RunRequest == nil || d.RunRequest.RunID == "" {
			o.Plan.Status = "missing-request"
			o.Barrier = "plan-returned"
			break
		}
		o.Plan.Run = d.RunRequest.RunID
		facts.Workflow = d.Workflow != nil
		const keepWorkflow = false
		facts.Removed = !keepWorkflow
		a.decision = dispatchContinuation(ctx, t, f, a.l, a.steps, p, command, false, keepWorkflow)
		a.p.runID = a.decision.RunRequest.RunID
		facts.AppliedWorkflow = a.decision.Workflow != nil
		if a.budgetBlock != nil {
			runCtx, cancel := context.WithCancel(ctx)
			id := a.decision.RunRequest.RunID
			a.l.mu.Lock()
			a.l.active[id] = true
			a.l.activeCancels[id] = cancel
			a.l.mu.Unlock()
			go func() {
				_, _, _ = a.budgetBlock.Run(runCtx, *a.decision.RunRequest)
				a.l.pushCompletion(runCompletion{id: id, itemID: d.ItemID, laneID: d.LaneID, step: "run"})
			}()
			_, _, err = a.budgetBlock.Run(ctx, *a.decision.RunRequest)
			if err != nil {
				return o, err
			}
		}
	case "examine-first":
		if err := settleContinuationWithin(ctx, a.l, &LoopResult{}); err != nil {
			return o, err
		}
		o.Barrier = "examination-returned"
	case "advance":
		a.steps.at = a.steps.at.Add(time.Second)
		o.Barrier = "advanced"
	case "resume":
		cfg := ResumeConfig{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, Steps: a.steps, Now: func() time.Time { return a.steps.at }}
		resumed, e := Resume(ctx, cfg, ResumeSpec{RunID: a.p.runID, Request: a.decision.RunRequest})
		if e != nil {
			return o, e
		}
		facts.Resumed, facts.ResumeRun = resumed.Run.Resumed, resumed.Run.RunID
	case "settle":
		a.l = a.p.recoveryLandingLoop(t, a.tools)
		a.l.gateLand.Gate.Active = true
		a.l.gateLand.Land.Active = true
		if err := settleContinuationWithin(ctx, a.l, &a.result); err != nil {
			return o, err
		}
		o.Barrier = "settled"
	case "gate":
		// A fixture tool failure is not evidence against the candidate. Keep
		// the completion queued until the usual consumption turn on success.
		gate := receiptGateObserver{Steps: a.l.cfg.Steps, failed: make(chan error, 1)}
		a.l.cfg.Steps = gate
		a.l.scanAndGate(ctx, &a.result)
		a.l.examinations.Wait()
		a.l.cfg.Steps = gate.Steps
		select {
		case err := <-gate.failed:
			o.Barrier = "gate-error"
			o.Queued = a.l.pendingCompletions()
			return o, err
		default:
			o.Barrier = "gate-queued"
		}
	case "consume-gate", "consume-land":
		var stop string
		o.Consumed, stop, err = a.l.drainCompletionsCount(ctx, &a.result)
		if stop != "" || err != nil {
			return o, fmt.Errorf("completion: %s / %v", stop, err)
		}
		o.Barrier = "gate-consumed"
		if act.Op == "consume-land" {
			o.Barrier = "land-consumed"
		}
	case "publish-exit":
		pid, output, err := publishReceiptOutput(ctx, a.p, a.tools)
		facts.PublisherOutput = output
		if err != nil {
			var marshalErr error
			o.Facts, marshalErr = json.Marshal(facts)
			return o, errors.Join(err, marshalErr)
		}
		facts.Publisher = strconv.Itoa(pid)
		o.Barrier = "child-exited"
	case "replace":
		a.l = a.p.recoveryLandingLoop(t, a.tools)
		a.l.cfg.Steps = &receiptReplacement{receiptRestartSteps: receiptRestartSteps{Steps: a.l.cfg.Steps, p: a.p, t: t}}
		o.Barrier = "replaced"
	case "reap":
		facts.Reaped, err = a.l.reapDeadAndExpired(ctx, a.l.cfg.Now(), nil)
		o.Barrier = "reaped"
	case "reconcile-pending", "reconcile-final":
		err = a.l.reconcileLandedItems(ctx, a.l.cfg.Now())
		o.Barrier = "reconciled-pending"
		if act.Op == "reconcile-final" {
			o.Barrier = "reconciled-final"
		}
	case "scan-land":
		a.l.scanAndLand(ctx, &a.result)
		o.Barrier = "land-queued"
	default:
		return o, fmt.Errorf("unknown receipt action %q", act.Op)
	}
	if err != nil {
		return o, err
	}
	return a.observe(ctx, o, facts)
}

// scanAndLand runs synchronously. Count calls, not receipts or consumed
// results: a second invocation could reuse a receipt without publishing.
type receiptReplacement struct {
	receiptRestartSteps
	calls int
}

func (s *receiptReplacement) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	s.calls++
	return s.Steps.Land(ctx, c)
}

type receiptGateObserver struct {
	Steps
	failed chan error
}

func (g receiptGateObserver) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	out, err := g.Steps.Gate(ctx, c)
	if err != nil {
		select {
		case g.failed <- err:
		default:
		}
	}
	return out, err
}

func publishReceipt(ctx context.Context, p pendingTerminalFixture, tools string) (int, error) {
	pid, _, err := publishReceiptOutput(ctx, p, tools)
	return pid, err
}

func publishReceiptOutput(ctx context.Context, p pendingTerminalFixture, tools string) (int, []byte, error) {
	f := p.f
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestResumeReceiptPublisher$")
	cmd.Env = append(append(os.Environ(), fixedGitDates...),
		"TILLR_DRAIN_SKIP_EAGER_BINS=1",
		"TILLR_TEST_RECEIPT_ROOT="+f.root,
		"TILLR_TEST_RECEIPT_STORE="+f.storePath,
		"TILLR_TEST_RECEIPT_LANES="+f.laneRoot,
		"TILLR_TEST_RECEIPT_RUN="+p.runID,
		"TILLR_TEST_RECEIPT_TOOLS="+tools)
	var out bytes.Buffer
	if err := runReceiptPublisher(cmd, &out); err != nil {
		return 0, out.Bytes(), fmt.Errorf("publish: %w / %s", err, out.String())
	}
	// cmd.Process is the supervisor. The examiner must be the publisher
	// itself, not the process that waited for it or an ID read from the store.
	for line := range strings.Lines(out.String()) {
		if raw, ok := strings.CutPrefix(strings.TrimSpace(line), receiptPublisherPrefix); ok {
			pid, err := strconv.Atoi(raw)
			if err == nil && pid > 1 && pid != cmd.Process.Pid {
				return pid, out.Bytes(), nil
			}
			break
		}
	}
	return 0, out.Bytes(), fmt.Errorf("missing publisher PID: %s", out.String())
}

const receiptPublisherPrefix = "receipt-publisher-pid="

// The step supervisor adopts and reaps the entire command tree on exit or
// cancellation. It owns the publisher's Wait; this call waits for the supervisor.
func runReceiptPublisher(cmd *exec.Cmd, output io.Writer) error {
	cmd.Stdout, cmd.Stderr = output, output
	return runSupervisedTree(cmd)
}

type receiptCandidate struct {
	Item string `json:"item_id"`
	Lane string `json:"lane_id"`
	Run  string `json:"run_id"`
	Base string `json:"base_sha"`
	Head string `json:"head_sha"`
}
type receiptGate struct {
	Verdict string `json:"verdict_id"`
	Base    string `json:"base_sha"`
	Tree    string `json:"tree_sha"`
	Result  string `json:"result"`
}
type receiptLanding struct {
	ID      string `json:"landing_id"`
	Item    string `json:"item_id"`
	Run     string `json:"run_id"`
	Verdict string `json:"verdict_id"`
	Result  string `json:"result"`
	Base    string `json:"base_sha"`
	Head    string `json:"head_sha"`
	After   string `json:"trunk_after"`
	Gated   string `json:"gated_tree"`
	Landed  string `json:"landed_tree"`
}
type receiptVerdict struct {
	Item      string   `json:"item_id"`
	Criterion string   `json:"criterion_id"`
	Hash      string   `json:"criterion_hash"`
	Verdict   string   `json:"verdict"`
	Evidence  []string `json:"evidence"`
	Head      string   `json:"evaluated_head"`
}
type receiptFacts struct {
	PublisherOutput                                  []byte   `json:",omitempty"`
	EventPayloads                                    [][]byte `json:",omitempty"`
	Offered, Served                                  []string
	CanAct                                           map[string][]string
	Workflow, Removed, AppliedWorkflow               bool
	LoopTime, Root, Coordinator                      string
	Run, RunItem, RunLane, RunState, EndCause        string
	ExitCode                                         *int
	Runs, Dispatches, Gates, Lands                   int
	ReplacementLandCalls                             *int
	Resumed                                          bool
	ResumeRun                                        string
	Pending, Done, Orphaned, Gated, Eligible, Reaped bool
	PendingRun, Base, Examiner, Publisher            string
	Candidate                                        receiptCandidate
	Tree, Tip, TipTree                               string
	Candidates                                       []receiptCandidate
	Releases                                         []laneReleased
	Gate                                             []receiptGate
	Rows, Publications, Verdicts, Landed             int
	Row                                              receiptLanding
	Publication                                      receiptLanding
	Criterion, Hash, CriterionState                  string
	Verdict                                          receiptVerdict
}

func receiptEvent(e event.Event) bool {
	switch e.Kind {
	case dispatchStartedKind, loopOrphanedKind, examinationDoneKind, run.ResumeKind, candidateReadyKind, candidateGatedKind, GateVerdictKind, laneReleasedKind, "land.landing", "item.verdict":
		return true
	}
	return false
}

func (a *receiptAdapter) observe(ctx context.Context, o dst.Observation, b receiptFacts) (dst.Observation, error) {
	if o.Plan.Status == "" {
		o.Plan.Status = "not-requested"
	}
	o.LogicalTime = a.steps.at.Format(time.RFC3339Nano)
	o.Delivery = "manual-scan"
	o.Queued = a.l.pendingCompletions()
	b.Gates, b.Lands, b.Landed = a.steps.gates, a.steps.lands, a.result.Landed
	if replacement, ok := a.l.cfg.Steps.(*receiptReplacement); ok {
		calls := replacement.calls
		b.ReplacementLandCalls = &calls
		// This loop returned from the call and still owns the recovery
		// methods and completion queue. The publisher has exited.
		b.Served = []string{"replacement"}
		b.CanAct = map[string][]string{"item-a": {"replacement"}}
	}
	b.LoopTime = a.l.cfg.Now().Format(time.RFC3339Nano)
	b.Root = a.p.f.root
	b.Coordinator = strconv.Itoa(os.Getpid())
	var err error
	o.Snapshot, err = a.cursor.Capture(ctx, a.p.f.storePath, []string{"item-a"}, []string{"lane-1"}, receiptEvent, func(r *store.Reader, events []event.Event) error {
		works, err := readPending(r)
		if err != nil {
			return err
		}
		if w := works["item-a"]; w != nil {
			b.Pending, b.Done, b.Orphaned, b.Gated, b.Base = true, w.Done, w.Orphaned, w.Gated, w.BaseSHA
			b.Eligible = isCandidateLandEligible(w, a.p.runID)
			if w.Decision.RunRequest != nil {
				b.PendingRun = w.Decision.RunRequest.RunID
			}
			if w.Examiner != nil {
				b.Examiner = strconv.Itoa(w.Examiner.PID)
			}
			if c := w.Candidate; c != nil {
				b.Candidate = receiptCandidate{c.ItemID, c.LaneID, c.RunID, c.BaseSHA, c.HeadSHA}
			}
		}
		return b.read(r, events)
	})
	if err != nil {
		return o, err
	}
	if o.Barrier == "" {
		// Dispatch and resume return after the real run face finishes. Observe
		// the segment result rather than inferring it from the selected script.
		o.Barrier = "finished"
		if b.EndCause == run.EndSignal {
			o.Barrier = "interrupted"
		}
	}
	if o.Queued != 1 && (o.Barrier == "gate-queued" || o.Barrier == "land-queued") {
		o.Barrier = "scan-returned"
	}
	if b.Candidate.Head != "" {
		if b.Tree, err = runGitContext(ctx, a.p.f.root, "rev-parse", b.Candidate.Head+"^{tree}"); err != nil {
			return o, err
		}
	}
	if b.Tip, err = runGitContext(ctx, a.p.f.root, "rev-parse", TrunkRef); err != nil {
		return o, err
	}
	if b.TipTree, err = runGitContext(ctx, a.p.f.root, "rev-parse", b.Tip+"^{tree}"); err != nil {
		return o, err
	}
	a.previousBarrier = o.Barrier
	o.Facts, err = json.Marshal(b)
	return o, err
}

func (b *receiptFacts) read(r *store.Reader, events []event.Event) error {
	var text string
	if err := r.QueryRow(`SELECT criterion_id,text,state FROM item_criteria WHERE item_id='item-a'`).Scan(&b.Criterion, &text, &b.CriterionState); err != nil {
		return err
	}
	b.Hash = item.CriterionHash(text)
	if err := r.QueryRow(`SELECT
 (SELECT count(*) FROM runs),
 (SELECT count(*) FROM events WHERE kind=?),
 (SELECT count(*) FROM landings),
 (SELECT count(*) FROM events WHERE kind='land.landing'),
 (SELECT count(*) FROM events WHERE kind='item.verdict')`, dispatchStartedKind).Scan(&b.Runs, &b.Dispatches, &b.Rows, &b.Publications, &b.Verdicts); err != nil {
		return err
	}
	if b.Runs == 1 {
		if err := r.QueryRow(`SELECT run_id,item_id,lane_id,state,exit_code,coalesce(end_cause,'') FROM runs`).
			Scan(&b.Run, &b.RunItem, &b.RunLane, &b.RunState, &b.ExitCode, &b.EndCause); err != nil {
			return err
		}
	}
	if b.Rows == 1 {
		l := &b.Row
		if err := r.QueryRow(`SELECT landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_after,gated_tree,landed_tree FROM landings`).Scan(&l.ID, &l.Item, &l.Run, &l.Verdict, &l.Result, &l.Base, &l.Head, &l.After, &l.Gated, &l.Landed); err != nil {
			return err
		}
	}
	for _, e := range events {
		b.EventPayloads = append(b.EventPayloads, bytes.Clone(e.Payload))
		var payload any
		switch e.Kind {
		case candidateReadyKind, candidateGatedKind:
			b.Candidates = append(b.Candidates, receiptCandidate{})
			payload = &b.Candidates[len(b.Candidates)-1]
		case GateVerdictKind:
			b.Gate = append(b.Gate, receiptGate{})
			payload = &b.Gate[len(b.Gate)-1]
		case laneReleasedKind:
			b.Releases = append(b.Releases, laneReleased{})
			payload = &b.Releases[len(b.Releases)-1]
		case "land.landing":
			payload = &b.Publication
		case "item.verdict":
			payload = &b.Verdict
		default:
			continue
		}
		if err := json.Unmarshal(e.Payload, payload); err != nil {
			return err
		}
	}
	return nil
}

// Validate raw identities before projection. A fresh commit or process may
// have a different name, but it must have the same references and successors.
func projectReceipt(a dst.Aliases, raw json.RawMessage) (json.RawMessage, error) {
	var b receiptFacts
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	// Keep raw child output and event bytes for diagnosis. Compare their
	// decoded witnesses below, not temporary paths, process IDs or timestamps.
	b.PublisherOutput, b.EventPayloads = nil, nil
	runID := func(id string) string { return a.Name("run", id) }
	git := func(sha string) string { return a.Name("git", sha) }
	b.Coordinator = a.Name("pid", b.Coordinator)
	b.Publisher = a.Name("pid", b.Publisher)
	b.Examiner = a.Name("pid", b.Examiner)
	v := &b.Verdict
	if len(v.Evidence) > 0 && v.Evidence[0] == filepath.Join(RunDir(b.Root, b.Run), GateVerdictRecord) {
		v.Evidence[0] = filepath.Join(RunDir("repo", runID(b.Run)), GateVerdictRecord)
	}
	b.Root = ""
	for i, ref := range v.Evidence {
		switch {
		case ref == "run:"+b.Run:
			v.Evidence[i] = "run:" + runID(b.Run)
		case ref == "head:"+b.Candidate.Head:
			v.Evidence[i] = "head:" + git(b.Candidate.Head)
		}
	}
	v.Head = git(v.Head)
	b.Run, b.PendingRun, b.ResumeRun = runID(b.Run), runID(b.PendingRun), runID(b.ResumeRun)
	b.Base, b.Tip, b.TipTree, b.Tree = git(b.Base), git(b.Tip), git(b.TipTree), git(b.Tree)
	candidate := func(c *receiptCandidate) { c.Run, c.Base, c.Head = runID(c.Run), git(c.Base), git(c.Head) }
	candidate(&b.Candidate)
	for i := range b.Candidates {
		candidate(&b.Candidates[i])
	}
	for i, g := range b.Gate {
		b.Gate[i].Base, b.Gate[i].Tree = git(g.Base), git(g.Tree)
	}
	for _, l := range []*receiptLanding{&b.Row, &b.Publication} {
		l.ID, l.Run = a.Name("landing", l.ID), runID(l.Run)
		l.Base, l.Head, l.After, l.Gated, l.Landed = git(l.Base), git(l.Head), git(l.After), git(l.Gated), git(l.Landed)
	}
	return json.Marshal(b)
}

func checkReceipt(c dst.Case, turns []dst.Turn) []dst.Finding {
	t := turns[len(turns)-1]
	op := t.Action.Op
	var first, ready, published, b receiptFacts
	var history, wantHistory []string
	settled, gated, landed := false, false, false
	missing := func(code, why string) []dst.Finding {
		return []dst.Finding{{Code: code, Outcome: "unverified", Reason: why}}
	}
	for _, turn := range turns {
		var facts receiptFacts
		if err := json.Unmarshal(turn.Facts, &facts); err != nil {
			return missing("receipt.facts", err.Error())
		}
		b = facts
		switch turn.Action.Op {
		case "dispatch":
			first = b
		case "examine-first", "scan-land":
			wantHistory = append(wantHistory, examinationDoneKind)
			if turn.Action.Op == "scan-land" {
				landed = true
			}
		case "resume":
			wantHistory = append(wantHistory, run.ResumeKind)
		case "settle":
			ready = b
			settled = true
			wantHistory = append(wantHistory, candidateReadyKind)
		case "gate":
			gated = true
			wantHistory = append(wantHistory, candidateGatedKind)
		case "publish-exit":
			published = b
		}
		for _, e := range turn.Events {
			switch e.Kind {
			case examinationDoneKind, run.ResumeKind, candidateReadyKind, candidateGatedKind:
				history = append(history, e.Kind)
			}
		}
	}
	if len(turns) == len(c.Actions) && op != "reconcile-final" {
		return missing("receipt.completion", "schedule ended before final reconciliation")
	}
	plan := turns[0].Plan
	if plan.Status != "selected" || plan.Run == "" {
		return missing("receipt.attempt", "missing initial plan: "+plan.Status)
	}
	if len(t.Lanes) != 1 || !t.Lanes[0].Found {
		return missing("receipt.lease", "missing lane witness")
	}
	if len(t.Items) != 1 || t.Items[0].ID != "item-a" {
		return missing("receipt.pending", "missing item")
	}
	var checks []dst.Finding
	require := func(code string, ok bool, reason string) {
		finding := dst.Finding{Code: code, Outcome: "pass"}
		if !ok {
			finding.Outcome = "safety"
			finding.Reason = reason
		}
		checks = append(checks, finding)
	}
	id := plan.Run
	attempt := plan.Item == "item-a" && plan.Lane == "lane-1" && plan.Action == ActionDispatch &&
		first.Workflow && first.Removed && !first.AppliedWorkflow &&
		b.Runs == 1 && b.Dispatches == 1 && b.Run == id && b.RunItem == plan.Item && b.RunLane == plan.Lane &&
		b.Pending && b.PendingRun == id && !b.Orphaned && b.Base == first.Base && b.Base == first.Tip &&
		b.Gates == 0 && b.Lands == 0
	for _, e := range t.Events {
		if e.Kind == "land.landing" || e.Kind == "item.verdict" {
			attempt = attempt && e.ObjectType == "item" && e.Object == plan.Item
		} else {
			attempt = attempt && e.ObjectType == "run" && e.Object == id && e.Kind != loopOrphanedKind
		}
	}
	attempt = attempt && b.Done == (op == "examine-first" || op == "advance" || landed)
	if op == "dispatch" || op == "resume" {
		interrupted := op == "dispatch" && t.Action.Arg == "resume"
		attempt = attempt && b.RunState == run.StateExited && b.ExitCode != nil && (*b.ExitCode != 0) == interrupted && (b.EndCause == run.EndSignal) == interrupted
	}
	if op == "resume" {
		attempt = attempt && b.Resumed && b.ResumeRun == id && !b.Done
	}
	wantTime := turns[0].LogicalTime
	if slices.ContainsFunc(turns, func(turn dst.Turn) bool { return turn.Action.Op == "advance" }) {
		start, err := time.Parse(time.RFC3339Nano, wantTime)
		if err != nil {
			return missing("receipt.attempt", "clock")
		}
		wantTime = start.Add(time.Second).Format(time.RFC3339Nano)
	}
	require("receipt.attempt", attempt && t.LogicalTime == wantTime && b.LoopTime == first.LoopTime, "wrong plan, workflow override, run, segment or clock")

	candidateOK := b.Gated == gated && b.Candidate == (receiptCandidate{})
	if settled {
		cand := ready.Candidate
		candidateOK = b.Gated == gated && cand.Run == id && cand.Item == plan.Item && cand.Lane == plan.Lane &&
			cand.Base == first.Base && cand.Head != "" && cand.Head != cand.Base && ready.Tree != "" && b.Candidate == cand && b.Tree == ready.Tree
	}
	if op == "settle" || op == "gate" {
		candidateOK = candidateOK && slices.Equal(b.Candidates, []receiptCandidate{ready.Candidate})
	} else {
		candidateOK = candidateOK && len(b.Candidates) == 0
	}
	if op == "gate" {
		candidateOK = candidateOK && slices.Equal(b.Gate, []receiptGate{{"fixture-verdict", first.Base, ready.Tree, "pass"}})
	} else {
		candidateOK = candidateOK && len(b.Gate) == 0
	}
	if op == "consume-gate" {
		want := []string{candidateReadyKind, candidateGatedKind}
		if c.Inputs[0] == "resume" {
			want = append([]string{examinationDoneKind, run.ResumeKind}, want...)
		}
		candidateOK = candidateOK && slices.Equal(history, want)
	}
	require("receipt.candidate", candidateOK && slices.Equal(history, wantHistory), "candidate, gate evidence or segment history changed")

	publicationOK := b.Rows == 0 && b.Publications == 0 && b.Tip == first.Base
	if published.Publisher != "" {
		l := published.Publication
		publicationOK = b.Rows == 1 && b.Publications == 1 && l.ID != "" && l == b.Row &&
			l.Item == plan.Item && l.Run == id && l.Verdict == "fixture-verdict" && l.Result == "landed" &&
			l.Base == first.Base && l.Head == ready.Candidate.Head && l.After == b.Tip && b.Tip != first.Base &&
			l.Gated == ready.Tree && l.Landed == ready.Tree && b.TipTree == ready.Tree
	}
	require("receipt.publication", publicationOK, "landing count, row, event, tip or tree mismatch")

	lane := t.Lanes[0]
	leaseOK := lane.ID == plan.Lane && lane.Until == nil
	if op == "publish-exit" || op == "replace" {
		leaseOK = leaseOK && published.Publisher != "" && published.Publisher != b.Coordinator && b.Examiner == published.Publisher &&
			lane.State == run.LaneStateLeased && lane.Retention == run.LaneRetentionLeased && lane.Owner != nil && *lane.Owner == id
	} else {
		leaseOK = leaseOK && lane.State == run.LaneStateIdle && lane.Owner == nil
	}
	if op == "reap" {
		leaseOK = leaseOK && b.Reaped && len(b.Releases) > 0 && b.Releases[len(b.Releases)-1] == (laneReleased{LaneID: plan.Lane, Cause: laneReleaseReap})
	}
	require("receipt.lease", leaseOK, "examiner, owner, lease or release cause mismatch")

	pendingOK := t.Items[0].State == StateInQueue && b.Verdicts == 0
	if op == "reap" || op == "reconcile-pending" {
		pendingOK = pendingOK && !b.Done && b.Examiner == "" && b.Eligible
	}
	if landed {
		pendingOK = t.Items[0].State == StateLanded && b.Verdicts == 1 && b.CriterionState == "done" && b.Done
		if op == "scan-land" {
			v := b.Verdict
			pendingOK = pendingOK && v.Item == plan.Item && v.Criterion == first.Criterion && v.Hash == first.Hash &&
				v.Verdict == "done" && v.Head == ready.Candidate.Head &&
				slices.Equal(v.Evidence, []string{filepath.Join(RunDir(b.Root, id), GateVerdictRecord), "run:" + id, "head:" + ready.Candidate.Head})
		}
	}
	require("receipt.pending", pendingOK, "item state, eligibility or verdict evidence mismatch")
	if t.Action.Actor == "replacement" && b.ReplacementLandCalls == nil {
		return missing("receipt.reuse", "missing replacement Land count")
	}
	require("receipt.reuse", b.ReplacementLandCalls == nil || *b.ReplacementLandCalls == 0, "replacement invoked Land despite the receipt")
	queued, consumed, count := 0, 0, 0
	if op == "gate" || op == "scan-land" {
		queued = 1
	}
	if op == "consume-gate" || op == "consume-land" {
		consumed = 1
	}
	if op == "consume-land" || op == "reconcile-final" {
		count = 1
	}
	require("receipt.completion", t.Queued == queued && t.Consumed == consumed && b.Landed == count, "wrong completion count or landed result")
	return append(checks, receiptProgress(c, t, plan, b, checks))
}

func receiptProgress(c dst.Case, t dst.Turn, plan dst.Plan, b receiptFacts, safety []dst.Finding) dst.Finding {
	f := dst.Finding{Code: "receipt.progress", Outcome: "pass", Reason: "before recovery"}
	if t.Action.Round == 0 {
		return f
	}
	next := receiptEnabled(t.Observation)
	p := dst.Progress{Round: t.Action.Round, Bound: c.RecoveryRounds, Goals: c.Goals, PlanRequired: []string{"item-a"},
		Offered: b.Offered, Served: b.Served, CanAct: b.CanAct, Safety: safety, Observed: map[string]dst.ProgressItem{}}
	for _, item := range t.Items {
		p.Observed[item.ID] = dst.ProgressItem{State: item.State, Plan: plan, Next: next}
	}
	if next == nil {
		p.BlockedScript = "unsupported barrier: " + t.Barrier
	}
	f.Reason = dst.CheckProgress(p)
	if f.Reason != "pass" && f.Reason != "continue" {
		f.Outcome = f.Reason
	}
	return f
}

// Mutate copies of real observations, never the fixture or the saved trace.
func testReceiptControls(t *testing.T, r dst.Result) {
	t.Helper()
	for _, tc := range []struct {
		op, code string
		change   func(*receiptFacts)
	}{
		{"gate", "receipt.candidate", func(b *receiptFacts) { b.Gate[0].Tree = b.Base }},
		{"publish-exit", "receipt.publication", func(b *receiptFacts) { b.Publication.Run = "another-run" }},
		{"replace", "receipt.lease", func(b *receiptFacts) { b.Examiner = b.Coordinator }},
		{"reconcile-pending", "receipt.pending", func(b *receiptFacts) { b.Verdicts++ }},
		{"scan-land", "receipt.reuse", func(b *receiptFacts) {
			if b.Rows != 1 || b.Publications != 1 {
				t.Fatal("reuse control needs one publication")
			}
			one := 1
			b.ReplacementLandCalls = &one
		}},
		{"scan-land", "receipt.pending", func(b *receiptFacts) { b.Verdict.Evidence[1] = "run:another-run" }},
		{"reconcile-final", "receipt.publication", func(b *receiptFacts) { b.Rows++ }},
	} {
		i := slices.IndexFunc(r.Turns, func(turn dst.Turn) bool { return turn.Action.Op == tc.op })
		if i < 0 {
			t.Fatalf("missing %s", tc.op)
		}
		prefix := slices.Clone(r.Turns[:i+1])
		var b receiptFacts
		if err := json.Unmarshal(prefix[i].Facts, &b); err != nil {
			t.Fatal(err)
		}
		tc.change(&b)
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		prefix[i].Facts = raw
		checks := checkReceipt(r.Case, prefix)
		n := slices.IndexFunc(checks, func(f dst.Finding) bool { return f.Outcome != "pass" })
		if n < 0 || checks[n].Code != tc.code || checks[n].Outcome != "safety" {
			t.Fatalf("%s control at turn %d: want %s, got %+v", tc.op, i+1, tc.code, checks)
		}
		t.Logf("%s control at turn %d: %s", tc.op, i+1, tc.code)
	}
}

func TestDSTReceiptPublisherError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, _ := passFixture(t, "item-a")
	p := pendingTerminalFixture{f: f, runID: "no-such-run"}
	if pid, err := publishReceipt(ctx, p, ""); pid != 0 || err == nil || !strings.Contains(err.Error(), "land claim: false") {
		t.Fatalf("wanted failed child claim, got %d / %v", pid, err)
	}
}

func TestDSTReceiptMissingPlan(t *testing.T) {
	for _, status := range []string{"missing-row", "missing-request"} {
		t.Run(status, func(t *testing.T) {
			a := &receiptAdapter{t: t, fixture: receiptCase("ordinary"), plans: func(t *testing.T, l *Loop) []plannedApplication {
				if status == "missing-row" {
					return nil
				}
				l.cfg.Lanes = nil
				return mustPlan(t, l)
			}}
			r := dst.Replay(t.Context(), receiptCase("ordinary"), a, receiptEnabled, checkReceipt)
			if r.Outcome != "unverified" || r.Code != "receipt.attempt" || r.Turn != 1 || len(r.Turns) != 1 || r.Turns[0].Plan.Status != status {
				t.Fatalf("wanted unverified receipt.attempt at turn 1, got %+v", r)
			}
			var b receiptFacts
			if err := json.Unmarshal(r.Turns[0].Facts, &b); err != nil || b.Dispatches != 0 || b.Runs != 0 {
				t.Fatalf("missing plan dispatched: %+v / %v", b, err)
			}
		})
	}
}

type badReceiptTree struct{ Steps }

func (s badReceiptTree) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	c.HeadSHA = "missing-receipt-head"
	return s.Steps.Gate(ctx, c)
}

type brokenReceiptGate struct{ *receiptAdapter }

func (a brokenReceiptGate) Step(ctx context.Context, act dst.Action) (dst.Observation, error) {
	if act.Op == "gate" {
		a.l.cfg.Steps = badReceiptTree{a.l.cfg.Steps}
	}
	return a.receiptAdapter.Step(ctx, act)
}

func TestDSTReceiptGateLookupError(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	a := brokenReceiptGate{&receiptAdapter{t: t, fixture: receiptCase("ordinary"), tools: buildRecoveryLandingTools(t), runner: continuationRunBin(t)}}
	r := dst.Replay(ctx, receiptCase("ordinary"), a, receiptEnabled, checkReceipt)
	if r.Outcome != "driver" || r.Turn != 3 || len(r.Turns) != 3 || !strings.Contains(r.Reason, "gate tree") || r.Turns[2].Queued != 1 {
		t.Fatalf("want joined gate tree error with one completion at turn 3; got %s/%s at %d: %s", r.Outcome, r.Code, r.Turn, r.Reason)
	}
	cancel()
	if _, err := a.l.cfg.Steps.Gate(ctx, Candidate{Worktree: a.p.f.root}); !errors.Is(err, context.Canceled) {
		t.Fatalf("gate tree lookup ignored cancellation: %v", err)
	}
}

func TestDSTReceiptPublisherCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if err := r.SetReadDeadline(time.Now().Add(hangGuard)); err != nil {
		t.Fatal(err)
	}
	// The descendant holds no output pipe open: waiting on the publisher alone
	// would return while this process could still be using the checkout.
	cmd := exec.CommandContext(ctx, "sh", "-c", `sleep 600 </dev/null >/dev/null 2>&1 & echo $!; wait`)
	done := make(chan error, 1)
	go func() { done <- runReceiptPublisher(cmd, w); w.Close(); close(done) }()
	defer func() { cancel(); <-done }()
	var pid int
	if _, err := fmt.Fscan(r, &pid); err != nil {
		t.Fatal(err)
	}
	if !proctest.Alive(t, pid) {
		t.Fatalf("descendant %d was not live before cancellation", pid)
	}
	defer func() {
		if !procExited(pid) {
			proctest.Kill(t, pid)
		}
	}()
	cancel()
	if err := <-done; err == nil {
		t.Fatal("publisher ignored cancellation")
	}
	if !procExited(pid) {
		t.Fatalf("publisher returned with live descendant %d", pid)
	}
}
func TestDSTReceiptCase(t *testing.T) {
	for _, name := range []string{"ordinary", "resume"} {
		c := receiptCase(name)
		c.ID = "not-a-fixture-name"
		if err := validateReceiptCase(c); err != nil {
			t.Fatal(err)
		}
		c.Actions[len(c.Actions)-1].Round--
		if validateReceiptCase(c) == nil {
			t.Fatal("accepted wrong final round")
		}
	}
	if receiptEnabled(dst.Observation{Barrier: "scan-returned"}) != nil || receiptEnabled(dst.Observation{Barrier: "reconciled-final"}) == nil {
		t.Fatal("unsupported barrier confused with observed quiescence")
	}
}

func testReceiptProgressControls(t *testing.T, r dst.Result) {
	t.Helper()
	i := slices.IndexFunc(r.Turns, func(turn dst.Turn) bool { return turn.Action.Op == "reconcile-pending" })
	if i < 0 {
		t.Fatal("missing first reconciliation")
	}
	turn := r.Turns[i]
	var b receiptFacts
	if err := json.Unmarshal(turn.Facts, &b); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.Offered, []string{"replacement"}) || !slices.Equal(b.Served, b.Offered) || !slices.Equal(b.CanAct["item-a"], b.Offered) {
		t.Fatal("missing replacement round evidence")
	}
	for _, tc := range []struct {
		name, want string
		change     func(*receiptFacts)
	}{
		{"missing roster", "unverified", func(b *receiptFacts) { b.Offered = nil }},
		{"served without offer", "unverified", func(b *receiptFacts) { b.Offered = []string{} }},
		{"unserved", "unverified", func(b *receiptFacts) { b.Served = []string{} }},
		{"missing capability", "unverified", func(b *receiptFacts) { b.CanAct = nil }},
		{"no capable mover", "progress", func(b *receiptFacts) { b.CanAct = map[string][]string{"item-a": {}} }},
	} {
		changed := b
		tc.change(&changed)
		if f := receiptProgress(r.Case, turn, r.Turns[0].Plan, changed, nil); f.Outcome != tc.want {
			t.Fatalf("%s: got %+v, want %s", tc.name, f, tc.want)
		}
	}
	turn.Barrier = "unsupported"
	if f := receiptProgress(r.Case, turn, r.Turns[0].Plan, b, nil); f.Outcome != "unverified" {
		t.Fatalf("unsupported barrier: %+v", f)
	}
	turn.Barrier = "reconciled-final"
	if f := receiptProgress(r.Case, turn, r.Turns[0].Plan, b, nil); f.Outcome != "progress" {
		t.Fatalf("quiescence before goal: %+v", f)
	}
}

func TestDSTReceiptReplayContract(t *testing.T) {
	for _, mutate := range []func(*dst.Case){
		func(c *dst.Case) { c.Scope = "default-workflow" },
		func(c *dst.Case) { c.Inputs[0] = "resume" },
		func(c *dst.Case) { c.Actions[0].Arg = "resume" },
		func(c *dst.Case) { c.Goals[0].State = StateInQueue },
		func(c *dst.Case) { c.Checks = c.Checks[:1] },
		func(c *dst.Case) { c.RecoveryRounds = 7 },
	} {
		c := receiptCase("ordinary")
		mutate(&c)
		resolved, err := dst.ResolveCase(c)
		if err != nil {
			t.Fatal(err)
		}
		if validateReceiptCase(resolved) == nil {
			t.Fatalf("accepted unsupported resolved case %+v", resolved)
		}
	}
	if validateReceiptDiff("dirty") == nil {
		t.Fatal("accepted a dirty marker without a diff identity")
	}
	digest := dst.Manifest{Revision: "original", Diff: strings.Repeat("a", 64)}
	upper := digest
	upper.Diff = strings.ToUpper(digest.Diff)
	if changedReceiptSource(digest, upper) {
		t.Fatal("equivalent diff hashes must use strict replay")
	}
	saved := dst.Manifest{Revision: "original", Diff: "clean"}
	for _, tc := range []struct {
		revision, diff string
		changed        bool
	}{
		{"original", "clean", false}, {"", "", false}, {"original", "", false}, {"repaired", "clean", true}, {"original", strings.Repeat("a", 64), true},
	} {
		current := dst.Manifest{Revision: tc.revision, Diff: tc.diff}
		if changedReceiptSource(saved, current) != tc.changed {
			t.Fatalf("wrong replay policy: %+v", tc)
		}
	}
}

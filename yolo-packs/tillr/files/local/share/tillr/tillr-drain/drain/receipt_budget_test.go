package drain

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// goShardTimeout is go-test-shards' DefaultShardTimeout: a shard with no test progress
// for this long is killed, taking every parked test in it down with it.
const goShardTimeout = 480 * time.Second

// receiptExecutionBudget bounds one executeReceipt run. replayReceipt runs two of them
// sequentially in one shard, so each must stay strictly under half of goShardTimeout.
const receiptExecutionBudget = 180 * time.Second

// ownedJoinGrace bounds how long a cancelled execution may take to join its owned work
// (active transitions) before teardown reports it and proceeds to join workers and examinations.
const ownedJoinGrace = 30 * time.Second

type receiptBudgetBlock struct {
	started      chan struct{}
	finished     chan struct{}
	startedOnce  sync.Once
	finishedOnce sync.Once
}

func (b *receiptBudgetBlock) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	b.startedOnce.Do(func() { close(b.started) })
	<-ctx.Done()
	b.finishedOnce.Do(func() { close(b.finished) })
	return run.Record{}, "", ctx.Err()
}

func TestReceiptBudgetsFitShardTimeout(t *testing.T) {
	if receiptExecutionBudget >= goShardTimeout/2 {
		t.Fatalf("receipt execution budget %s must be strictly below half of shard timeout %s", receiptExecutionBudget, goShardTimeout)
	}
	if worst := 2 * (receiptExecutionBudget + ownedJoinGrace); worst >= goShardTimeout {
		t.Fatalf("two receipt executions worst case %s, must be strictly under shard timeout %s", worst, goShardTimeout)
	}
}

var errFixtureRunRefused = errors.New("fixture: run refused")

// The refused item fails only after a sibling enters Run. The sibling stays in
// flight until its context ends and records its finish before returning.
type settleBudgetSteps struct {
	Steps
	refuse         string
	siblingStarted chan struct{}
	started        atomic.Int32
	finished       atomic.Int32
}

func (s *settleBudgetSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if req.ItemID == s.refuse {
		select {
		case <-s.siblingStarted:
			return run.Record{}, "", errFixtureRunRefused
		case <-ctx.Done():
			return run.Record{}, "", ctx.Err()
		}
	}
	if s.started.Add(1) == 1 && s.siblingStarted != nil {
		close(s.siblingStarted)
	}
	<-ctx.Done()
	s.finished.Add(1)
	return run.Record{}, "", ctx.Err()
}

// The loop must not return from settleContinuationWithin while owned work is still in flight:
// the expiring ctx cancels the run, and the run's finish is observed before the call returns.
func TestSettleContinuationWithinJoinsInFlightWork(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	steps := &settleBudgetSteps{Steps: l.cfg.Steps}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]', body_ref = ''`)
		return err
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var result LoopResult
	err := settleContinuationWithin(ctx, l, &result)
	if steps.started.Load() == 0 {
		t.Fatal("no owned run reached Steps.Run before the budget")
	}
	if err == nil {
		t.Fatal("settleContinuationWithin returned nil under an expired ctx")
	}
	if got := steps.finished.Load(); got != steps.started.Load() {
		t.Fatalf("returned with %d of %d in-flight runs finished", got, steps.started.Load())
	}
	if n := ownedActive(l); n != 0 {
		t.Fatalf("returned with %d owned transition(s) still active", n)
	}
}

// A sibling transition in flight when another owned transition fails must be cancelled and
// joined before the settlement returns, not abandoned.
func TestSettleContinuationWithinErrorJoinsSibling(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	steps := &settleBudgetSteps{Steps: l.cfg.Steps, refuse: "item-a", siblingStarted: make(chan struct{})}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["candidate.txt"]', body_ref = ''`)
		return err
	})
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	var result LoopResult
	err := settleContinuationWithin(ctx, l, &result)
	if ctx.Err() != nil || !errors.Is(err, errFixtureRunRefused) {
		t.Fatalf("settlement = %v (context: %v), want the run refusal before the hang guard", err, ctx.Err())
	}
	if got := steps.finished.Load(); got != steps.started.Load() {
		t.Fatalf("returned with %d of %d in-flight sibling runs finished", got, steps.started.Load())
	}
	if n := ownedActive(l); n != 0 {
		t.Fatalf("returned with %d owned transition(s) still active", n)
	}
}

// The execution budget must fire after Start, while the adapter's owned work is in flight, and
// executeReceiptWithin must not return until that work is cancelled and joined.
func TestExecuteReceiptReturnsAtItsBudget(t *testing.T) {
	c, err := dst.ResolveCase(receiptCase("ordinary"))
	if err != nil {
		t.Fatal(err)
	}
	block := &receiptBudgetBlock{started: make(chan struct{}), finished: make(chan struct{})}
	a := &receiptAdapter{t: t, tools: buildRecoveryLandingTools(t), runner: continuationRunBin(t), fixture: c, budgetBlock: block}
	const budget = 10 * time.Second
	r, _ := executeReceiptWithin(t, budget, a, c, receiptManifest(t), nil)
	if a.l == nil {
		t.Fatal("budget fired before Start built the loop")
	}
	select {
	case <-block.started:
	default:
		t.Fatal("execution returned before owned work reached the blocking step")
	}
	select {
	case <-block.finished:
	default:
		t.Fatal("execution returned before the blocked owned work observed cancellation")
	}
	if r.Outcome == "pass" {
		t.Fatalf("execution passed within %s; the budget did not bound it", budget)
	}
	if n := ownedActive(a.l); n != 0 {
		t.Fatalf("returned with %d owned transition(s) still active", n)
	}
}

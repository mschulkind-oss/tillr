package drain

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// handoffRows drains `queued` completions of one running item from a store that holds
// `history` finished runs' events, and answers the SQL rows the drain read.
func handoffRows(t *testing.T, history, queued, openItems int) int64 {
	t.Helper()
	ids := []string{"item-b"}
	for i := 0; i < openItems; i++ {
		ids = append(ids, fmt.Sprintf("item-c%04d", i))
	}
	f, l := passFixture(t, ids...)
	steps := &policyRunSteps{requests: make(chan run.Request, 4), release: make(chan struct{})}
	l.cfg.Steps = steps
	l.cfg.Lanes = []string{"lane-1"}
	l.completions = make(chan runCompletion, 16)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer close(steps.release)

	var result LoopResult
	if _, err := l.pass(ctx, &result); err != nil {
		t.Fatalf("pass: %v", err)
	}
	select {
	case <-steps.requests:
	case <-time.After(hangGuard):
		t.Fatal("item-b was not dispatched")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i := 0; i < history; i++ {
			if err := appendEffect(tx, examinationReleasedKind, fmt.Sprintf("run-old-%05d", i), nil, l.cfg.Now()); err != nil {
				return err
			}
		}
		return nil
	})
	enqueue := func(n int) {
		for i := 0; i < n; i++ {
			l.completions <- runCompletion{id: fmt.Sprintf("run-done-%d", i), itemID: "item-b", step: ActionSettle, fromExamineCoordinator: true}
		}
	}
	// A first drain warms the loop's incremental history fold, as the running loop's
	// earlier passes have; only the steady-state cost is the subject.
	enqueue(1)
	if _, _, err := l.drainCompletionsCount(ctx, &result); err != nil {
		t.Fatalf("warm drain: %v", err)
	}
	enqueue(queued)
	before := store.SQLRowsRead()
	if n, stop, err := l.drainCompletionsCount(ctx, &result); err != nil || stop != "" || n != queued {
		t.Fatalf("drainCompletionsCount = %d, %q, %v; want %d completions", n, stop, err, queued)
	}
	return store.SQLRowsRead() - before
}

// Finishing a run must cost the loop the same however much history the store holds,
// and however many completions are queued behind it: each handoff plans the whole
// queue, so a drain of N completions that handed off each took N plans (measured
// 2026-11-29: 46 completions, 627 seconds of one pass).
func TestFinishingRunsCostsNoMoreWithLargeStoreHistory(t *testing.T) {
	small := handoffRows(t, 10, 6, 0)
	large := handoffRows(t, 3000, 6, 0)
	one := handoffRows(t, 10, 1, 0)
	many := handoffRows(t, 10, 1, 60)
	t.Logf("rows read: 6 completions small history %d, large history %d; 1 completion %d; 1 completion with 60 more open items %d", small, large, one, many)
	if many > one+one/10 {
		t.Errorf("60 more open items cost %d rows to finish a run, %d without them", many, one)
	}
	if large > small+small/10 {
		t.Errorf("a large store history costs %d rows to finish 6 runs, a small one %d", large, small)
	}
	if small > one+one/10 {
		t.Errorf("6 queued completions cost %d rows, 1 completion %d: each queued completion plans again", small, one)
	}
}

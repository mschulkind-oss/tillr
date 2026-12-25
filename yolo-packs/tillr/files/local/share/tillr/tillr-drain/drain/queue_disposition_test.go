package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPublishQueueDispositionRetainsActualInputDuringConcurrentEvents(t *testing.T) {
	f, l := passFixture(t)
	appendEvent := func(kind string) int64 {
		t.Helper()
		var seq int64
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,payload) VALUES (1,?,'run','{}')`, kind); err != nil {
				return err
			}
			var err error
			seq, err = tx.Reader().EventHeadSeq()
			return err
		})
		return seq
	}
	storedSeq := func() int64 {
		t.Helper()
		var seq int64
		if err := l.readStore(t.Context(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT json_extract(payload, '$.input_seq') FROM queue_disposition WHERE singleton=1`).Scan(&seq)
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	initial := queueDispositionFromDecisions(nil, appendEvent("item.add"), l.cfg.Now())
	if err := l.publishQueueDisposition(t.Context(), initial); err != nil {
		t.Fatal(err)
	}
	p := queueDispositionFromDecisions(nil, appendEvent("run.allocate"), l.cfg.Now())
	appendEvent("drain.lane-released")
	appendEvent("run.finish")
	if err := l.publishQueueDisposition(t.Context(), p); err != nil || storedSeq() != p.InputSeq {
		t.Fatalf("lifecycle race did not retain plan input %d: got %d, err=%v", p.InputSeq, storedSeq(), err)
	}
	if err := l.publishQueueDisposition(t.Context(), initial); err != nil || storedSeq() != p.InputSeq {
		t.Fatalf("older snapshot overwrote newer input %d: got %d, err=%v", p.InputSeq, storedSeq(), err)
	}
	if err := l.readStore(t.Context(), func(r *store.Reader) error {
		_, seq, err := readiness.ReadQueueDisposition(r, nil)
		if seq != nil {
			t.Errorf("historical publication was certified as current: %d", *seq)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLoopPassRefreshesQueueDispositionWithoutDecisions(t *testing.T) {
	f, l := passFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,payload) VALUES (1,'run.progress','run','{}')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO queue_disposition (singleton,payload)
VALUES (1,'{"input_seq":0,"complete":false,"items":{}}')`)
		return err
	})
	if _, err := l.pass(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if err := l.readStore(t.Context(), func(r *store.Reader) error {
		_, seq, err := readiness.ReadQueueDisposition(r, nil)
		if seq == nil || *seq <= 0 {
			t.Errorf("empty pass did not publish a current disposition: %v", seq)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshQueueDispositionDoesNotRetryUnderSustainedChurn(t *testing.T) {
	var readsWithoutChurn int
	for _, churn := range []bool{false, true} {
		// Historical snapshots are only usable when they cover a requested item.
		f, l := passFixture(t, "item-a")
		reads := 0
		hook := func(time.Duration) {
			reads++
			if churn {
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES (1,'item.update','item','item-other','{}')`)
					return err
				})
			}
		}
		readPassPlansReadFinished.Store(&hook)
		err := l.refreshQueueDisposition(t.Context())
		readPassPlansReadFinished.Store(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !churn {
			readsWithoutChurn = reads
		} else if reads != readsWithoutChurn || reads == 0 {
			t.Fatalf("refresh read %d times under churn, want %d as without churn", reads, readsWithoutChurn)
		}
		if err := l.readStore(t.Context(), func(r *store.Reader) error {
			summary, seq, age, err := readiness.ReadQueueDispositionAt(r, []string{"item-a"}, l.cfg.Now())
			if seq == nil || (age != 0) != churn || summary.Total != 1 {
				t.Errorf("churn=%t: stored snapshot cursor=%v age=%v summary=%+v", churn, seq, age, summary)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// A dispatching pass and a settling pass each plan once. The snapshot that the
// plan publishes is not replaced by a refresh after the pass's own writes.
func TestLoopPassPlansOncePerDispatchAndSettlement(t *testing.T) {
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	finishRun := make(chan struct{})
	l.cfg.Steps = &stageLaunchTestSteps{
		store: f.storePath,
		onRun: func(run.Request) {
			select {
			case <-finishRun:
			case <-ctx.Done():
			}
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO queue_disposition (singleton,payload)
VALUES (1,'{"input_seq":0,"complete":true,"items":{}}')`)
		return err
	})
	var planReads atomic.Int32
	started := func() { planReads.Add(1) }
	planningPassStarted.Store(&started)
	defer planningPassStarted.Store(nil)
	result := &LoopResult{}
	pass := func() int32 {
		t.Helper()
		before := planReads.Load()
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
		return planReads.Load() - before
	}
	maxSeq := func(kind string) int64 {
		t.Helper()
		var seq int64
		if err := l.readStore(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE kind=?`, kind).Scan(&seq)
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	storedInput := func() int64 {
		t.Helper()
		var p readiness.QueueDisposition
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var raw string
			if err := r.QueryRow(`SELECT payload FROM queue_disposition WHERE singleton=1`).Scan(&raw); err != nil {
				return err
			}
			return json.Unmarshal([]byte(raw), &p)
		}); err != nil {
			t.Fatal(err)
		}
		if !p.Complete {
			t.Fatal("stored disposition is not complete")
		}
		return p.InputSeq
	}

	if n := pass(); n != 1 {
		t.Fatalf("dispatching pass planned %d times, want 1", n)
	}
	if got, alloc := storedInput(), maxSeq(run.AllocateKind); alloc == 0 || got >= alloc {
		t.Fatalf("dispatch snapshot input %d, want the plan's input before run.allocate at %d", got, alloc)
	}
	close(finishRun)
	worker := receiveHandoffCompletion(t, l)
	l.pushCompletion(worker)
	// Close the item externally so examination settles the finished run and
	// releases its lane without starting another attempt.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, "item-a", "done elsewhere", "owner", l.cfg.Now())
		return err
	})
	pass() // Takes the run completion and launches settlement.
	settlement := receiveHandoffCompletion(t, l)
	if settlement.step != ActionSettle {
		t.Fatalf("expected settlement, got %s", settlement.step)
	}
	l.pushCompletion(settlement)
	if n := pass(); n != 1 { // Takes the examination completion after it released the lane.
		t.Fatalf("settling pass planned %d times, want 1", n)
	}
	// The one plan of the settling pass runs after the lane release it reports.
	if got, released := storedInput(), maxSeq(laneReleasedKind); released == 0 || got < released {
		t.Fatalf("settling snapshot input %d, want the single plan to see %s at %d", got, laneReleasedKind, released)
	}
}

// A plan that overtaken by an item event is published with its own frontier and
// is not reported as current. No refresh runs after the pass to replace it.
func TestLoopPassPublishesPlanFrontierWhenItemChangesDuringPlanning(t *testing.T) {
	f, l := passFixture(t)
	var changed int64
	hook := func(time.Duration) {
		readPassPlansReadFinished.Store(nil)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,payload) VALUES (1,'item.update','item','{}')`); err != nil {
				return err
			}
			var err error
			changed, err = tx.Reader().EventHeadSeq()
			return err
		})
	}
	readPassPlansReadFinished.Store(&hook)
	defer readPassPlansReadFinished.Store(nil)
	if _, err := l.pass(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if err := l.readStore(t.Context(), func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM queue_disposition WHERE singleton=1`).Scan(&raw); err != nil {
			return err
		}
		var p readiness.QueueDisposition
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return err
		}
		_, seq, err := readiness.ReadQueueDisposition(r, nil)
		if changed == 0 || p.InputSeq >= changed {
			t.Errorf("snapshot input %d, want the plan's frontier before item event %d", p.InputSeq, changed)
		}
		if seq != nil {
			t.Errorf("snapshot overtaken by item event %d was reported as current: %d", changed, *seq)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// An idle loop publishes a current snapshot before it waits. A loop without an
// idle record neither plans nor takes planCollectionMu before its wait.
func TestIdleWaitPublishesCurrentSnapshotOnlyWhenIdle(t *testing.T) {
	for _, idle := range []bool{false, true} {
		_, l := passFixture(t)
		var planReads atomic.Int32
		started := func() { planReads.Add(1) }
		planningPassStarted.Store(&started)
		at := l.cfg.Now().UTC()
		if idle {
			// captureIdleState refuses this fixture, so hold a bare idle record: the
			// wait path only checks that one is held.
			l.setIdleState(&idlePlanState{nextExpiry: at.Add(time.Hour)})
		}
		requested := make(chan struct{}, 1)
		l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
			select {
			case requested <- struct{}{}:
			default:
			}
			return make(chan time.Time), func() {}
		}
		if !idle {
			// A refresh that wrongly ran here would block on this lock and never arm the timer.
			l.endedLanes.planCollectionMu.Lock()
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			stop, err := l.waitForTrigger(ctx, nil, at, &LoopResult{})
			if err == nil && stop != "" {
				err = context.Canceled
			}
			done <- err
		}()
		select {
		case <-requested:
		case <-time.After(hangGuard):
			t.Fatalf("idle=%t: wait did not arm the trigger timer", idle)
		}
		if !idle {
			l.endedLanes.planCollectionMu.Unlock()
		}
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("idle=%t: wait returned %v", idle, err)
		}
		planningPassStarted.Store(nil)
		if !idle {
			if n := planReads.Load(); n != 0 {
				t.Errorf("loop without an idle record planned %d times before its wait", n)
			}
			continue
		}
		if planReads.Load() == 0 {
			t.Fatal("idle loop did not plan before its wait")
		}
		if err := l.readStore(t.Context(), func(r *store.Reader) error {
			_, seq, err := readiness.ReadQueueDisposition(r, nil)
			if seq == nil {
				t.Error("idle loop waited on a snapshot that is not current")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// Publishing a 1,000-item result stays under 100ms; the fastest of 20 samples is
// compared so one loaded sample cannot fail it.
func TestPublishQueueDispositionThousandItemsFastestOfTwenty(t *testing.T) {
	_, l := passFixture(t)
	decisions := make([]Decision, 1000)
	for i := range decisions {
		decisions[i] = Decision{ItemID: fmt.Sprintf("item-%04d", i), Action: "dispatch"}
	}
	base := l.cfg.Now()
	fastest := time.Duration(1<<63 - 1)
	for i := range 20 {
		p := queueDispositionFromDecisions(decisions, 0, base.Add(time.Duration(i)*time.Millisecond))
		start := time.Now()
		if err := l.publishQueueDisposition(t.Context(), p); err != nil {
			t.Fatal(err)
		}
		fastest = min(fastest, time.Since(start))
	}
	if fastest >= 100*time.Millisecond {
		t.Errorf("fastest of 20 publications of 1,000 items took %v, want under 100ms", fastest)
	}
	if err := l.readStore(t.Context(), func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM queue_disposition WHERE singleton=1`).Scan(&raw); err != nil {
			return err
		}
		var p readiness.QueueDisposition
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return err
		}
		if len(p.Items) != 1000 {
			t.Errorf("stored %d items, want 1000", len(p.Items))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

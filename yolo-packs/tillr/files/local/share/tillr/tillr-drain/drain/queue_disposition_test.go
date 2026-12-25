package drain

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLoopPassRefreshesQueueDispositionAfterDispatchAndSettlement(t *testing.T) {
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
	result := &LoopResult{}
	pass := func() {
		t.Helper()
		if _, err := l.pass(ctx, result); err != nil {
			t.Fatal(err)
		}
	}
	assertCurrentAfter := func(kind string) {
		t.Helper()
		if err := l.readStore(ctx, func(r *store.Reader) error {
			var raw string
			if err := r.QueryRow(`SELECT payload FROM queue_disposition WHERE singleton=1`).Scan(&raw); err != nil {
				return err
			}
			var p readiness.QueueDisposition
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			var seq int64
			if err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE kind=?`, kind).Scan(&seq); err != nil {
				return err
			}
			current, err := readiness.QueueDispositionCurrent(r, p.InputSeq)
			if seq == 0 || p.InputSeq < seq || !p.Complete || !current {
				t.Errorf("after %s at %d: disposition input_seq=%d complete=%t current=%t", kind, seq, p.InputSeq, p.Complete, current)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	assertCurrentAfter(run.AllocateKind)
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
	pass() // Takes the examination completion after it released the lane.
	assertCurrentAfter(laneReleasedKind)
}

func TestPublishQueueDispositionDoesNotAdvanceStalePlan(t *testing.T) {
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
	p := queueDispositionFromPlans(nil, appendEvent("item.add"))
	telemetry := appendEvent("run.offer-check")
	if published, err := l.publishQueueDisposition(t.Context(), p); err != nil || !published || storedSeq() != telemetry {
		t.Fatalf("telemetry race did not publish at frontier %d: published=%t err=%v", telemetry, published, err)
	}
	appendEvent("item.update")
	if published, err := l.publishQueueDisposition(t.Context(), p); err != nil || published || storedSeq() != telemetry {
		t.Fatalf("item mutation advanced stale plan: published=%t err=%v", published, err)
	}
	latest := appendEvent("item.conflict")
	if _, err := l.pass(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	if got := storedSeq(); got < latest {
		t.Fatalf("fresh pass with identical classifications stored frontier %d before item conflict %d", got, latest)
	}
}

func TestLoopPassReplansQueueDispositionWhenItemChangesDuringPlanning(t *testing.T) {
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
		_, seq, err := readiness.ReadQueueDisposition(r, nil)
		if changed == 0 || seq == nil || *seq < changed {
			t.Errorf("same pass did not publish a fresh plan after item event %d: cursor %v", changed, seq)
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

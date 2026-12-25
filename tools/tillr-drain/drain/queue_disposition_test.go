package drain

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLoopPassRefreshesMigratedQueueDispositionBeforeDispatch(t *testing.T) {
	f, l := passFixture(t, "item-a")
	// The reopened, migrated store already holds a snapshot from an earlier pass.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO queue_disposition (singleton,payload)
VALUES (1,'{"input_seq":0,"complete":true,"items":{}}')`)
		return err
	})
	if d := decisionFor(t, l, "item-a").decision; d.Action != ActionDispatch {
		t.Fatalf("fixture did not offer a dispatch: %+v", d)
	}
	if _, err := l.pass(t.Context(), &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	s, err := store.OpenRead(t.Context(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(t.Context(), func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM queue_disposition WHERE singleton=1`).Scan(&raw); err != nil {
			return err
		}
		var p readiness.QueueDisposition
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return err
		}
		var claimSeq int64
		if err := r.QueryRow(`SELECT MIN(seq) FROM events WHERE kind='run.allocate'`).Scan(&claimSeq); err != nil {
			return err
		}
		if !p.Complete || !p.Items["item-a"].Runnable || p.InputSeq <= 0 || p.InputSeq >= claimSeq {
			t.Errorf("expected a refreshed runnable disposition before claim %d, got %+v", claimSeq, p)
		}
		_, seq, err := readiness.ReadQueueDisposition(r, []string{"item-a"})
		if seq != nil {
			t.Errorf("dispatch must invalidate the pre-claim disposition, got input seq %d", *seq)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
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

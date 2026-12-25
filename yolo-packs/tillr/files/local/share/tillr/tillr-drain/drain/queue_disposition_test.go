package drain

import (
	"encoding/json"
	"testing"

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

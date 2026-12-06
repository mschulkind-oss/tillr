package conditionhold_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

func TestKeysAndDetailNameEachConditionOnce(t *testing.T) {
	waits := []item.ConditionWait{{ItemID: "a", ConditionKey: "gpu driver loaded"}, {ItemID: "a", ConditionKey: "models present"}}
	if got := conditionhold.Keys(waits); !reflect.DeepEqual(got, []string{"gpu driver loaded", "models present"}) {
		t.Fatalf("keys = %v", got)
	}
	if got := conditionhold.Detail(waits); got != "gpu driver loaded, models present" {
		t.Fatalf("detail = %q", got)
	}
	if conditionhold.Held(map[string][]item.ConditionWait{"a": waits}, "b") || !conditionhold.Held(map[string][]item.ConditionWait{"a": waits}, "a") {
		t.Fatal("Held must be true only for an item with a wait")
	}
}

func TestLoadOnAStoreWithoutWaitsIsEmpty(t *testing.T) {
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "board.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		got, err := conditionhold.Load(r)
		if err != nil || len(got) != 0 {
			t.Fatalf("Load = %v, %v", got, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAnswerRefusesAnIdleKeyAndWritesNothing(t *testing.T) {
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "board.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = conditionhold.Answer(context.Background(), s, item.AnswerConditionRequest{Condition: "models present", By: "owner", Why: "x"})
	if err == nil || item.ExitCode(err) != 2 {
		t.Fatalf("answer of an idle key = %v", err)
	}
}

func TestAnswerClearsAllWaitersAndNotifiesQueueChanged(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	storePath := filepath.Join(t.TempDir(), "board.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	at := time.Date(2026, 11, 28, 1, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-a", "item-b"} {
			if _, err := tx.Exec(`INSERT INTO items (item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', ?)`, id, id, at.Unix()); err != nil {
				return err
			}
			if _, err := item.WaitCondition(ctx, tx, item.WaitConditionRequest{ItemID: id, Condition: "models present", Source: item.ConditionSourceHand, By: "owner", At: at}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	const hangGuard = 5 * time.Minute
	ready := make(chan string, 1)
	go func() {
		_ = notify.Serve(ctx, notify.ServeConfig{StorePath: storePath, IdleExit: hangGuard, Ready: ready})
	}()
	select {
	case <-ready:
	case <-time.After(hangGuard):
		t.Fatal("notify relay did not become ready")
	}
	sub, err := notify.Subscribe(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	env, err := conditionhold.Answer(ctx, s, item.AnswerConditionRequest{Condition: "Models Present", By: "owner", Why: "placed weights", At: at.Add(time.Minute)})
	if err != nil {
		t.Fatalf("Answer = %v", err)
	}
	if env.Kind != "condition.answer" {
		t.Fatalf("event kind = %q, want %q", env.Kind, "condition.answer")
	}

	readCtx, readCancel := context.WithTimeout(ctx, hangGuard)
	defer readCancel()
	frame, err := sub.Next(readCtx)
	if err != nil {
		t.Fatalf("sub.Next = %v", err)
	}
	if frame.Topic != notify.TopicQueueChanged {
		t.Fatalf("notify topic = %q, want %q", frame.Topic, notify.TopicQueueChanged)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := conditionhold.Load(r)
		if err != nil {
			return err
		}
		if len(got) != 0 {
			t.Fatalf("remaining condition waits = %v, want empty", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

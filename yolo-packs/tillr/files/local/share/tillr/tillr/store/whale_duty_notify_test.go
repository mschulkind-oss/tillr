package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
)

// A whale duty decision is advisory bookkeeping. Its transaction must publish
// no queue.changed hint, or the drain wakes its own duty actor in a loop.
func TestWhaleDutyWritesDoNotRelayQueueChanged(t *testing.T) {
	for _, kind := range []string{"whale.duty.decided", "whale.duty.delivered"} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, kind := range []string{"whale.duty.decided", "whale.duty.delivered"} {
		t.Run(kind, func(t *testing.T) {
			id := "responsibility-1"
			err := s.WriteTx(ctx, func(tx *Tx) error {
				if _, err := tx.ExecNoWake(`CREATE TABLE IF NOT EXISTS whale_duties_probe (x TEXT)`); err != nil {
					return err
				}
				if _, err := tx.ExecNoWake(`INSERT INTO whale_duties_probe (x) VALUES (?)`, id); err != nil {
					return err
				}
				if _, err := tx.Append(event.Event{Kind: kind, ObjectType: "whale-duty", ObjectID: &id, Payload: []byte(`{}`), At: time.Now().UTC()}); err != nil {
					return err
				}
				if tx.notify.mutated {
					t.Fatal("ExecNoWake marked the transaction as a queue change")
				}
				frames := tx.notify.frames()
				for _, frame := range frames {
					if frame.Topic == "queue.changed" {
						t.Fatalf("whale duty relayed queue.changed: %+v", frames)
					}
				}
				wantFrames := 0
				if kind == "whale.duty.delivered" {
					wantFrames = 1
					if len(frames) != 1 || frames[0].Topic != "whale.duty.changed" {
						t.Fatalf("frames = %+v, want whale.duty.changed", frames)
					}
				}
				if len(frames) != wantFrames {
					t.Fatalf("frames = %+v, want %d", frames, wantFrames)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}

	// Contrast: an ordinary Exec still counts as a queue change.
	var plain txNotifyState
	err = s.WriteTx(ctx, func(tx *Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS whale_duties_probe2 (x TEXT)`); err != nil {
			return err
		}
		plain = tx.notify
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !plain.mutated {
		t.Fatal("plain Exec did not mark the transaction as mutated")
	}
}

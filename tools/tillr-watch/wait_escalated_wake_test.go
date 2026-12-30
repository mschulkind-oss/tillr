package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// An operator-session wait parked at a seen-through cursor must wake promptly when an
// escalated alert opens after that cursor, print the notice with its re-arm line, and exit.
func TestOperatorSessionWaitWakesOnEscalatedAlertAfterSeenThrough(t *testing.T) {
	cases := []struct {
		name, kind string
		objType    string
		objID      string
		payload    map[string]any
		rule       string
	}{
		{"access-obstacle-hold", "drain.obstacle-hold", "item", "item-a", map[string]any{"item_id": "item-a", "mover": "drain", "fields": map[string]string{"MISSING": "repo write access", "EVIDENCE": "push denied"}}, "drain-access-obstacle-hold"},
		{"hand-action-fault", "drain.item-fault-cleared", "item", "item-a", map[string]any{"item_id": "item-a", "by": "operator", "hand_action": 4}, "operator-hand-action-fault"},
		{"invariant-alert", "drain.invariant-alert", "invariant", "worktree-missing:/repo/lane", map[string]any{"kind": "worktree-missing", "subject": "/repo/lane", "observed": "dirty", "remedy": "tillr drain fix"}, "drain-invariant-alert"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := fixture(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var head int64
			if err := s.ReadTx(ctx, func(rd *store.Reader) error {
				var err error
				head, err = rd.EventHeadSeq()
				return err
			}); err != nil {
				t.Fatal(err)
			}
			idle := make(chan struct{}, 1)
			hooks := &waitTestHooks{onIdle: func(bool) {
				select {
				case idle <- struct{}{}:
				default:
				}
			}}
			args := []string{"wait", "--store", s.Path(), "--owner", "operator-session", "--root", filepath.Dir(s.Path()), "--rules", "rules", "--no-shipped-rules", "--no-reminders", "--seen-through", strconv.FormatInt(head, 10), "--timeout", "5m"}
			type result struct {
				code        int
				out, stderr string
			}
			done := make(chan result, 1)
			go func() {
				var out, stderr bytes.Buffer
				code := runWithWaitHooks(ctx, args, &out, &stderr, make(chan time.Time), hooks)
				done <- result{code, out.String(), stderr.String()}
			}()
			select {
			case <-idle:
			case r := <-done:
				t.Fatalf("wait exited before attaching: %+v", r)
			case <-time.After(hangGuard):
				t.Fatal("wait did not become idle")
			}
			body, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatal(err)
			}
			oid := tc.objID
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: tc.kind, ObjectType: tc.objType, ObjectID: &oid, At: time.Now(), Payload: body})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-done:
				if r.code != 0 || !strings.Contains(r.out, tc.rule) || !strings.Contains(r.out, "re-arm: ") {
					t.Fatalf("want notice for %s with re-arm, got code=%d out=%q stderr=%q", tc.rule, r.code, r.out, r.stderr)
				}
			case <-time.After(hangGuard):
				t.Fatalf("wait did not wake for escalated %s alert", tc.rule)
			}
		})
	}
}

func TestPilotOwner(t *testing.T) {
	for _, mode := range []string{"blocking", "failed output", "batched"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := fixture(t, false)
			ctx := t.Context()
			if err := event.Register("drain.owner-notification-pending", "drain"); err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS owner_notification_obligations(episode_id TEXT PRIMARY KEY,item_id TEXT,conflict_id TEXT,question_ref TEXT,blocking INTEGER,state TEXT,recipient TEXT,event_seq INTEGER,attempts INTEGER DEFAULT 0,last_error TEXT DEFAULT '',delivered_at INTEGER DEFAULT 0,updated_at INTEGER DEFAULT 0,created_at INTEGER DEFAULT 0)`)
				if err != nil {
					return err
				}
				state, blocking := "batched", 0
				var head int64
				if mode != "batched" {
					state, blocking = "pending", 1
					id := "item-a"
					head, err = tx.Append(event.Event{Kind: "drain.owner-notification-pending", ObjectType: "item", ObjectID: &id, Payload: []byte(`{}`), At: time.Now()})
					if err != nil {
						return err
					}
				}
				_, err = tx.Exec(`INSERT INTO owner_notification_obligations(episode_id,item_id,conflict_id,question_ref,blocking,state,recipient,event_seq,created_at) VALUES('episode','item-a','conflict-a','design.md#OQ-A',?,?,'owner',?,0)`, blocking, state, head)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "blocking" {
				wake := &notifyWakeSource{wakes: make(chan struct{}, 1)}
				wake.signalWake()
				if why, err := wake.next(ctx, nil); err != nil || why != notifyWake {
					t.Fatalf("transport wake: %v %v", why, err)
				}
				if err := s.ReadTx(ctx, func(r *store.Reader) error {
					var state string
					if err := r.QueryRow(`SELECT state FROM owner_notification_obligations`).Scan(&state); err != nil {
						return err
					}
					if state != "pending" {
						t.Fatalf("transport changed delivery to %s", state)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"wait", "--store", s.Path(), "--owner", "owner", "--root", filepath.Dir(s.Path()), "--rules", "rules", "--no-shipped-rules", "--no-reminders", "--timeout", "100ms"}
			var out, stderr bytes.Buffer
			if mode == "failed output" {
				runWithWaitHooks(ctx, args, pilotFailWriter{}, &stderr, make(chan time.Time), nil)
			} else {
				runWithWaitHooks(ctx, args, &out, &stderr, make(chan time.Time), nil)
			}
			want := "delivered"
			attempts := 1
			if mode == "failed output" {
				want = "pending"
			}
			if mode == "batched" {
				want = "batched"
				attempts = 0
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var state string
				var n int
				if err := r.QueryRow(`SELECT state,attempts FROM owner_notification_obligations`).Scan(&state, &n); err != nil {
					return err
				}
				if state != want || n != attempts {
					t.Fatalf("state=%s attempts=%d stderr=%s", state, n, stderr.String())
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			line := "[owner-question episode item-a] ref=design.md#OQ-A conflict=conflict-a"
			if strings.Contains(out.String(), line) != (mode == "blocking") {
				t.Fatalf("output=%q", out.String())
			}
			if mode == "blocking" {
				out.Reset()
				runWithWaitHooks(ctx, args, &out, &stderr, make(chan time.Time), nil)
				if strings.Contains(out.String(), line) {
					t.Fatalf("delivered twice: %q", out.String())
				}
			}
		})
	}
}

type pilotFailWriter struct{}

func (pilotFailWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

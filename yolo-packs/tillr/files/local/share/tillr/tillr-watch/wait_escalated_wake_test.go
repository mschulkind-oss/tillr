package main

import (
	"bytes"
	"context"
	"encoding/json"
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

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchWaitWakesOnWhaleEscalation(t *testing.T) {
	if err := event.Register("whale.escalation", "drain"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	s, _ := fixture(t, false)
	startExternalRelay(t, s.Path())
	rules := t.TempDir()
	raw, err := os.ReadFile("rules/whale-escalation.toml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, "whale-escalation.toml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	args := []string{"wait", "--store", s.Path(), "--root", filepath.Dir(s.Path()), "--rules", rules, "--no-shipped-rules", "--no-reminders", "--owner", "operator-session", "--timeout", "5s"}
	idle := make(chan struct{}, 1)
	hooks := &waitTestHooks{onIdle: func(bool) {
		select {
		case idle <- struct{}{}:
		default:
		}
	}}
	type result struct {
		code        int
		out, stderr string
	}
	done := make(chan result, 1)
	go func() {
		var out, stderr bytes.Buffer
		// No fallback timer ticks: only the committed escalation can wake the waiter.
		code := runWithWaitHooks(ctx, args, &out, &stderr, make(chan time.Time), hooks)
		done <- result{code, out.String(), stderr.String()}
	}()
	select {
	case <-idle:
	case r := <-done:
		t.Fatalf("wait returned before escalation: %+v", r)
	case <-time.After(hangGuard):
		t.Fatal("wait did not become idle")
	}
	id := "item-a/retry-circuit-breaker/0/0"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: "whale.escalation", ObjectType: "whale-duty", ObjectID: &id, At: time.Now().UTC(), Payload: []byte(`{"item_id":"item-a","status":"open","evidence":"retry ceiling","remediation":"tillr drain retry --item item-a"}`)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.code != 0 || !strings.Contains(r.out, "Item item-a needs a whale disposition") || !strings.Contains(r.out, "tillr drain retry --item item-a") {
			t.Fatalf("not an actionable wake: %+v", r)
		}
	case <-time.After(hangGuard):
		t.Fatal("escalation did not wake watch wait")
	}
}

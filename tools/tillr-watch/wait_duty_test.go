package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchWaitDeliversAddressedWhaleDutyThroughForegroundCursor(t *testing.T) {
	t.Run("relay-hint", func(t *testing.T) { checkDutyThroughForegroundCursor(t, "operator-session") })
	// --no-notify means no wake hint ever arrives, so the handoff is only
	// delivered if the foreground waiter recovers from the missed hint itself.
	t.Run("missed-hint", func(t *testing.T) {
		checkDutyThroughForegroundCursor(t, "foreground", "--owner", "foreground", "--no-notify")
	})
}

func checkDutyThroughForegroundCursor(t *testing.T, recipient string, extra ...string) {
	s, rules := fixture(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	args := []string{"wait", "--store", s.Path(), "--root", filepath.Dir(s.Path()), "--rules", rules, "--no-shipped-rules", "--no-reminders"}
	args = append(args, extra...)
	var out, stderr bytes.Buffer
	call := func(want int, more ...string) {
		t.Helper()
		out.Reset()
		stderr.Reset()
		if code := run(ctx, append(append([]string{}, args...), more...), &out, &stderr); code != want {
			t.Fatalf("code=%d want=%d stdout=%q stderr=%q", code, want, &out, &stderr)
		}
	}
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
		code := runWithWaitHooks(ctx, append(append([]string{}, args...), "--timeout", "5s"), &out, &stderr, make(chan time.Time), hooks)
		done <- result{code, out.String(), stderr.String()}
	}()
	select {
	case <-idle:
	case r := <-done:
		t.Fatalf("wait failed to attach: %+v", r)
	case <-time.After(hangGuard):
		t.Fatal("wait did not become idle")
	}
	handoff := fmt.Sprintf(`{"decision":"escalate","recipient":%q,"completion":"a named repair owns the gap","payload":{"responsibility":"trunk-roll","oldest_subject":"tip-123","count":1}}`, recipient)
	var seq int64
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		id := "trunk-roll"
		var err error
		seq, err = tx.Append(event.Event{Kind: "whale.duty.delivered", ObjectType: "whale-duty", ObjectID: &id, At: time.Now().UTC(), Payload: []byte(handoff)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var received result
	select {
	case received = <-done:
	case <-time.After(hangGuard):
		t.Fatal("wait did not wake for duty handoff")
	}
	cursor := strconv.FormatInt(seq, 10)
	if text := received.out; received.code != 0 || strings.Count(text, "[duty trunk-roll escalate]") != 1 || !strings.Contains(text, "tip-123") ||
		!strings.Contains(text, "tillr operator brief --json") || !strings.Contains(text, "--seen-through "+cursor) {
		t.Fatalf("missing actionable foreground handoff: %+v", received)
	}
	call(1, "--timeout", "50ms", "--owner", "other")
	call(1, "--timeout", "50ms", "--seen-through", cursor)
	if strings.Contains(out.String(), "[duty ") {
		t.Fatalf("confirmed handoff was shown again: %s", &out)
	}
}

package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// TILLR-232: a reminder delivered by one wait must not wake the next
// --seen-through wait on the same stale unsettled alert, even when the
// owner-level batch cooldown is absent.
func TestWatchWaitRearmDoesNotRereminderAlertWithoutBatchCooldown(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 {
		t.Fatalf("baseline eval: %d %s", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks); code != 0 {
		t.Fatalf("initial wait: code=%d stderr=%q", code, &stderr)
	}
	var through int64
	if _, err := fmt.Sscanf(out.String(), "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected TILLR_WATCH_NOTICE: %s", &out)
	}

	clockNow = now.Add(16 * time.Minute)
	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", fmt.Sprint(through), "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks); code != 0 {
		t.Fatalf("reminder wait: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	if !strings.Contains(out.String(), "TILLR_WATCH_UNSETTLED 1 unsettled reminder(s)") {
		t.Fatalf("expected reminder at t+16m:\n%s", out.String())
	}

	// Simulate losing the owner-level batch cooldown; the per-alert
	// last_reminded_at stamped by the t+16m reminder must still hold.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE foreground_delivery SET last_reminder_batch_at = NULL`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	clockNow = now.Add(17 * time.Minute)
	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") {
		t.Fatalf("re-arm one minute after reminder must not re-remind: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
}

// TILLR-232: attended watchers pass --no-reminders so a stale unsettled alert
// never wakes them; only a new notice may.
func TestWatchWaitNoRemindersSuppressesUnsettledWake(t *testing.T) {
	s, rules := fixture(t, false)
	ctx := t.Context()

	var out, stderr bytes.Buffer
	if code := run(ctx, []string{"eval", "--once", "--store", s.Path(), "--rules", rules, "--no-shipped-rules"}, &out, &stderr); code != 0 {
		t.Fatalf("baseline eval: %d %s", code, &stderr)
	}
	fact(t, s, `{"item_id":"item-a"}`)
	fact(t, s, `{"item_id":"item-a"}`)

	now := time.Now().UTC().Add(time.Second)
	clockNow := now
	hooks := &waitTestHooks{clock: func() time.Time { return clockNow }}

	out.Reset()
	stderr.Reset()
	if code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "1s", "--no-notify"}, &out, &stderr, nil, hooks); code != 0 {
		t.Fatalf("initial wait: code=%d stderr=%q", code, &stderr)
	}
	var through int64
	if _, err := fmt.Sscanf(out.String(), "TILLR_WATCH_NOTICE 1 pending, through_seq %d", &through); err != nil {
		t.Fatalf("expected TILLR_WATCH_NOTICE: %s", &out)
	}

	// Well past the 15m reminder interval the alert is due, but --no-reminders
	// must keep the wait quiet and the re-arm line must carry the flag.
	clockNow = now.Add(40 * time.Minute)
	out.Reset()
	stderr.Reset()
	code := runWithWaitHooks(ctx, []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--no-reminders", "--seen-through", fmt.Sprint(through), "--timeout", "30ms", "--no-notify"}, &out, &stderr, nil, hooks)
	if code != record.ExitNegative || stderr.Len() != 0 || strings.Contains(out.String(), "UNSETTLED") {
		t.Fatalf("--no-reminders must not wake on unsettled alert: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	if !strings.Contains(out.String(), "--no-reminders") {
		t.Fatalf("re-arm line must keep --no-reminders:\n%s", out.String())
	}
}

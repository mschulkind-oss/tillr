package main

import (
	"context"
	"testing"
	"time"
)

func TestRecheckCooldownSuppressesEarlyWake(t *testing.T) {
	recheckCh := make(chan time.Time, 1)
	tickCh := make(chan time.Time, 1)
	wakesCh := make(chan struct{}, 1)

	s := &notifyWakeSource{
		ticks:             tickCh,
		recheck:           recheckCh,
		wakes:             wakesCh,
		minNotifyInterval: 500 * time.Millisecond,
		lastNotifyWake:    time.Now(),
	}

	// Simulate an active cooldown window: recheck must not wake early.
	recheckCh <- time.Now()
	tickCh <- time.Now()

	reason, err := s.next(context.Background(), nil)
	if err != nil {
		t.Fatalf("next() error: %v", err)
	}
	if reason != timerWake {
		t.Fatalf("next() reason = %v, want timerWake (%v) because recheck should be suppressed during cooldown", reason, timerWake)
	}
}

func TestNotifyWakeNextNonSpinningDuringCooldown(t *testing.T) {
	recheckCh := make(chan time.Time, 4)
	tickCh := make(chan time.Time, 1)
	wakesCh := make(chan struct{}, 1)

	s := &notifyWakeSource{
		ticks:             tickCh,
		recheck:           recheckCh,
		wakes:             wakesCh,
		minNotifyInterval: 100 * time.Millisecond,
		lastNotifyWake:    time.Now(),
	}

	// Queue multiple rechecks during active cooldown: next() must block instead
	// of returning early or spinning.
	for range 4 {
		recheckCh <- time.Now()
	}

	type result struct {
		reason wakeReason
		err    error
	}
	done := make(chan result, 1)
	go func() {
		r, err := s.next(context.Background(), nil)
		done <- result{reason: r, err: err}
	}()

	select {
	case res := <-done:
		t.Fatalf("next() returned early during cooldown with reason=%v err=%v", res.reason, res.err)
	case <-time.After(30 * time.Millisecond):
	}

	// After cooldown elapses, a recheck wakes cleanly.
	time.Sleep(90 * time.Millisecond)
	recheckCh <- time.Now()

	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("next() error: %v", res.err)
		}
		if res.reason != recheckWake {
			t.Fatalf("next() reason = %v, want recheckWake (%v)", res.reason, recheckWake)
		}
	case <-time.After(time.Second):
		t.Fatal("next() did not wake on recheck after cooldown")
	}
}

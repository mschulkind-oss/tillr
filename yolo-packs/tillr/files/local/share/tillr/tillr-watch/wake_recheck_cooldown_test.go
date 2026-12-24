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

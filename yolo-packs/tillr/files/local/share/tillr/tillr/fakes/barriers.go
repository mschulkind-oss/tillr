package fakes

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Barriers are deterministic rendezvous files under one directory
// (<fake-state>/barriers): the fake writes <name>.reached when a scripted turn
// arrives at a pause_barrier, and a test (or the loop under test) releases it
// by writing <name>.release.
type Barriers struct {
	Dir string
	// Poll is the wait interval; zero means 5 ms.
	Poll time.Duration
}

// Reach records that the fake arrived at barrier name.
func (b Barriers) Reach(name string) error {
	return b.touch(name, "reached")
}

// Release lets a waiter at barrier name continue.
func (b Barriers) Release(name string) error {
	return b.touch(name, "release")
}

// Reached reports whether the fake has arrived at barrier name.
func (b Barriers) Reached(name string) bool {
	return b.exists(name, "reached")
}

// WaitReached blocks until the fake reaches barrier name or ctx ends.
func (b Barriers) WaitReached(ctx context.Context, name string) error {
	return b.waitFor(ctx, func() bool { return b.exists(name, "reached") })
}

// Wait blocks until barrier name is released, a file exists at pauseRequest
// (when non-empty), or ctx ends. It returns "release" or "pause".
func (b Barriers) Wait(ctx context.Context, name, pauseRequest string) (string, error) {
	var reason string
	err := b.waitFor(ctx, func() bool {
		if b.exists(name, "release") {
			reason = "release"
			return true
		}
		if pauseRequest != "" {
			if _, err := os.Stat(pauseRequest); err == nil {
				reason = "pause"
				return true
			}
		}
		return false
	})
	return reason, err
}

func (b Barriers) path(name, suffix string) (string, error) {
	if !safeName(name) {
		return "", fmt.Errorf("barrier name %q is not a plain file name", name)
	}
	return filepath.Join(b.Dir, name+"."+suffix), nil
}

func (b Barriers) touch(name, suffix string) error {
	p, err := b.path(name, suffix)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.Dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o644)
}

func (b Barriers) exists(name, suffix string) bool {
	p, err := b.path(name, suffix)
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func (b Barriers) waitFor(ctx context.Context, done func() bool) error {
	poll := b.Poll
	if poll <= 0 {
		poll = 5 * time.Millisecond
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		if done() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

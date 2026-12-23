package drain

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Closing the stop of keepSessionAlive while a beat waits on a held claim gate abandons the
// beat: the stop returns promptly, the work context is not cancelled, the beat writes nothing,
// and a competing control write commits both of its rows (one transaction, so both or none).
func TestStoppingTheHeartbeatAbandonsABeatWaitingOnAHeldClaimGate(t *testing.T) {
	f, l := passFixture(t, "item-a")
	base := l.cfg.Now()
	if err := l.refreshSession(context.Background(), base.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}
	before := refreshedAt(t, f.storePath, l.sessionID)
	ticks := make(chan time.Time)
	l.heartbeatClock = func() heartbeatTicker { return heartbeatTicker{C: ticks, Stop: func() {}} }

	end := claimGateFor(l.cfg.Store).begin()
	defer end()

	ctx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()
	var cancelled atomic.Bool
	stop := l.keepSessionAlive(ctx, func() { cancelled.Store(true); cancelWork() })
	ticks <- base.Add(time.Second)

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('control-a', 'committed')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('control-b', 'committed')`)
		return err
	})

	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stopping an abandoned beat answered %v", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("stopping the heartbeat hung behind the held claim gate")
	}
	if cancelled.Load() || ctx.Err() != nil {
		t.Fatal("abandoning a beat cancelled the loop's work context")
	}
	if got := refreshedAt(t, f.storePath, l.sessionID); got != before {
		t.Fatalf("an abandoned beat wrote refreshed_at: %d -> %d", before, got)
	}
	assertControlRows(t, f.storePath, "control-a", "control-b")
}

// A checkpoint cycle due behind a held claim gate is abandoned by closing its stop: it returns
// promptly with errClaimGateAbandoned, runs no checkpoint, and a competing control write
// commits both rows atomically while the gate is still held.
func TestStoppingABlockedCheckpointAbandonsItWhileTheClaimGateIsHeld(t *testing.T) {
	f := newRefusalLoopFixture(t, "item-a")
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	now := base
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.Now = func() time.Time { return now }
	l.keepWALWhileRunning()
	defer l.closeWALKeeper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := l.refreshSession(ctx, now.Add(PassInterval)); err != nil {
		t.Fatal(err)
	}

	ran := make(chan struct{}, 1)
	l.beforeCheckpoint = func() { ran <- struct{}{} }
	now = now.Add(CheckpointInterval)

	end := claimGateFor(l.cfg.Store).begin()
	defer end()
	stop := make(chan struct{})
	result := make(chan error, 1)
	go func() { result <- l.checkpointIfDueUnlessStopped(ctx, stop) }()

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('control-a', 'committed')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('control-b', 'committed')`)
		return err
	})

	close(stop)
	select {
	case err := <-result:
		if !errors.Is(err, errClaimGateAbandoned) {
			t.Fatalf("an abandoned checkpoint answered %v, want errClaimGateAbandoned", err)
		}
	case <-time.After(hangGuard):
		t.Fatal("stopping a checkpoint waiting on the held claim gate hung")
	}
	select {
	case <-ran:
		t.Fatal("an abandoned checkpoint cycle ran")
	default:
	}
	if ctx.Err() != nil {
		t.Fatal("abandoning a checkpoint cancelled the loop's work context")
	}
	assertControlRows(t, f.storePath, "control-a", "control-b")
}

// assertControlRows checks that both rows of one control transaction are committed.
func assertControlRows(t *testing.T, path string, keys ...string) {
	t.Helper()
	s, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, key := range keys {
		var value string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
		}); err != nil || value != "committed" {
			t.Fatalf("control write row %q: value %q, err %v", key, value, err)
		}
	}
}

package run

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeBlockingPauseRecord(t *testing.T, durableDir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(durableDir, name), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestBlockingOfferPausesIdleWatchdog(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)

	if !shouldPauseForBlockingCall(EndingCallBlocks, durable) {
		t.Fatal("pending call-blocks offer did not pause idle/stall checks")
	}
}

func TestAnsweredBlockingOfferDoesNotPauseIdleWatchdog(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)
	writeBlockingPauseRecord(t, durable, "landing-answer.json", `{"call_id":"call-1","text":"refused","kind":"gate"}`)

	if shouldPauseForBlockingCall(EndingCallBlocks, durable) {
		t.Fatal("answered call-blocks offer paused idle/stall checks")
	}
}

func TestSettledBlockingOfferDoesNotPauseIdleWatchdog(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)
	writeBlockingPauseRecord(t, durable, "landing-settled.json", `{"call_id":"call-1"}`)

	if shouldPauseForBlockingCall(EndingCallBlocks, durable) {
		t.Fatal("settled call-blocks offer paused idle/stall checks")
	}
}

func TestNonCallBlocksCapabilityDoesNotPauseIdleWatchdog(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)

	for _, capability := range []string{EndingFooter, EndingCallSuspends, EndingCallThenMessage} {
		if shouldPauseForBlockingCall(capability, durable) {
			t.Fatalf("capability %q paused idle/stall checks", capability)
		}
	}
}

func TestBlockingOfferWithDifferentCallAnswerDoesPauseIdleWatchdog(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-2"}`)
	writeBlockingPauseRecord(t, durable, "landing-answer.json", `{"call_id":"call-1","text":"old","kind":"gate"}`)

	if !shouldPauseForBlockingCall(EndingCallBlocks, durable) {
		t.Fatal("different-call answer did not leave the active offer pending")
	}
}

func TestBlockingPauseResumesRealSilenceWatchdog(t *testing.T) {
	for _, terminal := range []string{"landing-answer.json", "landing-settled.json"} {
		t.Run(terminal, func(t *testing.T) {
			durable := t.TempDir()
			writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)
			silence := newSilenceWatchdog(5*time.Minute, nil, 0)
			defer silence.stop()
			monitor := &settledMonitor{
				endingCapability: EndingCallBlocks,
				durable:          durable,
				silence:          silence,
			}

			if !monitor.updateBlockingPause() {
				t.Fatal("pending blocking call did not pause the watchdog")
			}
			if silence.ch != nil {
				t.Fatal("silence channel remained active while the blocking call was pending")
			}

			writeBlockingPauseRecord(t, durable, terminal, `{"call_id":"call-1"}`)
			if monitor.updateBlockingPause() {
				t.Fatal("completed blocking call remained paused")
			}
			if silence.ch == nil {
				t.Fatal("silence channel did not resume after the blocking call completed")
			}
		})
	}
}

func TestBlockingPauseNoteProgressLeavesSilencePaused(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)
	silence := newSilenceWatchdog(5*time.Minute, nil, 0)
	defer silence.stop()
	monitor := &settledMonitor{
		endingCapability: EndingCallBlocks,
		durable:          durable,
		silence:          silence,
	}
	monitor.updateBlockingPause()

	if !silence.noteProgress(1) {
		t.Fatal("paused watchdog ignored progress revision")
	}
	if silence.lastRevision != 1 {
		t.Fatalf("paused watchdog last revision = %d, want 1", silence.lastRevision)
	}
	if silence.ch != nil {
		t.Fatal("progress re-armed silence timer while blocking call was pending")
	}
}

func TestPauseableWallPreservesRemainingTime(t *testing.T) {
	cancelled := false
	wall := newPauseableWall(5*time.Minute, func() { cancelled = true })
	defer wall.stop()
	wall.startedAt = time.Now().Add(-time.Minute)

	wall.pause()
	if wall.ch != nil {
		t.Fatal("wall channel remained active while paused")
	}
	if wall.remaining <= 3*time.Minute || wall.remaining > 4*time.Minute {
		t.Fatalf("remaining time after pause = %s, want about four minutes", wall.remaining)
	}
	remaining := wall.remaining
	wall.resume()
	if wall.ch == nil {
		t.Fatal("wall channel did not resume")
	}
	if wall.remaining != remaining {
		t.Fatalf("resume changed remaining time from %s to %s", remaining, wall.remaining)
	}
	if cancelled {
		t.Fatal("ordinary wall resume cancelled the run")
	}
}

func TestPauseableWallZeroRemainingFiresChannel(t *testing.T) {
	cancelled := false
	wall := newPauseableWall(5*time.Minute, func() { cancelled = true })
	defer wall.stop()
	wall.pause()
	wall.remaining = 0
	wall.resume()

	if wall.ch == nil {
		t.Fatal("zero-remaining wall did not arm a ready channel")
	}
	if cancelled {
		t.Fatal("zero-remaining wall cancelled context instead of firing its channel")
	}
	guard := time.NewTimer(5 * time.Minute)
	defer guard.Stop()
	select {
	case <-wall.ch:
	case <-guard.C:
		t.Fatal("zero-remaining wall channel did not fire")
	}
}

func TestEndingNonCallBlocksKeepsSilenceActiveAndHasPauseableWall(t *testing.T) {
	durable := t.TempDir()
	writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)
	for _, capability := range []string{EndingFooter, EndingCallSuspends, EndingCallThenMessage, ""} {
		t.Run(capability, func(t *testing.T) {
			ctx, cancel, wall := newExecWallContext(context.Background(), 5*time.Minute, capability, nil)
			defer cancel()
			if wall == nil || wall.ch == nil || wall.startedAt.IsZero() {
				t.Fatal("non-call-blocks capability did not create an active pauseable wall")
			}
			if _, ok := ctx.Deadline(); ok {
				t.Fatal("pauseable wall unexpectedly used a fixed context deadline")
			}

			silence := newSilenceWatchdog(5*time.Minute, nil, 0)
			defer silence.stop()
			monitor := &settledMonitor{
				endingCapability: capability,
				durable:          durable,
				wall:             wall,
				silence:          silence,
			}
			if monitor.updateBlockingPause() {
				t.Fatal("blocking record paused a non-call-blocks run")
			}
			if silence.ch == nil {
				t.Fatal("blocking record stopped the non-call-blocks silence watchdog")
			}
		})
	}
}

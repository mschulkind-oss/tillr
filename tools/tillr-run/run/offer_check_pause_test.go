package run

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeSilenceClock supplies the silence watchdog's timer channels so the test decides when the
// threshold elapses. Each arm returns a fresh channel; fire sends on the most recent one.
type fakeSilenceClock struct {
	arms []chan time.Time
}

func (c *fakeSilenceClock) after(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.arms = append(c.arms, ch)
	return ch
}

func (c *fakeSilenceClock) fire() {
	c.arms[len(c.arms)-1] <- time.Time{}
}

// TestOfferCheckMarkerPausesSilenceWatchdogPastThreshold reproduces a quiet offer check that
// outlives the stream inactivity threshold: with no pause the threshold trips stream-silence,
// while a live offer-check marker keeps the watchdog disarmed and the hard wall still fires.
func TestOfferCheckMarkerPausesSilenceWatchdogPastThreshold(t *testing.T) {
	const threshold = 15 * time.Minute

	t.Run("control: unpaused watchdog trips when the threshold elapses", func(t *testing.T) {
		clock := &fakeSilenceClock{}
		silence := newSilenceWatchdog(threshold, clock.after, 0)
		defer silence.stop()
		clock.fire()
		select {
		case <-silence.ch:
		default:
			t.Fatal("unpaused silence watchdog did not trip at the threshold")
		}
	})

	t.Run("live offer check disarms the watchdog past the threshold", func(t *testing.T) {
		durable := t.TempDir()
		clock := &fakeSilenceClock{}
		silence := newSilenceWatchdog(threshold, clock.after, 0)
		defer silence.stop()
		monitor := &settledMonitor{durable: durable, silence: silence}

		endCheck := BeginOfferCheck(durable)
		if !monitor.updateOfferCheckPause() {
			t.Fatal("live offer-check marker did not pause the watchdog")
		}
		if silence.ch != nil {
			t.Fatal("silence watchdog was armed during a live offer check")
		}

		endCheck()
		if monitor.updateOfferCheckPause() {
			t.Fatal("finished offer check remained paused")
		}
		if silence.ch == nil {
			t.Fatal("silence watchdog did not re-arm after the offer check finished")
		}
		clock.fire()
		select {
		case <-silence.ch:
		case <-time.After(hangGuard):
			t.Fatal("re-armed silence watchdog did not trip after a full threshold of silence")
		}
	})

	t.Run("live offer check pauses and resumes the hard wall", func(t *testing.T) {
		durable := t.TempDir()
		wall := newPauseableWall(100*time.Millisecond, func() {})
		defer wall.stop()
		silence := newSilenceWatchdog(threshold, (&fakeSilenceClock{}).after, 0)
		defer silence.stop()
		monitor := &settledMonitor{durable: durable, silence: silence, wall: wall}

		endCheck := BeginOfferCheck(durable)
		if !monitor.updateOfferCheckPause() {
			t.Fatal("live offer-check marker did not pause the monitor")
		}
		if wall.ch != nil || !wall.startedAt.IsZero() {
			t.Fatal("offer-check marker did not pause the hard wall")
		}
		endCheck()
		if monitor.updateOfferCheckPause() {
			t.Fatal("finished offer check remained paused")
		}
		if wall.ch == nil || wall.startedAt.IsZero() {
			t.Fatal("finished offer check did not resume the hard wall")
		}
		select {
		case <-wall.ch:
		case <-time.After(hangGuard):
			t.Fatal("resumed hard wall did not fire")
		}
	})

	t.Run("stale marker does not pause the watchdog", func(t *testing.T) {
		durable := t.TempDir()
		path := filepath.Join(durable, OfferCheckActiveFile)
		body := `{"pid":2147483647,"started_at":"2026-12-17T00:00:00Z"}`
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * OfferCheckStaleAfter)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		wall := newPauseableWall(20*time.Millisecond, func() {})
		defer wall.stop()
		silence := newSilenceWatchdog(threshold, (&fakeSilenceClock{}).after, 0)
		defer silence.stop()
		monitor := &settledMonitor{durable: durable, silence: silence, wall: wall}
		if monitor.updateOfferCheckPause() {
			t.Fatal("stale marker paused the watchdog")
		}
		if wall.ch == nil || wall.startedAt.IsZero() {
			t.Fatal("stale marker paused the hard wall")
		}
	})

	t.Run("expired offer-check marker rearms a paused outer wall", func(t *testing.T) {
		durable := t.TempDir()
		path := filepath.Join(durable, OfferCheckActiveFile)
		if err := os.WriteFile(path, []byte(`{"pid":1,"started_at":"2026-12-17T00:00:00Z"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		wall := newPauseableWall(50*time.Millisecond, func() {})
		defer wall.stop()
		silence := newSilenceWatchdog(threshold, (&fakeSilenceClock{}).after, 0)
		defer silence.stop()
		monitor := &settledMonitor{durable: durable, silence: silence, wall: wall}

		if !monitor.updateOfferCheckPause() {
			t.Fatal("fresh offer-check marker did not pause the monitor")
		}
		if wall.ch != nil {
			t.Fatal("fresh offer-check marker did not pause the outer wall")
		}

		// Age the marker without removing it, as a check that died would leave it.
		old := time.Now().Add(-2 * OfferCheckStaleAfter)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		if monitor.updateOfferCheckPause() {
			t.Fatal("expired offer-check marker remained paused")
		}
		if wall.ch == nil || wall.startedAt.IsZero() {
			t.Fatal("expired offer-check marker did not rearm the outer wall")
		}
		select {
		case <-wall.ch:
		case <-time.After(hangGuard):
			t.Fatal("rearmed outer wall did not fire")
		}
	})

	t.Run("blocking pause survives the end of an offer check", func(t *testing.T) {
		durable := t.TempDir()
		writeBlockingPauseRecord(t, durable, "landing-offer.json", `{"call_id":"call-1"}`)
		silence := newSilenceWatchdog(threshold, (&fakeSilenceClock{}).after, 0)
		defer silence.stop()
		wall := newPauseableWall(5*time.Minute, func() {})
		defer wall.stop()
		monitor := &settledMonitor{endingCapability: EndingCallBlocks, durable: durable, silence: silence, wall: wall}

		endCheck := BeginOfferCheck(durable)
		monitor.updateBlockingPause()
		monitor.updateOfferCheckPause()
		endCheck()
		monitor.updateOfferCheckPause()
		if silence.ch != nil || wall.ch != nil {
			t.Fatal("ending an offer check resumed a timer while a blocking call was pending")
		}
	})
}

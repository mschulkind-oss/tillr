package run

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// OfferCheckActiveFile is the run-scratch marker a `tillr-run offer-check` keeps while its gate
// subprocess runs. The offer check is a healthy, quiet subprocess: it emits no stream events while
// the harness waits on it, so the stream silence watchdog must not count that quiet as a stall.
const OfferCheckActiveFile = "offer-check-active.json"

// OfferCheckHeartbeat is how often a running offer check refreshes its marker's mtime.
const OfferCheckHeartbeat = 5 * time.Second

// OfferCheckStaleAfter is how old a marker may be before it no longer counts as a running check.
// It is several heartbeats long, so a live check never goes stale, while a check whose process
// died stops pausing the watchdog within this bound.
const OfferCheckStaleAfter = 60 * time.Second

// offerCheckMarker names the process that is running an offer check and when it started. The pid
// is diagnostic only: a lane worker runs in its own pid namespace, so the watchdog cannot probe it.
type offerCheckMarker struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
}

// BeginOfferCheck records in durableDir that this process is running an offer-check gate and keeps
// the marker fresh until the returned function is called. That function stops the heartbeat and
// removes the marker, and must run when the gate has finished. An empty durableDir records nothing.
func BeginOfferCheck(durableDir string) func() {
	if strings.TrimSpace(durableDir) == "" {
		return func() {}
	}
	path := filepath.Join(durableDir, OfferCheckActiveFile)
	body, err := json.Marshal(offerCheckMarker{PID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return func() {}
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		return func() {}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(OfferCheckHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-ticker.C:
				_ = os.Chtimes(path, now, now)
			}
		}
	}()
	return func() {
		close(stop)
		wg.Wait()
		_ = os.Remove(path)
	}
}

// offerCheckRunning answers whether durableDir holds an offer-check marker that a live check has
// refreshed within OfferCheckStaleAfter. A marker left behind by a check that died goes stale.
func offerCheckRunning(durableDir string) bool {
	if strings.TrimSpace(durableDir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(durableDir, OfferCheckActiveFile))
	if err != nil {
		return false
	}
	return time.Since(info.ModTime()) < OfferCheckStaleAfter
}

// OfferCheckRunning reports whether durableDir contains a fresh live offer-check heartbeat.
func OfferCheckRunning(durableDir string) bool { return offerCheckRunning(durableDir) }

// updateOfferCheckPause suspends worker inactivity and outer wall timers while a live offer check
// runs. The offer-check gate's own timeout and the marker heartbeat remain the safety bounds.
func (m *settledMonitor) updateOfferCheckPause() bool {
	m.offerCheckPaused = offerCheckRunning(m.durable)
	m.syncWallPause()
	m.syncSilencePause()
	return m.offerCheckPaused
}

func (m *settledMonitor) syncWallPause() {
	if m.wall == nil {
		return
	}
	if m.blockingPaused || m.offerCheckPaused {
		m.wall.pause()
		return
	}
	m.wall.resume()
}

// syncSilencePause holds the silence watchdog paused while any pause reason holds, and re-arms it
// with a full threshold once none does.
func (m *settledMonitor) syncSilencePause() {
	if m.silence == nil {
		return
	}
	if m.blockingPaused || m.offerCheckPaused || m.waitingOnBash() {
		m.silence.pause()
		return
	}
	m.silence.resume()
}

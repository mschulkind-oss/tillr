package run

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// shouldPauseForBlockingCall is the run-wrapper predicate for call-blocks.
// It is intentionally capability-gated and keyed by call_id, matching the
// blocking MCP terminal-record contract.
func shouldPauseForBlockingCall(endingCapability, durableDir string) bool {
	if endingCapability != EndingCallBlocks || strings.TrimSpace(durableDir) == "" {
		return false
	}
	offer, err := readBlockingCallRecord(filepath.Join(durableDir, "landing-offer.json"))
	if err != nil || offer == nil {
		return false
	}
	callID := blockingCallString(offer, "call_id")
	if callID == "" {
		return false
	}
	for _, name := range []string{"landing-answer.json", "landing-settled.json"} {
		record, err := readBlockingCallRecord(filepath.Join(durableDir, name))
		if err == nil && record != nil && blockingCallString(record, "call_id") == callID {
			return false
		}
	}
	return true
}

func readBlockingCallRecord(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, err
	}
	if record == nil {
		return nil, nil
	}
	return record, nil
}

func newExecWallContext(ctx context.Context, duration time.Duration, endingCapability string, withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)) (context.Context, context.CancelFunc, *pauseableWall) {
	if endingCapability == EndingCallBlocks && withTimeout == nil {
		wallCtx, wallCancel := context.WithCancel(ctx)
		return wallCtx, wallCancel, newPauseableWall(duration, wallCancel)
	}
	if withTimeout == nil {
		withTimeout = context.WithTimeout
	}
	runCtx, cancel := withTimeout(ctx, duration)
	return runCtx, cancel, nil
}

type pauseableWall struct {
	timer     *time.Timer
	ch        <-chan time.Time
	remaining time.Duration
	startedAt time.Time
	cancel    context.CancelFunc
}

func newPauseableWall(duration time.Duration, cancel context.CancelFunc) *pauseableWall {
	w := &pauseableWall{remaining: duration, cancel: cancel}
	w.resume()
	return w
}

func (w *pauseableWall) pause() {
	if w == nil || w.startedAt.IsZero() {
		return
	}
	if w.timer != nil {
		if !w.timer.Stop() {
			select {
			case <-w.timer.C:
			default:
			}
		}
	}
	w.remaining -= time.Since(w.startedAt)
	if w.remaining < 0 {
		w.remaining = 0
	}
	w.ch = nil
	w.startedAt = time.Time{}
}

func (w *pauseableWall) resume() {
	if w == nil || !w.startedAt.IsZero() {
		return
	}
	if w.remaining <= 0 {
		w.timer = time.NewTimer(0)
		w.ch = w.timer.C
		w.startedAt = time.Now()
		return
	}
	w.timer = time.NewTimer(w.remaining)
	w.ch = w.timer.C
	w.startedAt = time.Now()
}

func (w *pauseableWall) stop() {
	if w == nil || w.timer == nil {
		return
	}
	w.timer.Stop()
	w.ch = nil
}

func blockingCallString(record map[string]any, key string) string {
	value, _ := record[key].(string)
	return strings.TrimSpace(value)
}

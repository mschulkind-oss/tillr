package heavyrun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

var heavyLegacyNonceSeq atomic.Uint64

func NextHeavyLegacyNonce() string {
	return fmt.Sprintf("%d-%d", time.Now().UnixNano(), heavyLegacyNonceSeq.Add(1))
}

func StartHeavyReplayProgressWatcher(ctx context.Context, progressPath, checkID string) func() {
	if progressPath == "" || checkID == "" || !HasHeavyStoreProgress(ctx) {
		return func() {}
	}
	var lastSeq, lastUnits int
	pollOnce := func() {
		raw, err := os.ReadFile(progressPath)
		if err != nil {
			return
		}
		var snap struct {
			Seq            int `json:"seq"`
			CompletedUnits int `json:"completed_units"`
		}
		if err := json.Unmarshal(raw, &snap); err != nil {
			return
		}
		if snap.Seq > lastSeq && snap.CompletedUnits > lastUnits {
			lastSeq = snap.Seq
			lastUnits = snap.CompletedUnits
			HeavyStoreStepProgress(ctx, checkID, "running")
		}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				pollOnce()
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				pollOnce()
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func HeavyProgressFilePath(laneRoot, rev string) string {
	return filepath.Join(laneRoot, ".rolling", "logs", rev, "heavy-progress.json")
}

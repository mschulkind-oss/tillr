package fixerloop

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestDefectProbeStateConcurrent(t *testing.T) {
	var s DefectProbeState
	now := time.Unix(1_700_000_000, 0).UTC()

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 100 {
				id := fmt.Sprintf("defect-%d", i%4)
				tip := fmt.Sprintf("tip-%d", (worker+i)%3)
				ts := now.Add(time.Duration(i) * time.Minute)
				_ = s.ShouldProbe(id, tip, ts)
				s.Record(id, tip, ts)
			}
		}(g)
	}
	wg.Wait()

	// Cooldown behavior check.
	var state DefectProbeState
	if !state.ShouldProbe("defect-1", "sha-a", now) {
		t.Fatal("initial ShouldProbe = false, want true")
	}
	state.Record("defect-1", "sha-a", now)
	if state.ShouldProbe("defect-1", "sha-a", now.Add(DefectProbeCooldown-time.Second)) {
		t.Fatal("ShouldProbe before cooldown = true, want false")
	}
	if !state.ShouldProbe("defect-1", "sha-a", now.Add(DefectProbeCooldown)) {
		t.Fatal("ShouldProbe at cooldown = false, want true")
	}
	if !state.ShouldProbe("defect-1", "sha-b", now.Add(time.Second)) {
		t.Fatal("ShouldProbe on new tip = false, want true")
	}
}

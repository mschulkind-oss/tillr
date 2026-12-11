package drain

import "testing"

func TestPruneLoopStateDropsEndedRunsAndCapsCaches(t *testing.T) {
	l := &Loop{
		active:           map[string]bool{"run-live": true},
		stoppedRuns:      map[string]bool{"run-live": true, "run-done": true},
		staleBaseChecked: map[string]bool{},
		infraLines:       map[string]string{},
	}
	for i := 0; i < loopStateCacheCap+50; i++ {
		k := string(rune('a'+i%26)) + "-" + itoaLoop(i)
		l.staleBaseChecked[k] = true
		l.infraLines[k] = "x"
	}
	l.pruneLoopState()
	if len(l.stoppedRuns) != 1 || !l.stoppedRuns["run-live"] {
		t.Fatalf("stoppedRuns = %v", l.stoppedRuns)
	}
	if len(l.staleBaseChecked) != loopStateCacheCap || len(l.infraLines) != loopStateCacheCap {
		t.Fatalf("caches not capped: %d %d", len(l.staleBaseChecked), len(l.infraLines))
	}
}

func itoaLoop(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

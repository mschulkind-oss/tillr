package drain

import (
	"fmt"
	"testing"
	"time"
)

// A loop built for one lane used to buffer max(4, 2*lanes) completions, so a
// finishing worker blocked once a scale-up put more workers in flight than that.
func TestCompletionQueueNeverBlocksAFinishingWorker(t *testing.T) {
	_, l := passFixture(t, "item-b")
	l.cfg.Lanes = []string{"lane-1"}
	const pushes = 64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < pushes; i++ {
			l.sendCompletion(t.Context(), runCompletion{id: fmt.Sprintf("run-%d", i)})
		}
	}()
	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("a finishing worker blocked on the completion queue")
	}
	if got := l.completions.Len(); got != pushes {
		t.Fatalf("queued completions = %d, want %d", got, pushes)
	}
	for i := 0; i < pushes; i++ {
		c, ok := l.completions.TryPop()
		if !ok || c.id != fmt.Sprintf("run-%d", i) {
			t.Fatalf("completion %d = %q, %v; want run-%d in order", i, c.id, ok, i)
		}
	}
}

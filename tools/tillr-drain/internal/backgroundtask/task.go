package backgroundtask

import (
	"sync"
	"sync/atomic"
)

// Task runs report-only or housekeeping work off the synchronous
// dispatch path. At most one run is in flight: a Trigger that arrives while a
// run is still going is dropped, so a slow run never queues behind itself and
// the next pass simply tries again. Wait joins every run started so far, so
// the loop can finish its output before it exits.
type Task struct {
	running atomic.Bool
	wg      sync.WaitGroup
}

// Trigger starts fn in its own goroutine and returns at once. It reports
// whether fn was started; it reports false when a previous run is in flight.
func (b *Task) Trigger(fn func()) bool {
	if !b.running.CompareAndSwap(false, true) {
		return false
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer b.running.Store(false)
		fn()
	}()
	return true
}

// Wait blocks until every run started by Trigger has returned.
func (b *Task) Wait() {
	b.wg.Wait()
}

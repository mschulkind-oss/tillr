package store

import (
	"context"
	"path/filepath"
	"sync"
	"time"
)

// The read fence lets a checkpoint owner restart the write-ahead log (WAL) while this process
// reads the store densely. SQLite restarts the log only when no connection holds one of its
// reader slots at the instant the restart write commits, and it looks once; a loop whose
// goroutines hold a slot most of the time, each for a few milliseconds, defeats that probe
// cycle after cycle (docs/design/store-checkpoint-restart.md, section 1).
//
// The fence is a short pause on this process's new reads of one store, never a lock anything
// depends on for correctness. An owner cycle closes it for two brief beats and reopens it at
// once when the readers in flight have finished, or when the cycle's budget
// (checkpointFenceBudget) runs out, so a read that never ends costs the cycle at most that
// budget and never stalls the loop's heartbeat.
//
// What waits at the fence: a top-level read transaction or query on an ordinary connection.
// What never does: write transactions, a goroutine that holds a write (HoldsWrite), a nested
// read on a goroutine that already holds a lease on the fence (it would wait on itself), and
// the owner's own connections (they carry no fence).

// checkpointFenceBudget is the most one owner cycle waits for reads in flight, shared by its
// two beats. It runs on its own timer, never on the caller's context.
const checkpointFenceBudget = 250 * time.Millisecond

type readFence struct {
	mu     sync.Mutex
	closed bool
	gate   chan struct{} // closed when the fence reopens; non-nil while closed
	idle   chan struct{} // closed when the last lease ends while a drain waits
	active int           // leases held
	held   map[int64]int // leases held, by goroutine id
}

var readFences sync.Map // canonical store path -> *readFence

// canonicalStorePath names the store at path the way the process's other per-store registries
// do: absolute, symlinks resolved when they resolve, and cleaned.
func canonicalStorePath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path)
}

func fenceFor(path string) *readFence {
	key := canonicalStorePath(path)
	if f, ok := readFences.Load(key); ok {
		return f.(*readFence)
	}
	f, _ := readFences.LoadOrStore(key, &readFence{held: map[int64]int{}})
	return f.(*readFence)
}

// acquire admits one read, waiting while the fence is closed unless the caller is exempt. It
// answers the function that ends the lease, safe to call more than once.
func (f *readFence) acquire(ctx context.Context) (func(), error) {
	me := goroutineID()
	for {
		f.mu.Lock()
		if !f.closed || f.held[me] > 0 || HoldsWrite() {
			f.active++
			f.held[me]++
			f.mu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { f.release(me) }) }, nil
		}
		gate := f.gate
		f.mu.Unlock()
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (f *readFence) release(me int64) {
	f.mu.Lock()
	f.active--
	if f.held[me]--; f.held[me] <= 0 {
		delete(f.held, me)
	}
	if f.active == 0 && f.idle != nil {
		close(f.idle)
		f.idle = nil
	}
	f.mu.Unlock()
}

// holdAndDrain closes the fence to new reads and waits until the reads in flight have ended.
// It answers false, with the fence already reopened, when ctx ended or budget ran out first;
// the wait is subtracted from budget. The wait runs on a timer of its own.
func (f *readFence) holdAndDrain(ctx context.Context, budget *time.Duration) bool {
	f.mu.Lock()
	if !f.closed {
		f.closed, f.gate = true, make(chan struct{})
	}
	if f.active == 0 {
		f.mu.Unlock()
		return true
	}
	if f.idle == nil {
		f.idle = make(chan struct{})
	}
	idle := f.idle
	f.mu.Unlock()
	if *budget <= 0 {
		f.reopen()
		return false
	}
	start := time.Now()
	timer := time.NewTimer(*budget)
	defer timer.Stop()
	drained := false
	select {
	case <-idle:
		drained = true
	case <-timer.C:
	case <-ctx.Done():
	}
	if *budget -= time.Since(start); *budget < 0 {
		*budget = 0
	}
	if !drained {
		f.reopen()
	}
	return drained
}

// reopen lets every waiting read go. It is safe to call when the fence is open.
func (f *readFence) reopen() {
	f.mu.Lock()
	if f.closed {
		f.closed = false
		close(f.gate)
		f.gate = nil
	}
	f.mu.Unlock()
}

// fenceForOpen answers the fence a handle opened with cfg waits at: none for the checkpoint
// owner's own connections.
func fenceForOpen(path string, cfg openConfig) *readFence {
	if cfg.owner {
		return nil
	}
	return fenceFor(path)
}

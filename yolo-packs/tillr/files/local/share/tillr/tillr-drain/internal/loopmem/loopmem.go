package loopmem

import (
	"os"
	"runtime"
	"runtime/debug"
	"time"
)

// Prune deletes every entry of m whose key keep rejects and answers how many it removed.
// A nil map or nil keep removes nothing.
func Prune[K comparable, V any](m map[K]V, keep func(K) bool) int {
	if keep == nil {
		return 0
	}
	removed := 0
	for k := range m {
		if !keep(k) {
			delete(m, k)
			removed++
		}
	}
	return removed
}

// Cap deletes arbitrary entries of m until at most max remain and answers how many it
// removed. It bounds a cache whose entries are only an optimization: a dropped entry is
// recomputed, never wrong. A negative max is treated as zero.
func Cap[K comparable, V any](m map[K]V, max int) int {
	if max < 0 {
		max = 0
	}
	removed := 0
	for k := range m {
		if len(m) <= max {
			break
		}
		delete(m, k)
		removed++
	}
	return removed
}

const (
	// DefaultLimitBytes is the soft memory limit set when GOMEMLIMIT is unset.
	DefaultLimitBytes int64 = 1 << 30
	// DefaultIdleThreshold is the idle-but-unreleased heap that triggers a scavenge.
	DefaultIdleThreshold uint64 = 256 << 20
	// DefaultInterval is how often the scavenger samples the heap.
	DefaultInterval = time.Minute
)

// ConfigureLimit sets a soft memory limit of limit bytes when env (the value of
// GOMEMLIMIT) is empty and answers the limit it set, or 0 when it left the runtime's own
// setting alone. set is debug.SetMemoryLimit in production.
func ConfigureLimit(env string, limit int64, set func(int64) int64) int64 {
	if env != "" || limit <= 0 || set == nil {
		return 0
	}
	set(limit)
	return limit
}

// ShouldScavenge says whether idle heap (memory the runtime holds but is not using)
// exceeds threshold. A zero threshold never triggers.
func ShouldScavenge(m runtime.MemStats, threshold uint64) bool {
	if threshold == 0 || m.HeapIdle < m.HeapReleased {
		return false
	}
	return m.HeapIdle-m.HeapReleased > threshold
}

// Scavenger samples heap statistics and frees idle memory over the threshold.
type Scavenger struct {
	Threshold uint64
	Read      func(*runtime.MemStats)
	Free      func()
}

// Tick samples once and frees when idle unreleased heap exceeds the threshold; it
// answers whether it freed.
func (s Scavenger) Tick() bool {
	var m runtime.MemStats
	s.Read(&m)
	if !ShouldScavenge(m, s.Threshold) {
		return false
	}
	s.Free()
	return true
}

// Start configures the limit from the environment and runs the scavenger every interval
// until stop closes. It answers when the goroutine has been launched.
func Start(stop <-chan struct{}, interval time.Duration) {
	ConfigureLimit(os.Getenv("GOMEMLIMIT"), DefaultLimitBytes, debug.SetMemoryLimit)
	s := Scavenger{Threshold: DefaultIdleThreshold, Read: runtime.ReadMemStats, Free: debug.FreeOSMemory}
	if interval <= 0 {
		interval = DefaultInterval
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				s.Tick()
			}
		}
	}()
}

package gateland

import (
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultMaxConcurrentGates is the default cap on concurrent ordinary heavy
	// candidate gates. Fast/docs-only gates bypass this cap via the dedicated
	// fast pool, and express/trunk-repair gates also have dedicated reserved slots.
	DefaultMaxConcurrentGates = 4

	// DefaultReservedGateSlots is the default number of dedicated heavy slots
	// reserved for express and trunk-repair gates on top of ordinary slots.
	DefaultReservedGateSlots = 2

	// DefaultFastGateSlots is the default number of dedicated slots for
	// lightweight/fast gates (docs, Markdown, and non-code config changes) so
	// short gates never wait behind long-running code test suites.
	DefaultFastGateSlots = 2

	// DefaultKeepWarmThreshold is the elapsed time since a lane's last LLM turn
	// after which an ordinary waiter receives keep-warm priority boost so local
	// gate queueing does not push warm sessions past the 5-minute prompt-cache TTL.
	DefaultKeepWarmThreshold = 3 * time.Minute

	defaultQueueWaitRingSize = 128
)

// GateTier orders heavy gate admission strictly by urgency.
type GateTier int

const (
	// GateTierTrunkRepair is the highest priority: trunk fixers, reverts,
	// disables, and fixer-gate checks.
	GateTierTrunkRepair GateTier = 0
	// GateTierExpress is the next priority: express items.
	GateTierExpress GateTier = 1
	// GateTierOrdinary is the standard queue tier: ordinary items ordered by
	// rank/place.
	GateTierOrdinary GateTier = 2
)

// GatePriority classifies a gate caller's pool and priority order.
type GatePriority struct {
	Tier          GateTier
	Rank          string
	Place         int
	Fast          bool
	LastLLMTurnAt time.Time
}

// IsKeepWarm reports whether p's last LLM turn has reached threshold, meaning
// the session is approaching the 5-minute prompt-cache TTL and should be boosted
// ahead of freshly-returned ordinary waiters.
func (p GatePriority) IsKeepWarm(now time.Time, threshold time.Duration) bool {
	if threshold <= 0 || p.LastLLMTurnAt.IsZero() {
		return false
	}
	return now.Sub(p.LastLLMTurnAt) >= threshold
}

// Before reports whether p has strictly higher priority than other.
func (p GatePriority) Before(other GatePriority) bool {
	if p.Tier != other.Tier {
		return p.Tier < other.Tier
	}
	if p.Rank != other.Rank {
		if p.Rank == "" {
			return false
		}
		if other.Rank == "" {
			return true
		}
		return p.Rank < other.Rank
	}
	if p.Place != other.Place {
		if p.Place <= 0 {
			return false
		}
		if other.Place <= 0 {
			return true
		}
		return p.Place < other.Place
	}
	return false
}

// EqualPriority reports whether p and other have identical priority keys.
func (p GatePriority) EqualPriority(other GatePriority) bool {
	return !p.Before(other) && !other.Before(p)
}

type gateSlotKind uint8

const (
	slotNone gateSlotKind = iota
	slotOrdinary
	slotReserved
	slotFast
)

// GatePermit represents one acquired gate concurrency slot. Calling Release
// returns the slot to the semaphore (handing it directly to the highest-priority
// eligible waiter). Release is safe to call more than once and on a zero permit.
type GatePermit struct {
	QueueWait time.Duration

	sem      *GateSemaphore
	kind     gateSlotKind
	released *atomic.Bool
}

// Release returns the permit's slot to its semaphore.
func (p GatePermit) Release() {
	if p.sem == nil || p.kind == slotNone || p.released == nil {
		return
	}
	if !p.released.CompareAndSwap(false, true) {
		return
	}
	p.sem.release(p.kind)
}

type gateGrant struct {
	kind      gateSlotKind
	queueWait time.Duration
}

type gateWaiter struct {
	pri        GatePriority
	seq        uint64
	enqueuedAt time.Time
	granted    chan gateGrant
	queued     bool
}

func baseWaiterBefore(a, b *gateWaiter) bool {
	if a.pri.Before(b.pri) {
		return true
	}
	if b.pri.Before(a.pri) {
		return false
	}
	return a.seq < b.seq
}

func waiterBefore(a, b *gateWaiter, now time.Time, keepWarmThreshold time.Duration) bool {
	if a.pri.Tier != b.pri.Tier {
		return a.pri.Tier < b.pri.Tier
	}
	if a.pri.Tier == GateTierOrdinary && keepWarmThreshold > 0 {
		aWarm := a.pri.IsKeepWarm(now, keepWarmThreshold)
		bWarm := b.pri.IsKeepWarm(now, keepWarmThreshold)
		if aWarm != bWarm {
			return aWarm
		}
	}
	return baseWaiterBefore(a, b)
}

// GateSemaphore bounds concurrent gate executions across three tiers:
//  1. Fast pool: dedicated slots for lightweight/docs-only/config-only gates
//     that bypass the heavy cap.
//  2. Reserved heavy pool: dedicated slots for express and trunk-repair gates
//     (which can also claim ordinary slots ahead of ordinary waiters).
//  3. Ordinary heavy pool: capped at ordinaryCap, admitted strictly by
//     GatePriority with cache-TTL keep-warm boost and FIFO tie-breaking.
type GateSemaphore struct {
	ordinaryCap int
	reservedCap int
	fastCap     int

	mu                sync.Mutex
	keepWarmThreshold time.Duration
	nowFn             func() time.Time
	ordinaryInFlight  int
	reservedInFlight  int
	fastInFlight      int
	nextSeq           uint64
	heavyWaiters      []*gateWaiter
	fastWaiters       []*gateWaiter
	keepWarmBoosts    int64
	waitRing          []int64
	waitRingIdx       int
	waitRingCount     int
}

// NewGateSemaphore returns a 3-tier GateSemaphore with ordinaryCap ordinary
// heavy slots (defaulting to DefaultMaxConcurrentGates when <= 0),
// DefaultReservedGateSlots reserved slots for express/trunk-repair gates, and
// DefaultFastGateSlots dedicated fast slots for docs/config-only gates.
func NewGateSemaphore(ordinaryCap int) *GateSemaphore {
	if ordinaryCap <= 0 {
		ordinaryCap = DefaultMaxConcurrentGates
	}
	return NewGateSemaphoreWithPools(ordinaryCap, DefaultReservedGateSlots, DefaultFastGateSlots)
}

// NewGateSemaphoreWithPools returns a GateSemaphore with explicit pool sizes.
// ordinaryCap defaults to DefaultMaxConcurrentGates when <= 0; reservedCap and
// fastCap may be 0 to disable those dedicated pools in tests.
func NewGateSemaphoreWithPools(ordinaryCap, reservedCap, fastCap int) *GateSemaphore {
	if ordinaryCap <= 0 {
		ordinaryCap = DefaultMaxConcurrentGates
	}
	if reservedCap < 0 {
		reservedCap = 0
	}
	if fastCap < 0 {
		fastCap = 0
	}
	return &GateSemaphore{
		ordinaryCap:       ordinaryCap,
		reservedCap:       reservedCap,
		fastCap:           fastCap,
		keepWarmThreshold: DefaultKeepWarmThreshold,
		nowFn:             time.Now,
		waitRing:          make([]int64, defaultQueueWaitRingSize),
	}
}

// SetKeepWarmThreshold overrides the elapsed-time threshold since LastLLMTurnAt
// that triggers keep-warm boost for ordinary waiters. A duration <= 0 disables
// keep-warm boost.
func (s *GateSemaphore) SetKeepWarmThreshold(d time.Duration) {
	s.mu.Lock()
	s.keepWarmThreshold = d
	s.mu.Unlock()
}

// SetClock overrides the wall clock used for keep-warm evaluation and queue-wait
// measurement. Passing nil restores time.Now.
func (s *GateSemaphore) SetClock(fn func() time.Time) {
	s.mu.Lock()
	if fn == nil {
		s.nowFn = time.Now
	} else {
		s.nowFn = fn
	}
	s.mu.Unlock()
}

func (s *GateSemaphore) nowLocked() time.Time {
	if s.nowFn == nil {
		return time.Now()
	}
	return s.nowFn()
}

func (s *GateSemaphore) recordQueueWaitLocked(d time.Duration) {
	if len(s.waitRing) == 0 {
		return
	}
	ms := d.Milliseconds()
	if ms < 0 {
		ms = 0
	}
	s.waitRing[s.waitRingIdx] = ms
	s.waitRingIdx = (s.waitRingIdx + 1) % len(s.waitRing)
	if s.waitRingCount < len(s.waitRing) {
		s.waitRingCount++
	}
}

func (s *GateSemaphore) newPermit(kind gateSlotKind, queueWait time.Duration) GatePermit {
	if queueWait < 0 {
		queueWait = 0
	}
	return GatePermit{
		QueueWait: queueWait,
		sem:       s,
		kind:      kind,
		released:  &atomic.Bool{},
	}
}

// tryAcquireLocked attempts to acquire a slot immediately without waiting.
// Caller must hold s.mu.
func (s *GateSemaphore) tryAcquireLocked(pri GatePriority) (GatePermit, bool) {
	if pri.Fast && s.fastCap > 0 {
		if s.fastInFlight < s.fastCap && len(s.fastWaiters) == 0 {
			s.fastInFlight++
			s.recordQueueWaitLocked(0)
			return s.newPermit(slotFast, 0), true
		}
		return GatePermit{}, false
	}

	if pri.Tier <= GateTierExpress {
		if s.reservedInFlight < s.reservedCap {
			s.reservedInFlight++
			s.recordQueueWaitLocked(0)
			return s.newPermit(slotReserved, 0), true
		}
		if s.ordinaryInFlight < s.ordinaryCap && len(s.heavyWaiters) == 0 {
			s.ordinaryInFlight++
			s.recordQueueWaitLocked(0)
			return s.newPermit(slotOrdinary, 0), true
		}
		return GatePermit{}, false
	}

	if s.ordinaryInFlight < s.ordinaryCap && len(s.heavyWaiters) == 0 {
		s.ordinaryInFlight++
		s.recordQueueWaitLocked(0)
		return s.newPermit(slotOrdinary, 0), true
	}
	return GatePermit{}, false
}

// AcquireAdopted records a gate slot that is already running (e.g. an adopted
// detached gate across restart) without blocking, even if in-flight count
// temporarily exceeds capacity. Callers must release the returned permit when
// the adopted gate completes.
func (s *GateSemaphore) AcquireAdopted(pri GatePriority) GatePermit {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pri.Fast && s.fastCap > 0 {
		s.fastInFlight++
		s.recordQueueWaitLocked(0)
		return s.newPermit(slotFast, 0)
	}
	if pri.Tier <= GateTierExpress && s.reservedInFlight < s.reservedCap {
		s.reservedInFlight++
		s.recordQueueWaitLocked(0)
		return s.newPermit(slotReserved, 0)
	}
	s.ordinaryInFlight++
	s.recordQueueWaitLocked(0)
	return s.newPermit(slotOrdinary, 0)
}

// Acquire blocks until a slot eligible for pri is available or ctx is done.
// On cancellation, any queued waiter is removed immediately without leaking a
// permit or waking the wrong waiter.
func (s *GateSemaphore) Acquire(ctx context.Context, pri GatePriority) (GatePermit, error) {
	if err := ctx.Err(); err != nil {
		return GatePermit{}, err
	}
	s.mu.Lock()
	if permit, ok := s.tryAcquireLocked(pri); ok {
		s.mu.Unlock()
		return permit, nil
	}
	now := s.nowLocked()
	if pri.Fast && s.fastCap > 0 {
		w := &gateWaiter{
			pri:        pri,
			seq:        s.nextSeq,
			enqueuedAt: now,
			granted:    make(chan gateGrant, 1),
			queued:     true,
		}
		s.nextSeq++
		s.fastWaiters = append(s.fastWaiters, w)
		s.mu.Unlock()
		return s.awaitWaiter(ctx, w, &s.fastWaiters)
	}

	w := &gateWaiter{
		pri:        pri,
		seq:        s.nextSeq,
		enqueuedAt: now,
		granted:    make(chan gateGrant, 1),
		queued:     true,
	}
	s.nextSeq++
	s.heavyWaiters = append(s.heavyWaiters, w)
	s.mu.Unlock()
	return s.awaitWaiter(ctx, w, &s.heavyWaiters)
}

func removeWaiterLocked(q *[]*gateWaiter, target *gateWaiter) {
	waiters := *q
	for i, w := range waiters {
		if w == target {
			last := len(waiters) - 1
			waiters[i] = waiters[last]
			waiters[last] = nil
			*q = waiters[:last]
			return
		}
	}
}

func (s *GateSemaphore) popBestWaiterLocked(q *[]*gateWaiter, now time.Time, maxTier GateTier) (*gateWaiter, bool) {
	waiters := *q
	bestIdx := -1
	for i, w := range waiters {
		if w.pri.Tier > maxTier {
			continue
		}
		if bestIdx < 0 || waiterBefore(w, waiters[bestIdx], now, s.keepWarmThreshold) {
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return nil, false
	}
	best := waiters[bestIdx]
	if best.pri.Tier == GateTierOrdinary && best.pri.IsKeepWarm(now, s.keepWarmThreshold) {
		for i, other := range waiters {
			if i == bestIdx {
				continue
			}
			if other.pri.Tier == GateTierOrdinary && !other.pri.IsKeepWarm(now, s.keepWarmThreshold) && baseWaiterBefore(other, best) {
				s.keepWarmBoosts++
				break
			}
		}
	}
	last := len(waiters) - 1
	waiters[bestIdx] = waiters[last]
	waiters[last] = nil
	*q = waiters[:last]
	return best, true
}

func (s *GateSemaphore) awaitWaiter(ctx context.Context, w *gateWaiter, q *[]*gateWaiter) (GatePermit, error) {
	select {
	case g := <-w.granted:
		return s.newPermit(g.kind, g.queueWait), nil
	case <-ctx.Done():
		s.mu.Lock()
		if w.queued {
			removeWaiterLocked(q, w)
			w.queued = false
			s.mu.Unlock()
			return GatePermit{}, ctx.Err()
		}
		// Hand-off raced with cancellation: return the already-granted slot so
		// it is handed to the next highest-priority waiter without leaking.
		g := <-w.granted
		s.releaseLocked(g.kind)
		s.mu.Unlock()
		return GatePermit{}, ctx.Err()
	}
}

func (s *GateSemaphore) release(kind gateSlotKind) {
	s.mu.Lock()
	s.releaseLocked(kind)
	s.mu.Unlock()
}

func (s *GateSemaphore) releaseLocked(kind gateSlotKind) {
	now := s.nowLocked()
	switch kind {
	case slotFast:
		if s.fastInFlight <= s.fastCap {
			if w, ok := s.popBestWaiterLocked(&s.fastWaiters, now, GateTierOrdinary); ok {
				w.queued = false
				wait := now.Sub(w.enqueuedAt)
				if wait < 0 {
					wait = 0
				}
				s.recordQueueWaitLocked(wait)
				w.granted <- gateGrant{kind: slotFast, queueWait: wait}
				return
			}
		}
		if s.fastInFlight > 0 {
			s.fastInFlight--
		}
	case slotOrdinary:
		if s.ordinaryInFlight <= s.ordinaryCap {
			if w, ok := s.popBestWaiterLocked(&s.heavyWaiters, now, GateTierOrdinary); ok {
				w.queued = false
				wait := now.Sub(w.enqueuedAt)
				if wait < 0 {
					wait = 0
				}
				s.recordQueueWaitLocked(wait)
				w.granted <- gateGrant{kind: slotOrdinary, queueWait: wait}
				return
			}
		}
		if s.ordinaryInFlight > 0 {
			s.ordinaryInFlight--
		}
	case slotReserved:
		if s.reservedInFlight <= s.reservedCap {
			if w, ok := s.popBestWaiterLocked(&s.heavyWaiters, now, GateTierExpress); ok {
				w.queued = false
				wait := now.Sub(w.enqueuedAt)
				if wait < 0 {
					wait = 0
				}
				s.recordQueueWaitLocked(wait)
				w.granted <- gateGrant{kind: slotReserved, queueWait: wait}
				return
			}
		}
		if s.reservedInFlight > 0 {
			s.reservedInFlight--
		}
	}
}

// GateSemaphoreStats is a lightweight telemetry snapshot of semaphore occupancy,
// queue-wait latency percentiles, and keep-warm priority promotions.
type GateSemaphoreStats struct {
	QueueWaitP50MS int64 `json:"queue_wait_p50_ms"`
	QueueWaitP90MS int64 `json:"queue_wait_p90_ms"`
	KeepWarmBoosts int64 `json:"keep_warm_boosts"`
	Active         int   `json:"active"`
	Waiting        int   `json:"waiting"`
}

// Stats returns point-in-time queue-wait percentiles, keep-warm boost count,
// and active/waiting slot counts.
func (s *GateSemaphore) Stats() GateSemaphoreStats {
	s.mu.Lock()
	active := s.ordinaryInFlight + s.reservedInFlight + s.fastInFlight
	waiting := len(s.heavyWaiters) + len(s.fastWaiters)
	boosts := s.keepWarmBoosts
	n := s.waitRingCount
	var samples []int64
	if n > 0 {
		samples = make([]int64, n)
		copy(samples, s.waitRing[:n])
	}
	s.mu.Unlock()

	if len(samples) > 0 {
		slices.Sort(samples)
	}
	return GateSemaphoreStats{
		QueueWaitP50MS: percentileMS(samples, 0.50),
		QueueWaitP90MS: percentileMS(samples, 0.90),
		KeepWarmBoosts: boosts,
		Active:         active,
		Waiting:        waiting,
	}
}

func percentileMS(sorted []int64, p float64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 1 {
		return sorted[n-1]
	}
	idx := int(math.Ceil(p*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

// Snapshot returns current in-flight and queued counts for diagnostics and tests.
type GateSemaphoreSnapshot struct {
	OrdinaryInFlight int
	ReservedInFlight int
	FastInFlight     int
	HeavyQueued      int
	FastQueued       int
}

// Snapshot returns a point-in-time view of semaphore occupancy.
func (s *GateSemaphore) Snapshot() GateSemaphoreSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return GateSemaphoreSnapshot{
		OrdinaryInFlight: s.ordinaryInFlight,
		ReservedInFlight: s.reservedInFlight,
		FastInFlight:     s.fastInFlight,
		HeavyQueued:      len(s.heavyWaiters),
		FastQueued:       len(s.fastWaiters),
	}
}

var heavyManifestBasenames = map[string]bool{
	"go.mod":            true,
	"go.sum":            true,
	"go.work":           true,
	"go.work.sum":       true,
	"package.json":      true,
	"package-lock.json": true,
	"pnpm-lock.yaml":    true,
	"yarn.lock":         true,
	"tsconfig.json":     true,
	"cargo.toml":        true,
	"cargo.lock":        true,
	"pyproject.toml":    true,
	"makefile":          true,
	"justfile":          true,
	"dockerfile":        true,
}

// IsFastGatePaths reports whether every changed path in a candidate is a
// lightweight non-code document, asset, or plain config file that does not
// trigger slow code test suites. An empty slice returns false conservatively.
func IsFastGatePaths(paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	for _, raw := range paths {
		p := filepath.ToSlash(strings.TrimSpace(raw))
		if p == "" {
			return false
		}
		base := strings.ToLower(filepath.Base(p))
		if heavyManifestBasenames[base] {
			return false
		}
		ext := strings.ToLower(filepath.Ext(base))
		switch ext {
		case ".md", ".mdx", ".txt", ".rst", ".adoc", ".svg", ".png", ".jpg", ".jpeg", ".webp", ".gif":
			continue
		case ".json", ".toml", ".yaml", ".yml", ".ini", ".cfg", ".conf", ".list":
			// Gate check declarations and edge maps can trigger Go/suite checks.
			if strings.HasPrefix(p, "tools/gate/") || strings.Contains(p, "/tools/gate/") {
				return false
			}
			continue
		default:
			switch base {
			case ".gitignore", ".gitattributes", ".editorconfig":
				continue
			default:
				return false
			}
		}
	}
	return true
}

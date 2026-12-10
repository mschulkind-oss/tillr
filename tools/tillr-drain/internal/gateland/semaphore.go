package gateland

import (
	"container/heap"
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	Tier  GateTier
	Rank  string
	Place int
	Fast  bool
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

type gateWaiter struct {
	pri     GatePriority
	seq     uint64
	granted chan gateSlotKind
	index   int
	queued  bool
}

type waiterHeap []*gateWaiter

func (h waiterHeap) Len() int { return len(h) }

func (h waiterHeap) Less(i, j int) bool {
	if h[i].pri.Before(h[j].pri) {
		return true
	}
	if h[j].pri.Before(h[i].pri) {
		return false
	}
	return h[i].seq < h[j].seq
}

func (h waiterHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index = i
	h[j].index = j
}

func (h *waiterHeap) Push(x any) {
	w := x.(*gateWaiter)
	w.index = len(*h)
	*h = append(*h, w)
}

func (h *waiterHeap) Pop() any {
	old := *h
	n := len(old)
	w := old[n-1]
	old[n-1] = nil
	w.index = -1
	*h = old[:n-1]
	return w
}

// GateSemaphore bounds concurrent gate executions across three tiers:
//  1. Fast pool: dedicated slots for lightweight/docs-only/config-only gates
//     that bypass the heavy cap.
//  2. Reserved heavy pool: dedicated slots for express and trunk-repair gates
//     (which can also claim ordinary slots ahead of ordinary waiters).
//  3. Ordinary heavy pool: capped at ordinaryCap, admitted strictly by
//     GatePriority with FIFO tie-breaking.
type GateSemaphore struct {
	ordinaryCap int
	reservedCap int
	fastCap     int

	mu               sync.Mutex
	ordinaryInFlight int
	reservedInFlight int
	fastInFlight     int
	nextSeq          uint64
	heavyWaiters     waiterHeap
	fastWaiters      waiterHeap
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
		ordinaryCap: ordinaryCap,
		reservedCap: reservedCap,
		fastCap:     fastCap,
	}
}

func (s *GateSemaphore) newPermit(kind gateSlotKind) GatePermit {
	return GatePermit{
		sem:      s,
		kind:     kind,
		released: &atomic.Bool{},
	}
}

// Acquire blocks until a slot eligible for pri is available or ctx is done.
// On cancellation, any queued waiter is removed immediately without leaking a
// permit or waking the wrong waiter.
func (s *GateSemaphore) Acquire(ctx context.Context, pri GatePriority) (GatePermit, error) {
	if err := ctx.Err(); err != nil {
		return GatePermit{}, err
	}
	s.mu.Lock()
	if pri.Fast && s.fastCap > 0 {
		if s.fastInFlight < s.fastCap && len(s.fastWaiters) == 0 {
			s.fastInFlight++
			s.mu.Unlock()
			return s.newPermit(slotFast), nil
		}
		w := &gateWaiter{
			pri:     pri,
			seq:     s.nextSeq,
			granted: make(chan gateSlotKind, 1),
			queued:  true,
		}
		s.nextSeq++
		heap.Push(&s.fastWaiters, w)
		s.mu.Unlock()
		return s.awaitWaiter(ctx, w, &s.fastWaiters)
	}

	if pri.Tier <= GateTierExpress {
		if s.reservedInFlight < s.reservedCap {
			s.reservedInFlight++
			s.mu.Unlock()
			return s.newPermit(slotReserved), nil
		}
		if s.ordinaryInFlight < s.ordinaryCap && len(s.heavyWaiters) == 0 {
			s.ordinaryInFlight++
			s.mu.Unlock()
			return s.newPermit(slotOrdinary), nil
		}
	} else {
		if s.ordinaryInFlight < s.ordinaryCap && len(s.heavyWaiters) == 0 {
			s.ordinaryInFlight++
			s.mu.Unlock()
			return s.newPermit(slotOrdinary), nil
		}
	}

	w := &gateWaiter{
		pri:     pri,
		seq:     s.nextSeq,
		granted: make(chan gateSlotKind, 1),
		queued:  true,
	}
	s.nextSeq++
	heap.Push(&s.heavyWaiters, w)
	s.mu.Unlock()
	return s.awaitWaiter(ctx, w, &s.heavyWaiters)
}

func (s *GateSemaphore) awaitWaiter(ctx context.Context, w *gateWaiter, q *waiterHeap) (GatePermit, error) {
	select {
	case kind := <-w.granted:
		return s.newPermit(kind), nil
	case <-ctx.Done():
		s.mu.Lock()
		if w.queued {
			heap.Remove(q, w.index)
			w.queued = false
			s.mu.Unlock()
			return GatePermit{}, ctx.Err()
		}
		// Hand-off raced with cancellation: return the already-granted slot so
		// it is handed to the next highest-priority waiter without leaking.
		kind := <-w.granted
		s.releaseLocked(kind)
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
	switch kind {
	case slotFast:
		if len(s.fastWaiters) > 0 {
			w := heap.Pop(&s.fastWaiters).(*gateWaiter)
			w.queued = false
			w.granted <- slotFast
			return
		}
		if s.fastInFlight > 0 {
			s.fastInFlight--
		}
	case slotOrdinary:
		if len(s.heavyWaiters) > 0 {
			w := heap.Pop(&s.heavyWaiters).(*gateWaiter)
			w.queued = false
			w.granted <- slotOrdinary
			return
		}
		if s.ordinaryInFlight > 0 {
			s.ordinaryInFlight--
		}
	case slotReserved:
		// Because heavyWaiters is a min-heap ordered by Tier first, index 0 is
		// guaranteed to be the highest-priority express/trunk-repair waiter if
		// any such waiter is queued.
		if len(s.heavyWaiters) > 0 && s.heavyWaiters[0].pri.Tier <= GateTierExpress {
			w := heap.Pop(&s.heavyWaiters).(*gateWaiter)
			w.queued = false
			w.granted <- slotReserved
			return
		}
		if s.reservedInFlight > 0 {
			s.reservedInFlight--
		}
	}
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

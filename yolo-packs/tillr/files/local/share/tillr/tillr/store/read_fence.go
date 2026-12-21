package store

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The read fence lets a checkpoint owner restart the write-ahead log (WAL) while this process
// reads the store densely. SQLite restarts the log only when no connection holds one of its
// reader slots at the instant the restart write commits, and it looks once; a loop whose
// goroutines hold a slot most of the time, each for a few milliseconds, defeats that probe
// cycle after cycle (docs/reference/store-checkpoint-restart.md, section 1).
//
// The fence is a pause on this process's new reads of one store, never a lock anything
// depends on for correctness. An owner cycle closes it for two writer-preferred beats and
// reopens it at once when the readers in flight have finished, or when the cycle's budget
// (checkpointFenceBudget) runs out, so a read that never ends costs the cycle at most that
// budget and never stalls the loop's heartbeat indefinitely.
//
// What waits at the fence: a top-level read transaction or query on an ordinary connection,
// and the setup of a fresh handle (connecting, pinging, preparing a statement), which loads
// the schema inside a read transaction of its own, and a statement run on a read-only
// connection.
// What never does: write transactions, a goroutine that holds a write (HoldsWrite), a nested
// read on a goroutine that already holds a lease on the fence (it would wait on itself), and
// the owner's own connections (they carry no fence).

// checkpointFenceBudget is the most one owner cycle waits for reads in flight, shared by its
// two beats. It runs on its own timer, never on the caller's context. The budget admits normal
// large reads while the closed, writer-preferred gate prevents new reads replacing them.
const checkpointFenceBudget = 5 * time.Second

type readFence struct {
	mu      sync.Mutex
	closed  bool
	gate    chan struct{} // closed when the fence reopens; non-nil while closed
	idle    chan struct{} // closed when the last lease ends while a drain waits
	active  int           // leases held
	waiting int           // reads waiting at the closed fence
	held    map[int64]int // leases held, by goroutine id
	leases  map[*lease]struct{}
	obs     *cycleObservation // the owner cycle observing reads now, nil when none
}

// lease is one admitted read: what it is, when it began, and the raw program counters of
// the call that began it, kept unresolved so a cycle that restarts the log pays nothing to
// name them.
type lease struct {
	kind  string // "read_tx" or "query"
	start time.Time
	pcs   callers
}

// callers holds the raw program counters above a fence admission; deep enough to pass the
// store's and database/sql's own frames and reach the caller that began the read.
type callers [32]uintptr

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
	f, _ := readFences.LoadOrStore(key, &readFence{held: map[int64]int{}, leases: map[*lease]struct{}{}})
	return f.(*readFence)
}

// acquire admits one read of kind ("read_tx" or "query"), waiting while the fence is closed
// unless the caller is exempt. countStart says whether an observing cycle counts it as a read
// started (a handle's data-version stamp does not: the read transaction that follows it is
// counted). It answers the function that ends the lease, safe to call more than once.
func (f *readFence) acquire(ctx context.Context, kind string, countStart bool) (func(), error) {
	me := goroutineID()
	l := &lease{kind: kind}
	runtime.Callers(2, l.pcs[:])
	for {
		f.mu.Lock()
		if !f.closed || f.held[me] > 0 || HoldsWrite() {
			f.active++
			f.held[me]++
			l.start = time.Now()
			f.leases[l] = struct{}{}
			if f.obs != nil && countStart {
				f.obs.startsTotal++
				f.obs.starts[l.pcs]++
			}
			f.mu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { f.release(me, l) }) }, nil
		}
		gate := f.gate
		f.waiting++
		f.mu.Unlock()
		var err error
		select {
		case <-gate:
		case <-ctx.Done():
			err = ctx.Err()
		}
		f.mu.Lock()
		f.waiting--
		f.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
}

func (f *readFence) release(me int64, l *lease) {
	f.mu.Lock()
	f.active--
	delete(f.leases, l)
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
		f.sampleOpenReads()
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
		f.sampleOpenReads()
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

// A checkpoint cycle that misses the log's restart says which of this process's reads were
// in the way (docs/reference/store-checkpoint-restart.md, section 3): how many top-level reads
// began during the cycle and where, and which reads were still open when a beat ran out of
// budget, or at the restart write when none did. The fence records raw program counters as
// it admits reads; they are named (runtime.CallersFrames) only for a missed cycle, so a cycle
// that restarts the log pays for no symbolication.

// attributionSites is the most call sites a missed cycle records in each list.
const attributionSites = 16

// ReadStartSite is one call site's count of top-level reads begun during a missed cycle.
type ReadStartSite struct {
	Site   string `json:"site"`   // first non-store frame: "<pkg>.<Func> (<file>:<line>)"
	Starts int    `json:"starts"` // top-level reads started at Site during this cycle
}

// OpenReadSite is one call site's reads still open when a missed cycle sampled them.
type OpenReadSite struct {
	Site     string `json:"site"`       // first non-store frame holding the open read
	Kind     string `json:"kind"`       // "read_tx" or "query"
	Count    int    `json:"count"`      // concurrent open handles at Site when sampled
	MaxAgeMs int64  `json:"max_age_ms"` // oldest open handle age at Site in milliseconds
}

// cycleObservation is what one owner cycle saw of this process's reads, unresolved.
type cycleObservation struct {
	startsTotal int
	starts      map[callers]int
	sampled     bool
	open        []openSample
}

type openSample struct {
	kind string
	age  time.Duration
	pcs  callers
}

// symbolications counts missed cycles whose call sites were resolved. It is a test seam,
// so a test can say a restarted cycle resolved none.
var symbolications atomic.Int64

// beginCycle starts observing the reads admitted from now until endCycle.
func (f *readFence) beginCycle() *cycleObservation {
	obs := &cycleObservation{starts: map[callers]int{}}
	f.mu.Lock()
	f.obs = obs
	f.mu.Unlock()
	return obs
}

// sampleOpenReads records the reads open now into the observing cycle, once per cycle: the
// first sample (a beat out of budget, or the restart write) is the one a missed cycle reports.
func (f *readFence) sampleOpenReads() {
	now := time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.obs == nil || f.obs.sampled {
		return
	}
	f.obs.sampled = true
	for l := range f.leases {
		f.obs.open = append(f.obs.open, openSample{kind: l.kind, age: now.Sub(l.start), pcs: l.pcs})
	}
}

// endCycle stops observing and, for a cycle that ran without error and missed the restart
// with neither of its own steps busy, names what it saw into c.
func (f *readFence) endCycle(obs *cycleObservation, c *Checkpointed, err error) {
	f.mu.Lock()
	if f.obs == obs {
		f.obs = nil
	}
	f.mu.Unlock()
	if err != nil || c.Restarted || c.WriterBusy || c.PinBusy {
		return
	}
	obs.resolve(c)
}

// resolve names the observation's call sites into c, each list sorted and capped at
// attributionSites.
func (obs *cycleObservation) resolve(c *Checkpointed) {
	symbolications.Add(1)
	names := map[callers]string{}
	site := func(pcs callers) string {
		if s, ok := names[pcs]; ok {
			return s
		}
		s := callSite(pcs)
		names[pcs] = s
		return s
	}
	starts := map[string]int{}
	for pcs, n := range obs.starts {
		starts[site(pcs)] += n
	}
	c.ReadStartsTotal = obs.startsTotal
	c.ReadStarts = make([]ReadStartSite, 0, len(starts))
	for s, n := range starts {
		c.ReadStarts = append(c.ReadStarts, ReadStartSite{Site: s, Starts: n})
	}
	sort.Slice(c.ReadStarts, func(i, j int) bool {
		a, b := c.ReadStarts[i], c.ReadStarts[j]
		if a.Starts != b.Starts {
			return a.Starts > b.Starts
		}
		return a.Site < b.Site
	})
	if len(c.ReadStarts) > attributionSites {
		c.ReadStarts = c.ReadStarts[:attributionSites]
	}
	type openKey struct{ site, kind string }
	open := map[openKey]*OpenReadSite{}
	for _, o := range obs.open {
		k := openKey{site(o.pcs), o.kind}
		r := open[k]
		if r == nil {
			r = &OpenReadSite{Site: k.site, Kind: k.kind}
			open[k] = r
		}
		r.Count++
		r.MaxAgeMs = max(r.MaxAgeMs, o.age.Milliseconds())
	}
	c.OpenReads = make([]OpenReadSite, 0, len(open))
	for _, r := range open {
		c.OpenReads = append(c.OpenReads, *r)
	}
	sort.Slice(c.OpenReads, func(i, j int) bool {
		a, b := c.OpenReads[i], c.OpenReads[j]
		if a.MaxAgeMs != b.MaxAgeMs {
			return a.MaxAgeMs > b.MaxAgeMs
		}
		if a.Site != b.Site {
			return a.Site < b.Site
		}
		return a.Kind < b.Kind
	})
	if len(c.OpenReads) > attributionSites {
		c.OpenReads = c.OpenReads[:attributionSites]
	}
}

// storeFramePrefix is this package's function-name prefix ("<module>/store."), read from a
// frame of its own so a copy of the package under another path names itself.
var storeFramePrefix = func() string {
	pc, _, _, _ := runtime.Caller(0)
	name := runtime.FuncForPC(pc).Name()
	slash := strings.LastIndex(name, "/")
	dot := strings.Index(name[slash+1:], ".")
	return name[:slash+1+dot+1]
}()

// callSite names the first frame of pcs outside the Go runtime, database/sql and this
// package (this package's tests count as callers): "<pkg>.<Func> (<file>:<line>)".
func callSite(pcs callers) string {
	n := 0
	for n < len(pcs) && pcs[n] != 0 {
		n++
	}
	frames := runtime.CallersFrames(pcs[:n])
	for {
		fr, more := frames.Next()
		fn := fr.Function
		inner := strings.HasPrefix(fn, "runtime.") || strings.HasPrefix(fn, "database/sql.") ||
			(strings.HasPrefix(fn, storeFramePrefix) && !strings.HasSuffix(fr.File, "_test.go"))
		if fn != "" && !inner {
			return fmt.Sprintf("%s (%s:%d)", fn, filepath.Base(fr.File), fr.Line)
		}
		if !more {
			return "unknown"
		}
	}
}

// waiters answers how many reads wait at the closed fence; it is for tests that need a read
// to have reached the fence before they reopen it.
func (f *readFence) waiters() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waiting
}

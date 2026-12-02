package mechanic

import (
	"sort"
	"strings"
	"sync"
)

// Pool tracks active SeatMechanic runs in a dedicated concurrency pool outside
// ordinary --max-agents lanes. Held inside bgactors.State so drain.Loop adds
// zero fields and zero mutexes.
type Pool struct {
	mu     sync.Mutex
	active map[string]string
}

// Claim reserves a mechanic slot for runKey if len(active) < maxConcurrent
// (defaulting to 1 when maxConcurrent <= 0), or if runKey already holds a slot.
func (p *Pool) Claim(runKey, target string, maxConcurrent int) bool {
	if maxConcurrent <= 0 {
		maxConcurrent = 1
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == nil {
		p.active = map[string]string{}
	}
	if _, ok := p.active[runKey]; ok {
		return true
	}
	if len(p.active) >= maxConcurrent {
		return false
	}
	p.active[runKey] = target
	return true
}

// Release frees the mechanic slot held by runKey.
func (p *Pool) Release(runKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, runKey)
}

// ActiveCount returns the number of active mechanic runs in the pool.
func (p *Pool) ActiveCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.active)
}

// ActiveRuns returns a snapshot of active mechanic run keys mapped to their targets.
func (p *Pool) ActiveRuns() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]string, len(p.active))
	for k, v := range p.active {
		out[k] = v
	}
	return out
}

// Summary returns a deterministic comma-separated list of active mechanic run keys.
func (p *Pool) Summary() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.active) == 0 {
		return ""
	}
	keys := make([]string, 0, len(p.active))
	for k := range p.active {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

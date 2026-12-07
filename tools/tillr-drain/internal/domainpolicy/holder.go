package domainpolicy

import (
	"sync"

	tillrpolicy "github.com/mschulkind-oss/tillr/domainpolicy"
)

// Compile resolves, validates, and compiles the domain policy in dir into an
// immutable *EffectivePolicy before any store or worker state is touched.
func Compile(dir string, opts ...tillrpolicy.Option) (*tillrpolicy.EffectivePolicy, error) {
	return tillrpolicy.Compile(dir, opts...)
}

// Holder manages an immutable *EffectivePolicy snapshot across drain passes.
// Readers calling Current observe a consistent immutable snapshot during a
// pass; staged updates (via Stage or Reload) are held pending while a pass is
// active and swapped into place only at pass boundaries (BeginPass/EndPass, or
// immediately when no pass is active).
type Holder struct {
	mu      sync.RWMutex
	active  *tillrpolicy.EffectivePolicy
	pending *tillrpolicy.EffectivePolicy
	inPass  bool
}

// NewHolder constructs a Holder initialized with the given immutable policy.
func NewHolder(initial *tillrpolicy.EffectivePolicy) *Holder {
	return &Holder{active: initial}
}

// Current returns the currently active immutable *EffectivePolicy snapshot.
func (h *Holder) Current() *tillrpolicy.EffectivePolicy {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.active
}

// HasPending reports whether a compiled policy update is staged for the next pass boundary.
func (h *Holder) HasPending() bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.pending != nil
}

// BeginPass marks the start of a drain pass, applying any pending update at the
// pass boundary, and returns the immutable *EffectivePolicy for that pass.
func (h *Holder) BeginPass() *tillrpolicy.EffectivePolicy {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending != nil {
		h.active = h.pending
		h.pending = nil
	}
	h.inPass = true
	return h.active
}

// EndPass marks the end of a drain pass and swaps any pending update at the pass
// boundary.
func (h *Holder) EndPass() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inPass = false
	if h.pending != nil {
		h.active = h.pending
		h.pending = nil
	}
}

// Stage schedules next as the active policy. If no pass is currently active,
// next becomes active immediately (at the pass boundary) and Stage returns true.
// If a pass is active, next is held pending until EndPass/BeginPass and Stage
// returns false. Passing nil is a no-op.
func (h *Holder) Stage(next *tillrpolicy.EffectivePolicy) (swapped bool) {
	if h == nil || next == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.inPass {
		h.active = next
		h.pending = nil
		return true
	}
	h.pending = next
	return false
}

// Reload compiles dir and stages the resulting policy. If compilation fails,
// neither the active nor pending policy is modified.
func (h *Holder) Reload(dir string, opts ...tillrpolicy.Option) (swapped bool, err error) {
	next, err := Compile(dir, opts...)
	if err != nil {
		return false, err
	}
	return h.Stage(next), nil
}

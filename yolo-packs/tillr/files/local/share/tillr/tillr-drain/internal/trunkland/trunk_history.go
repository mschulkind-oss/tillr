package trunkland

import "sync"

// HistoryState is the per-process trunk-history bookkeeping one loop keeps: whether
// object retention has been initialized, the unmapped landings already checked against a
// trunk tip, and the newest tip a landing published. It carries its own guard, so a
// holder of another loop mutex never has to reason about it.
type HistoryState struct {
	// Observe serializes whole trunk observations inside this process.
	Observe sync.Mutex

	mu             sync.Mutex
	pinned         bool
	rewriteChecked map[string]string
	lastLandedTip  string
	brokenBases    map[string]bool
}

// Pinned reports whether this process has initialized object retention, after which an
// unchanged observation needs only a read transaction.
func (h *HistoryState) Pinned() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pinned
}

// MarkPinned records that object retention is initialized.
func (h *HistoryState) MarkPinned() {
	h.mu.Lock()
	h.pinned = true
	h.mu.Unlock()
}

// RewriteChecked reports whether old was already checked against tip, so an unmatchable
// commit does not re-scan history on an unchanged tip.
func (h *HistoryState) RewriteChecked(old, tip string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rewriteChecked[old] == tip
}

// MarkRewriteChecked records that old was checked against tip.
func (h *HistoryState) MarkRewriteChecked(old, tip string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rewriteChecked == nil {
		h.rewriteChecked = map[string]string{}
	}
	h.rewriteChecked[old] = tip
}

// LastLandedTip answers the newest tip a landing published, or "".
func (h *HistoryState) LastLandedTip() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastLandedTip
}

// SetLastLandedTip records the newest tip a landing published.
func (h *HistoryState) SetLastLandedTip(tip string) {
	h.mu.Lock()
	h.lastLandedTip = tip
	h.mu.Unlock()
}

// MarkBrokenBase records that sha is a known-broken trunk commit.
func (h *HistoryState) MarkBrokenBase(sha string) {
	if sha == "" {
		return
	}
	h.mu.Lock()
	if h.brokenBases == nil {
		h.brokenBases = map[string]bool{}
	}
	h.brokenBases[sha] = true
	h.mu.Unlock()
}

// ClearBrokenBase removes sha from the known-broken trunk set.
func (h *HistoryState) ClearBrokenBase(sha string) {
	if sha == "" {
		return
	}
	h.mu.Lock()
	delete(h.brokenBases, sha)
	h.mu.Unlock()
}

// IsBrokenBase reports whether sha was recorded as a known-broken trunk commit.
func (h *HistoryState) IsBrokenBase(sha string) bool {
	if sha == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.brokenBases[sha]
}

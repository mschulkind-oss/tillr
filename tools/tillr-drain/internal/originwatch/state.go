package originwatch

import (
	"sync"
	"time"
)

const (
	MinBackoff = 5 * time.Second
	MaxBackoff = 5 * time.Minute
)

// Classification is the relationship between local trunk and FETCH_HEAD.
type Classification string

const (
	AlreadyContained Classification = "already-contained"
	FastForward      Classification = "fast-forward"
	Diverged         Classification = "diverged"
)

// Classify compares ancestry results produced by the drain's Git calls.
func Classify(local, fetched string, fetchedInLocal, localInFetched bool) Classification {
	if local == fetched || fetchedInLocal {
		return AlreadyContained
	}
	if localInFetched {
		return FastForward
	}
	return Diverged
}

// Attempt is a stable snapshot of one coalesced origin sync request.
type Attempt struct {
	Generation uint64
	Entry      string
	SHA        string
	Attempt    int
}

type pendingState struct {
	pending     bool
	generation  uint64
	entry       string
	sha         string
	attempt     int
	nextRetryAt time.Time
}

// PendingMachine holds the in-memory pending generation and retry schedule.
// It is pure apart from its synchronization needed by stdout reader goroutines.
type PendingMachine struct {
	mu    sync.Mutex
	state pendingState
}

// Event arms or re-arms a sync immediately, clearing an earlier retry backoff.
func (m *PendingMachine) Event(entry, sha string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.pending = true
	m.state.generation++
	m.state.entry = entry
	m.state.sha = sha
	m.state.attempt = 0
	m.state.nextRetryAt = time.Time{}
	return true
}

// Begin returns a due coalesced attempt without consuming it.
func (m *PendingMachine) Begin(now time.Time) (Attempt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.pending || (!m.state.nextRetryAt.IsZero() && now.Before(m.state.nextRetryAt)) {
		return Attempt{}, false
	}
	return Attempt{m.state.generation, m.state.entry, m.state.sha, m.state.attempt}, true
}

// Due reports whether a request exists and its backoff deadline has arrived.
func (m *PendingMachine) Due(now time.Time) bool {
	_, ok := m.Begin(now)
	return ok
}

// NextRetry returns the pending retry deadline, if any.
func (m *PendingMachine) NextRetry() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.pending {
		return time.Time{}
	}
	return m.state.nextRetryAt
}

// Terminal clears the request only when no newer event arrived during Git work.
func (m *PendingMachine) Terminal(a Attempt) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.pending || m.state.generation != a.Generation {
		return false
	}
	m.state = pendingState{}
	return true
}

// Failed keeps the request armed and schedules retry unless a newer event made
// the request immediately due while this attempt was in flight.
func (m *PendingMachine) Failed(a Attempt, now time.Time) (attempt int, next time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.pending || m.state.generation != a.Generation {
		return 0, m.state.nextRetryAt
	}
	m.state.attempt++
	delay := MinBackoff
	for i := 1; i < m.state.attempt && delay < MaxBackoff; i++ {
		delay *= 2
		if delay > MaxBackoff {
			delay = MaxBackoff
		}
	}
	m.state.nextRetryAt = now.Add(delay)
	return m.state.attempt, m.state.nextRetryAt
}

func DefaultBackoff(attempt int) time.Duration {
	d := MinBackoff
	for i := 1; i < attempt && d < MaxBackoff; i++ {
		d *= 2
		if d > MaxBackoff {
			d = MaxBackoff
		}
	}
	return d
}

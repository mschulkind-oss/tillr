package watch

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// A receiver is a runtime that takes a rule's alerts before any watcher does.
// The only built-in one is "triage": tillr-drain's triage seat. It announces
// itself by holding a ReceiverLease for as long as it can take new alerts.
// While nothing holds the lease, a triage-routed alert has no taker, so the
// waiting operator watcher receives it directly (see Evaluator.Pending).
//
// The lease is a BSD whole-file lock (flock) on an open file description, so a
// process that dies, even by SIGKILL, releases it in the kernel with no write
// to the store.

// ReceiverLease is a held receiver registration. Close releases it.
type ReceiverLease struct{ f *os.File }

func receiverLeasePath(storePath, receiver string) string {
	return filepath.Join(storePath+".watch-receivers", fmt.Sprintf("%x.lock", sha256.Sum256([]byte(receiver))))
}

// AcquireReceiverLease registers the caller as the live receiver named receiver
// for the store at storePath. Holding is shared, so a second holder is not
// refused; a probe (IsReceiverLeaseHeld) sees either.
func AcquireReceiverLease(storePath, receiver string) (*ReceiverLease, error) {
	path := receiverLeasePath(storePath, receiver)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("receiver lease %s: %w", path, err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("receiver lease %s: %w", path, err)
	}
	// A concurrent probe briefly holds the lock exclusively; retry past it.
	for i := 0; ; i++ {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
		if err == nil {
			return &ReceiverLease{f: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || i >= 50 {
			f.Close()
			return nil, fmt.Errorf("receiver lease %s: %w", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Close releases the lease. It is safe on a nil or already closed lease.
func (l *ReceiverLease) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	return f.Close()
}

// IsReceiverLeaseHeld reports whether any process holds the receiver's lease.
// It never creates the lock file, and an unreadable path counts as not held.
func IsReceiverLeaseHeld(storePath, receiver string) bool {
	path := receiverLeasePath(storePath, receiver)
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	// Two probes each take the lock exclusively for an instant, and each would
	// read the other as a holder. Serialize probes on a sibling mutex file so
	// only a real lease holder makes the test below fail.
	if mu, err := os.OpenFile(path+".probe", os.O_CREATE|os.O_RDONLY, 0o600); err == nil {
		defer mu.Close()
		if syscall.Flock(int(mu.Fd()), syscall.LOCK_EX) == nil {
			defer syscall.Flock(int(mu.Fd()), syscall.LOCK_UN)
		}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// TriageReceiverAccepting reports whether a live triage receiver holds the
// lease for the store at storePath. The wait loop reads it to notice a lease
// that dropped without any store write.
func TriageReceiverAccepting(storePath string) bool {
	return IsReceiverLeaseHeld(storePath, "triage")
}

// triageAccepting reports whether a triage run can take a new triage-routed
// alert: a live lease on a tillr store, or the flag a store-free caller set.
func (e Evaluator) triageAccepting() bool {
	if e.Store != nil {
		return TriageReceiverAccepting(e.Store.Path())
	}
	if e.mem != nil {
		return e.mem.receiverAccepting("triage")
	}
	return false
}

// SetReceiverAccepting records, for a store-free caller (Source with no
// Store), whether receiver can take new alerts. It defaults to false.
func (e *Evaluator) SetReceiverAccepting(receiver string, accepting bool) {
	if e.mem == nil {
		e.mem = newMemoryState()
	}
	e.mem.setReceiverAccepting(receiver, accepting)
}

func (m *memoryState) setReceiverAccepting(receiver string, accepting bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.receivers == nil {
		m.receivers = map[string]bool{}
	}
	m.receivers[receiver] = accepting
}

func (m *memoryState) receiverAccepting(receiver string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.receivers[receiver]
}

// rulesForOwnerWithFallback is rulesForOwner plus, when no triage receiver can
// take alerts, every triage-routed rule for a watcher that is not the triage
// owner: that alert has no other taker.
func rulesForOwnerWithFallback(owner string, rules []Rule, triageAccepting bool) map[string]bool {
	matched := rulesForOwner(owner, rules)
	if triageAccepting || isTriageOwner(owner) {
		return matched
	}
	for _, r := range rules {
		if r.Delivery.EffectiveReceiver() == "triage" {
			matched[r.ID] = true
		}
	}
	return matched
}

func triageRuleIDs(rules []Rule) map[string]bool {
	ids := map[string]bool{}
	for _, r := range rules {
		if r.Delivery.EffectiveReceiver() == "triage" {
			ids[r.ID] = true
		}
	}
	return ids
}

// markNextTaker fills AlertStatus.NextTaker for every unsettled alert: who is
// expected to take it next.
func (s *Status) markNextTaker(rules []Rule) {
	receiver := map[string]string{}
	for _, r := range rules {
		receiver[r.ID] = r.Delivery.EffectiveReceiver()
	}
	for i := range s.Alerts {
		a := &s.Alerts[i]
		if a.Settlement == "settled" {
			continue
		}
		triageState, runID := "untriaged", ""
		if a.Triage != nil {
			triageState, runID = a.Triage.State, a.Triage.RunID
		}
		switch recv := receiver[a.RuleID]; {
		case a.EscalatedTo != "":
			a.NextTaker = a.EscalatedTo
		case triageState == "escalated":
			a.NextTaker = "operator-session"
		case runID != "" || triageState == "triaging":
			a.NextTaker = "triage"
		case recv == "triage":
			if s.triageAccepting && triageState == "untriaged" && (a.Settlement == "uninvestigated" || a.Settlement == "") {
				a.NextTaker = "triage"
			} else {
				a.NextTaker = "operator-session"
			}
		case recv == "":
			a.NextTaker = "foreground"
		default:
			a.NextTaker = recv
		}
	}
}

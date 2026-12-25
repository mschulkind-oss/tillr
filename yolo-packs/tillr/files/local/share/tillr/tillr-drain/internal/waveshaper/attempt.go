package waveshaper

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// The four attempt outcomes. Only a failure lengthens the wait before the next run.
const (
	OutcomeAccepted  = "accepted"
	OutcomeFailed    = "failed"
	OutcomeYielded   = "yielded"   // the drain took the slot back from the session
	OutcomeDiscarded = "discarded" // an earlier loop's session, whose report is thrown away
)

// Attempt is the payload of one drain.wave-shaped event.
type Attempt struct {
	SnapshotID     string            `json:"snapshot_id"`
	Trunk          string            `json:"trunk"`
	RunID          string            `json:"run_id"`
	Outcome        string            `json:"outcome"`
	Error          string            `json:"error,omitempty"`
	StartedAt      time.Time         `json:"started_at"`
	EndedAt        time.Time         `json:"ended_at"`
	SnapshotAt     time.Time         `json:"snapshot_at"`
	ExpiresAt      time.Time         `json:"expires_at"`
	Hints          []Hint            `json:"hints"`
	Dropped        map[string]int    `json:"dropped"`
	Fingerprints   map[string]string `json:"fingerprints"`
	Failures       int               `json:"failures"`
	LastSuccessSeq int64             `json:"last_success_seq"`
}

// Record appends one attempt inside the caller's transaction. It fills the two carried fields from
// the newest attempt in the same transaction, so a reader needs at most two reads: the newest event,
// then the accepted one it names. An unreadable newest event is an error, not a silent reset.
func Record(tx *store.Tx, a Attempt) (int64, error) {
	switch a.Outcome {
	case OutcomeAccepted, OutcomeFailed, OutcomeYielded, OutcomeDiscarded:
	default:
		return 0, fmt.Errorf("wave-shaper: unknown outcome %q", a.Outcome)
	}
	prev, prevSeq, found, err := readNewest(tx.Reader())
	if err != nil {
		return 0, err
	}
	if found {
		a.Failures = FailuresAfter(prev.Failures, a.Outcome)
		if prev.Outcome == OutcomeAccepted {
			a.LastSuccessSeq = prevSeq
		} else {
			a.LastSuccessSeq = prev.LastSuccessSeq
		}
	} else {
		a.Failures = FailuresAfter(0, a.Outcome)
	}
	payload, err := json.Marshal(a)
	if err != nil {
		return 0, fmt.Errorf("wave-shaper: encoding attempt: %w", err)
	}
	return tx.Append(event.Event{Kind: EventKind, Payload: json.RawMessage(payload), At: a.EndedAt})
}

// LatestState is what a reader sees: the newest attempt, and the newest accepted one, if any.
type LatestState struct {
	Found    bool
	Newest   Attempt
	Accepted *Attempt
}

// Latest reads the newest attempt and the newest accepted attempt. It takes at most two reads, by
// kind and sequence number, and never scans history.
func Latest(r *store.Reader) (LatestState, error) {
	newest, _, found, err := readNewest(r)
	if err != nil || !found {
		return LatestState{}, err
	}
	out := LatestState{Found: true, Newest: newest}
	switch {
	case newest.Outcome == OutcomeAccepted:
		acc := newest
		out.Accepted = &acc
	case newest.LastSuccessSeq > 0:
		acc, ok, err := readAt(r, newest.LastSuccessSeq)
		if err != nil {
			return LatestState{}, err
		}
		if ok {
			out.Accepted = &acc
		}
	}
	return out, nil
}

func readNewest(r *store.Reader) (Attempt, int64, bool, error) {
	var seq int64
	var payload string
	err := r.QueryRow(`SELECT seq, payload FROM events INDEXED BY events_by_kind
		WHERE kind = ? ORDER BY seq DESC LIMIT 1`, EventKind).Scan(&seq, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, 0, false, nil
	}
	if err != nil {
		return Attempt{}, 0, false, fmt.Errorf("wave-shaper: reading the newest attempt: %w", err)
	}
	a, err := decodeAttempt(payload)
	return a, seq, err == nil, err
}

func readAt(r *store.Reader, seq int64) (Attempt, bool, error) {
	var payload string
	err := r.QueryRow(`SELECT payload FROM events INDEXED BY events_by_kind
		WHERE kind = ? AND seq = ?`, EventKind, seq).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return Attempt{}, false, nil
	}
	if err != nil {
		return Attempt{}, false, fmt.Errorf("wave-shaper: reading attempt %d: %w", seq, err)
	}
	a, err := decodeAttempt(payload)
	return a, err == nil, err
}

func decodeAttempt(payload string) (Attempt, error) {
	var a Attempt
	if err := json.Unmarshal([]byte(payload), &a); err != nil {
		return Attempt{}, fmt.Errorf("wave-shaper: decoding attempt: %w", err)
	}
	switch a.Outcome {
	case OutcomeAccepted, OutcomeFailed, OutcomeYielded, OutcomeDiscarded:
		return a, nil
	}
	return Attempt{}, fmt.Errorf("wave-shaper: decoding attempt: unknown or missing outcome %q", a.Outcome)
}

// LiveHints returns the hints of an accepted attempt that still apply. Only an accepted attempt
// carries live hints, and a corrupt hint is skipped while its valid siblings stay. A hint is dropped
// once the attempt has expired, when its item is no longer ready or its fingerprint changed, and
// when a sequence hint names an item that has finished or changed. Commit reachability on the trunk
// is checked by callers, because this function runs no Git.
func LiveHints(a Attempt, now time.Time, facts map[string]ItemFact) []Hint {
	if a.Outcome != OutcomeAccepted || !now.Before(a.ExpiresAt) {
		return nil
	}
	var out []Hint
	for _, h := range a.Hints {
		if !wellFormed(h) {
			continue
		}
		if !sameItem(h.ItemID, a, facts, true) {
			continue
		}
		if h.Kind == KindSequenceOrBundle {
			ok := true
			for _, named := range h.Items {
				if !sameItem(named, a, facts, false) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		out = append(out, h)
	}
	return out
}

// wellFormed reports whether a stored hint has a valid kind, reason and kind-specific fields. Only
// its own kind's fields may be set, and the paths, commits, sequence and tier must pass the same
// limits the report applies before a hint is stored.
func wellFormed(h Hint) bool {
	if n := utf8.RuneCountInString(h.Reason); n == 0 || n > maxReasonRunes {
		return false
	}
	hasPaths, hasCommits := len(h.Paths) > 0, len(h.Commits) > 0
	hasSeq := h.Relation != "" || len(h.Items) > 0
	hasTier := h.Tier != ""
	switch h.Kind {
	case KindPathHints:
		if hasCommits || hasSeq || hasTier || len(h.Paths) > maxPaths {
			return false
		}
		for _, p := range h.Paths {
			if !validPath(p) {
				return false
			}
		}
		return hasPaths
	case KindAlreadySatisfied:
		if hasPaths || hasSeq || hasTier || len(h.Commits) > maxHintCommits {
			return false
		}
		for _, sha := range h.Commits {
			if strings.TrimSpace(sha) == "" {
				return false
			}
		}
		return hasCommits
	case KindSequenceOrBundle:
		if hasPaths || hasCommits || hasTier {
			return false
		}
		switch h.Relation {
		case RelationAfter:
			if len(h.Items) != 1 {
				return false
			}
		case RelationBundle:
			if len(h.Items) == 0 || len(h.Items) > maxBundleItems {
				return false
			}
		default:
			return false
		}
		return !slices.Contains(h.Items, h.ItemID)
	case KindRiskTier:
		if hasPaths || hasCommits || hasSeq {
			return false
		}
		return slices.Contains(validTiers, h.Tier)
	}
	return false
}

// sameItem reports whether an item is still what the snapshot saw. When mustBeReady is set, it must
// also still be ready to start; a named predecessor may already be running and still count.
func sameItem(id string, a Attempt, facts map[string]ItemFact, mustBeReady bool) bool {
	f, ok := facts[id]
	if !ok || f.Finished {
		return false
	}
	if mustBeReady && !f.Ready {
		return false
	}
	want, known := a.Fingerprints[id]
	return known && want == f.Fingerprint
}

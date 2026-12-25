package runtimeconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

// Where an effective cap comes from. An operator override in drain_runtime_config wins over
// the policy file's baseline for its key; clearing the override restores the baseline.
const (
	CapSourceOperator = "operator"
	CapSourcePolicy   = "policy"
)

// CapBaselines is the three cap maps a backend policy file declares, as plain maps. The
// resolver takes them as input, so this package never imports the policy package.
type CapBaselines struct {
	Backend map[string]int
	Seat    map[string]int
	Work    map[string]int
}

// CapEntry is one key's effective cap. Cap is nil when the key has no cap (a stored
// `none`), and points at the cap otherwise; zero is a real cap that pauses new claims.
type CapEntry struct {
	Key    string
	Cap    *int
	Source string
}

// CapMapView is one resolved cap map. Entries lists every key that has a baseline or an
// override, sorted by key. Caps is the same information as a plain name-to-cap map: a key
// with no cap is absent, and a zero cap is present with value 0.
type CapMapView struct {
	Entries []CapEntry
	Caps    map[string]int
}

// ResolvedCaps is the effective state of the three cap maps for one checkout.
type ResolvedCaps struct {
	Backend CapMapView
	Seat    CapMapView
	Work    CapMapView
}

// ResolveCapsFromReader overlays the stored overrides on the baselines for each of the three
// cap maps. A missing table or a missing row means the baseline alone applies. It returns
// an error only when a stored row cannot be decoded.
func ResolveCapsFromReader(r *store.Reader, base CapBaselines) (ResolvedCaps, error) {
	var out ResolvedCaps
	maps := []struct {
		key      string
		baseline map[string]int
		dst      *CapMapView
	}{
		{BackendCaps, base.Backend, &out.Backend},
		{SeatCaps, base.Seat, &out.Seat},
		{WorkCaps, base.Work, &out.Work},
	}
	for _, m := range maps {
		stored, err := readStoredCapMap(r, m.key)
		if err != nil {
			return ResolvedCaps{}, err
		}
		*m.dst = overlayCapMap(m.baseline, stored)
	}
	return out, nil
}

// readStoredCapMap returns the override map stored under key, or nil when there is none.
// A null value is kept as a nil pointer: it is a stored `none`, not an absent key.
func readStoredCapMap(r *store.Reader, key string) (map[string]*int, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var m map[string]*int
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", key, err)
	}
	return m, nil
}

// overlayCapMap merges one baseline with its stored overrides. A stored key wins over the
// baseline for that key, including a stored null that removes the baseline cap.
func overlayCapMap(baseline map[string]int, stored map[string]*int) CapMapView {
	names := make([]string, 0, len(baseline)+len(stored))
	seen := make(map[string]bool, len(baseline)+len(stored))
	for k := range baseline {
		seen[k] = true
		names = append(names, k)
	}
	for k := range stored {
		if !seen[k] {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	view := CapMapView{Entries: make([]CapEntry, 0, len(names)), Caps: map[string]int{}}
	for _, name := range names {
		var entry CapEntry
		if s, ok := stored[name]; ok {
			entry = CapEntry{Key: name, Source: CapSourceOperator}
			if s != nil {
				c := *s
				entry.Cap = &c
			}
		} else {
			c := baseline[name]
			entry = CapEntry{Key: name, Cap: &c, Source: CapSourcePolicy}
		}
		if entry.Cap != nil {
			view.Caps[name] = *entry.Cap
		}
		view.Entries = append(view.Entries, entry)
	}
	return view
}

// CapOpKind is what one CapOp does to its key.
type CapOpKind int

const (
	// CapSetNumber stores Cap under the key. Zero is stored as zero: a real cap that pauses
	// new claims.
	CapSetNumber CapOpKind = iota
	// CapNone stores null under the key: no cap, even where the policy file sets one.
	CapNone
	// CapReset removes the key, so the policy file's baseline applies again.
	CapReset
)

// CapOp is one change to one key of one cap map. Map is BackendCaps, SeatCaps or WorkCaps.
// Cap is read only for CapSetNumber.
type CapOp struct {
	Map  string
	Name string
	Kind CapOpKind
	Cap  int
}

// MergeCaps applies ops to the stored cap maps in one write transaction. Each map is read
// inside the transaction, so ops from concurrent commands that change different keys of the
// same map both survive. A map left empty loses its row. The function appends one
// drain.config-changed event per map whose stored value really changed, carrying the map
// before and after; an unchanged map writes nothing. It returns the names of the changed maps.
//
// MergeCaps checks values, not names: the caller checks that each name is declared (for the
// `tillr drain alloc` face, policy.CheckCapName). A reset of an undeclared name is allowed, so
// a stale override can be removed.
func MergeCaps(ctx context.Context, storePath string, ops []CapOp, actor string, at time.Time, loopPresent bool) ([]string, error) {
	var order []string
	seenMap := map[string]bool{}
	for _, op := range ops {
		if op.Map != BackendCaps && op.Map != SeatCaps && op.Map != WorkCaps {
			return nil, fmt.Errorf("%q is not a cap map", op.Map)
		}
		if op.Kind == CapSetNumber && op.Cap < 0 {
			return nil, fmt.Errorf("%s cap for %q must be zero or more, got %d", op.Map, op.Name, op.Cap)
		}
		if !seenMap[op.Map] {
			seenMap[op.Map] = true
			order = append(order, op.Map)
		}
	}
	if len(ops) == 0 {
		return nil, nil
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var changed []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		changed = nil
		for _, name := range order {
			var prevRaw string
			hadPrev := true
			if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, name).Scan(&prevRaw); errors.Is(err, sql.ErrNoRows) {
				hadPrev = false
			} else if err != nil {
				return err
			}
			before := map[string]*int{}
			if hadPrev {
				if err := json.Unmarshal([]byte(prevRaw), &before); err != nil {
					return fmt.Errorf("decoding %s: %w", name, err)
				}
			}
			after := make(map[string]*int, len(before))
			for k, v := range before {
				after[k] = v
			}
			for _, op := range ops {
				if op.Map != name {
					continue
				}
				switch op.Kind {
				case CapSetNumber:
					c := op.Cap
					after[op.Name] = &c
				case CapNone:
					after[op.Name] = nil
				case CapReset:
					delete(after, op.Name)
				}
			}
			var previous any
			if hadPrev {
				previous = decode(prevRaw)
			}
			if len(after) == 0 {
				if !hadPrev {
					continue
				}
				if _, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key=?`, name); err != nil {
					return err
				}
				changed = append(changed, name)
				if err := emit(tx, name, previous, nil, CapSourceOperator, actor, loopPresent, at); err != nil {
					return err
				}
				continue
			}
			body, err := json.Marshal(after)
			if err != nil {
				return err
			}
			if err := Validate(name, body); err != nil {
				return err
			}
			if hadPrev && sameJSON(prevRaw, body) {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, name, string(body), at.UTC().Format(time.RFC3339Nano), actor); err != nil {
				return err
			}
			changed = append(changed, name)
			if err := emit(tx, name, previous, decode(string(body)), CapSourceOperator, actor, loopPresent, at); err != nil {
				return err
			}
		}
		return nil
	})
	return changed, err
}

// EnforcedBackendSeatCaps returns the backend and seat caps that hold new claims at the
// enforcement checks: every key with a cap, zero included, so a zero pauses its key. A key
// with no cap (absent or a stored null) is not in either map.
func (c ResolvedCaps) EnforcedBackendSeatCaps() (backend, seat map[string]int) {
	return copyCaps(c.Backend.Caps), copyCaps(c.Seat.Caps)
}

// EnforcedWorkCaps returns the work caps that hold new claims at the enforcement checks, with
// the same rule as EnforcedBackendSeatCaps: a zero pauses its key, and a key with no cap is absent.
func (c ResolvedCaps) EnforcedWorkCaps() map[string]int {
	return copyCaps(c.Work.Caps)
}

func copyCaps(caps map[string]int) map[string]int {
	out := make(map[string]int, len(caps))
	for k, v := range caps {
		out[k] = v
	}
	return out
}

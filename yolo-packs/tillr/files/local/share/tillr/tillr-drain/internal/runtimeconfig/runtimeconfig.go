package runtimeconfig

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// ChangedKind is the event appended by every runtime-config mutation.
const ChangedKind = "drain.config-changed"

// The runtime-config keys an operator may set. seat_profile is the stored policy
// selection that predates this set.
const (
	OrdinaryLanes         = "ordinary_lanes"
	MinLanes              = "min_lanes"
	ExpressLanes          = "express_lanes"
	PolicyPath            = "policy_path"
	BackendCaps           = "backend_caps"
	SeatCaps              = "seat_caps"
	WorkCaps              = "work_caps"
	SeatProfile           = "seat_profile"
	DispatchIntakeSources = "dispatch_intake_sources"
	DispatchScopeUnpaused = "dispatch_scope_unpaused"
	DispatchRoadmapFocus  = "dispatch_roadmap_focus"
	DispatchScopeRules    = "dispatch_scope_rules"
)

// InterruptIntakeSources is the canonical intake_source filter for interrupt-driven mode,
// permitting ad-hoc requests, ideas, comments, and document triage while leaving unreferenced
// roadmap-synced designs, companion-plan tasks, unattached splits, and non-safety generated work paused.
var InterruptIntakeSources = []string{
	definition.IntakeSourceRequest,
	definition.IntakeSourceIdea,
	definition.IntakeSourceComment,
	definition.IntakeSourceDocTriage,
}

// RequestIntakeSources is the intake_source filter for requests-only mode, admitting
// owner/operator requests (both express and ordinary) while pausing roadmap syncs and side doors.
var RequestIntakeSources = []string{
	definition.IntakeSourceRequest,
}

// Keys lists every operator-settable key in display order.
var Keys = []string{OrdinaryLanes, ExpressLanes, PolicyPath, BackendCaps, SeatCaps, WorkCaps, SeatProfile, DispatchIntakeSources, DispatchScopeUnpaused, DispatchRoadmapFocus, DispatchScopeRules, MinLanes}

// Groups maps a `config --reset` group name to the keys it clears.
var Groups = map[string][]string{
	"lanes":    {OrdinaryLanes, MinLanes},
	"express":  {ExpressLanes},
	"policy":   {PolicyPath, SeatProfile},
	"alloc":    {BackendCaps, SeatCaps, WorkCaps},
	"dispatch": {DispatchIntakeSources, DispatchRoadmapFocus, DispatchScopeRules},
	"all":      Keys,
}

// Row is one stored override.
type Row struct {
	Key       string `json:"key"`
	Value     any    `json:"value"`
	Source    string `json:"source"`
	UpdatedAt string `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
}

// ExpressBonusSpec configures bonus express capacity above ordinary_lanes.
// Mode may be "ratio" (ratio of ordinary_lanes, optional floor), "fixed" (fixed count),
// or "floor" (minimum floor). Default when unset is ratio 0.5 with floor 1.
type ExpressBonusSpec struct {
	Mode  string   `json:"mode,omitempty"`
	Ratio *float64 `json:"ratio,omitempty"`
	Count *int     `json:"count,omitempty"`
	Floor *int     `json:"floor,omitempty"`
}

// DispatchScopeRulesConfig stores explicit overrides for pool-entry expansion rules.
// Omitted fields fall back to the active scope mode's default (false in explicit-pool-only
// mode, true in door/roadmap-scoped modes).
type DispatchScopeRulesConfig struct {
	SafetyRepairs *bool `json:"safety_repairs,omitempty"`
	UpstreamDeps  *bool `json:"upstream_deps,omitempty"`
	SplitChildren *bool `json:"split_children,omitempty"`
	Followups     *bool `json:"followups,omitempty"`
}

// ResolvedDispatchScopeRules is the effective boolean set of pool-entry expansion rules.
type ResolvedDispatchScopeRules struct {
	SafetyRepairs bool `json:"safety_repairs"`
	UpstreamDeps  bool `json:"upstream_deps"`
	SplitChildren bool `json:"split_children"`
	Followups     bool `json:"followups"`
}

// DefaultDispatchScopeRules returns the rule set with every rule set to allOn.
func DefaultDispatchScopeRules(allOn bool) ResolvedDispatchScopeRules {
	return ResolvedDispatchScopeRules{
		SafetyRepairs: allOn,
		UpstreamDeps:  allOn,
		SplitChildren: allOn,
		Followups:     allOn,
	}
}

// ResolveDispatchScopeRules resolves stored overrides against defaultOn.
func ResolveDispatchScopeRules(cfg *DispatchScopeRulesConfig, defaultOn bool) ResolvedDispatchScopeRules {
	out := DefaultDispatchScopeRules(defaultOn)
	if cfg == nil {
		return out
	}
	if cfg.SafetyRepairs != nil {
		out.SafetyRepairs = *cfg.SafetyRepairs
	}
	if cfg.UpstreamDeps != nil {
		out.UpstreamDeps = *cfg.UpstreamDeps
	}
	if cfg.SplitChildren != nil {
		out.SplitChildren = *cfg.SplitChildren
	}
	if cfg.Followups != nil {
		out.Followups = *cfg.Followups
	}
	return out
}

const (
	DefaultExpressRatio = 0.5
	DefaultExpressFloor = 1
)

// Validate reports whether valueJSON is a legal value for key.
func Validate(key string, valueJSON []byte) error {
	switch key {
	case OrdinaryLanes:
		var n int
		if err := json.Unmarshal(valueJSON, &n); err != nil || n < 0 {
			return fmt.Errorf("%s must be an integer of zero or more, got %s", key, valueJSON)
		}
	case MinLanes:
		var n *int
		if err := json.Unmarshal(valueJSON, &n); err != nil || n == nil || *n < 0 {
			return fmt.Errorf("%s must be an integer of zero or more, got %s", key, valueJSON)
		}
	case ExpressLanes:
		var n int
		if err := json.Unmarshal(valueJSON, &n); err == nil {
			if n < 0 {
				return fmt.Errorf("%s must be an integer of zero or more, got %s", key, valueJSON)
			}
			return nil
		}
		var spec ExpressBonusSpec
		if err := json.Unmarshal(valueJSON, &spec); err == nil && (spec.Mode != "" || spec.Ratio != nil || spec.Count != nil || spec.Floor != nil) {
			if err := validateExpressBonusSpec(spec); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			return nil
		}
		return fmt.Errorf("%s must be an integer of zero or more or an express bonus object, got %s", key, valueJSON)
	case PolicyPath:
		var s string
		if err := json.Unmarshal(valueJSON, &s); err != nil || s == "" {
			return fmt.Errorf("%s must be a non-empty path string, got %s", key, valueJSON)
		}
	case BackendCaps, SeatCaps, WorkCaps:
		var m map[string]*int
		if err := json.Unmarshal(valueJSON, &m); err != nil || m == nil {
			return fmt.Errorf("%s must be an object of per-key caps (null clears one), got %s", key, valueJSON)
		}
		for name, c := range m {
			if c != nil && *c < 0 {
				return fmt.Errorf("%s cap for %q must be zero or more", key, name)
			}
		}
	case SeatProfile:
		var m map[string]any
		if err := json.Unmarshal(valueJSON, &m); err != nil || m == nil {
			return fmt.Errorf("%s must be an object, got %s", key, valueJSON)
		}
	case DispatchIntakeSources:
		var sources []string
		if err := json.Unmarshal(valueJSON, &sources); err != nil || sources == nil {
			return fmt.Errorf("%s must be an array of intake_source names, got %s", key, valueJSON)
		}
		seen := make(map[string]bool, len(sources))
		for i, src := range sources {
			if !definition.ValidIntakeSource(src) {
				return fmt.Errorf("%s[%d]: unknown intake_source %q", key, i, src)
			}
			if seen[src] {
				return fmt.Errorf("%s[%d]: duplicate intake_source %q", key, i, src)
			}
			seen[src] = true
		}
	case DispatchScopeRules:
		trimmed := bytes.TrimSpace(valueJSON)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return fmt.Errorf("%s must be a JSON object of rule booleans, got %s", key, valueJSON)
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		var cfg DispatchScopeRulesConfig
		if err := dec.Decode(&cfg); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if dec.More() {
			return fmt.Errorf("%s: trailing data after JSON object", key)
		}
	case DispatchRoadmapFocus:
		var roadmaps []string
		if err := json.Unmarshal(valueJSON, &roadmaps); err != nil || len(roadmaps) == 0 {
			return fmt.Errorf("%s must be a non-empty array of roadmap paths, got %s", key, valueJSON)
		}
		seen := make(map[string]bool, len(roadmaps))
		for i, roadmap := range roadmaps {
			if strings.TrimSpace(roadmap) == "" {
				return fmt.Errorf("%s[%d]: roadmap path must not be empty", key, i)
			}
			if seen[roadmap] {
				return fmt.Errorf("%s[%d]: duplicate roadmap path %q", key, i, roadmap)
			}
			seen[roadmap] = true
		}
	case DispatchScopeUnpaused:
		var targets []string
		if err := json.Unmarshal(valueJSON, &targets); err != nil || targets == nil {
			return fmt.Errorf("%s must be an array of target IDs, got %s", key, valueJSON)
		}
		seen := make(map[string]bool, len(targets))
		for i, id := range targets {
			if strings.TrimSpace(id) == "" {
				return fmt.Errorf("%s[%d]: target ID must not be empty", key, i)
			}
			if seen[id] {
				return fmt.Errorf("%s[%d]: duplicate target ID %q", key, i, id)
			}
			seen[id] = true
		}
	default:
		return fmt.Errorf("unknown runtime config key %q", key)
	}
	return nil
}

func decode(raw string) any {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	return v
}

func emit(tx *store.Tx, key string, previous, value any, source, actor string, loopPresent bool, at time.Time) error {
	return runhistory.AppendEffectOn(tx, ChangedKind, "drain-config", key, map[string]any{
		"key": key, "previous": previous, "value": value, "source": source, "updated_by": actor, "loop_present": loopPresent,
	}, at)
}

// Set stores value under key as an operator override and appends one event.
// It reports whether the stored value changed; an unchanged value writes nothing.
func Set(ctx context.Context, storePath, key string, value any, actor string, at time.Time, loopPresent bool) (bool, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	if err := Validate(key, body); err != nil {
		return false, err
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		var prevRaw string
		hadPrev := true
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&prevRaw); errors.Is(err, sql.ErrNoRows) {
			hadPrev = false
		} else if err != nil {
			return err
		}
		if hadPrev && sameJSON(prevRaw, body) {
			return nil
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, key, string(body), at.UTC().Format(time.RFC3339Nano), actor); err != nil {
			return err
		}
		var previous any
		if hadPrev {
			previous = decode(prevRaw)
		}
		changed = true
		return emit(tx, key, previous, decode(string(body)), "operator", actor, loopPresent, at)
	})
	return changed, err
}

func sameJSON(a string, b []byte) bool {
	var x, y bytes.Buffer
	if json.Compact(&x, []byte(a)) != nil || json.Compact(&y, b) != nil {
		return a == string(b)
	}
	return x.String() == y.String()
}

// Reset deletes the named override rows in one transaction and appends one
// event per deleted row carrying the cleared previous value. It returns the
// keys that held a row.
func Reset(ctx context.Context, storePath string, keys []string, actor string, at time.Time, loopPresent bool) ([]string, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var cleared []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		for _, key := range keys {
			var prevRaw string
			if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, key).Scan(&prevRaw); errors.Is(err, sql.ErrNoRows) {
				continue
			} else if err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key=?`, key); err != nil {
				return err
			}
			cleared = append(cleared, key)
			if err := emit(tx, key, decode(prevRaw), nil, "operator", actor, loopPresent, at); err != nil {
				return err
			}
		}
		return nil
	})
	return cleared, err
}

// Read returns every stored override of the supported keys. A missing store or
// table is an empty answer, because read-only callers open stores unmigrated.
func Read(ctx context.Context, storePath string) (map[string]Row, error) {
	rows := map[string]Row{}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return rows, nil
		}
		return nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
			return err
		}
		q, err := r.Query(`SELECT key, value_json, source, updated_at, updated_by FROM drain_runtime_config`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var row Row
			var raw string
			if err := q.Scan(&row.Key, &raw, &row.Source, &row.UpdatedAt, &row.UpdatedBy); err != nil {
				return err
			}
			if !contains(row.Key) {
				continue
			}
			row.Value = decode(raw)
			rows[row.Key] = row
		}
		return q.Err()
	})
	return rows, err
}

// ReadDispatchIntakeSourcesPresenceFromReader reads the stored dispatch_intake_sources override
// inside an existing read transaction, distinguishing an absent row (set=false) from an explicit
// empty array [] (set=true, sources=[]).
func ReadDispatchIntakeSourcesPresenceFromReader(r *store.Reader) ([]string, bool, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, false, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, DispatchIntakeSources).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	var sources []string
	if err := json.Unmarshal([]byte(raw), &sources); err != nil {
		return nil, false, fmt.Errorf("decoding %s: %w", DispatchIntakeSources, err)
	}
	if sources == nil {
		sources = []string{}
	}
	return sources, true, nil
}

// ReadDispatchIntakeSourcesPresence reads the stored dispatch_intake_sources override from
// storePath, distinguishing an absent row (set=false) from an explicit empty array [].
func ReadDispatchIntakeSourcesPresence(ctx context.Context, storePath string) ([]string, bool, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer s.Close()
	var sources []string
	var set bool
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		sources, set, readErr = ReadDispatchIntakeSourcesPresenceFromReader(r)
		return readErr
	})
	return sources, set, err
}

// ReadDispatchIntakeSourcesFromReader reads the stored dispatch_intake_sources override inside
// an existing read transaction. Missing tables or absent rows return nil, nil.
func ReadDispatchIntakeSourcesFromReader(r *store.Reader) ([]string, error) {
	sources, set, err := ReadDispatchIntakeSourcesPresenceFromReader(r)
	if err != nil || !set {
		return nil, err
	}
	return sources, nil
}

// ReadDispatchScopeRulesFromReader reads the stored dispatch_scope_rules override inside an
// existing read transaction. Missing tables or absent rows return nil, nil.
func ReadDispatchScopeRulesFromReader(r *store.Reader) (*DispatchScopeRulesConfig, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, DispatchScopeRules).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var cfg DispatchScopeRulesConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", DispatchScopeRules, err)
	}
	return &cfg, nil
}

// ReadDispatchScopeRules reads the stored dispatch_scope_rules override from storePath.
// Missing stores, tables, or rows return nil, nil.
func ReadDispatchScopeRules(ctx context.Context, storePath string) (*DispatchScopeRulesConfig, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer s.Close()
	var cfg *DispatchScopeRulesConfig
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		cfg, readErr = ReadDispatchScopeRulesFromReader(r)
		return readErr
	})
	return cfg, err
}

// ReadDispatchRoadmapFocusFromReader reads the stored dispatch_roadmap_focus override inside
// an existing read transaction. Missing tables or absent rows return nil, nil.
func ReadDispatchRoadmapFocusFromReader(r *store.Reader) ([]string, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, DispatchRoadmapFocus).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var roadmaps []string
	if err := json.Unmarshal([]byte(raw), &roadmaps); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", DispatchRoadmapFocus, err)
	}
	return roadmaps, nil
}

// ReadDispatchRoadmapFocus reads the stored dispatch_roadmap_focus override from storePath.
// Missing stores, tables, or rows return nil, nil.
func ReadDispatchRoadmapFocus(ctx context.Context, storePath string) ([]string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer s.Close()
	var roadmaps []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		roadmaps, readErr = ReadDispatchRoadmapFocusFromReader(r)
		return readErr
	})
	return roadmaps, err
}

// EffectiveDispatchScope resolves whether a dispatch-scope filter is active, which intake_source
// doors are admitted, and the effective pool-entry expansion rules. When dispatch_intake_sources is
// explicitly set to [] without a roadmap focus, scope is active with zero automatic doors and
// unset rules default to false.
func EffectiveDispatchScope(storedSources []string, sourcesSet bool, roadmaps []string, storedRules *DispatchScopeRulesConfig) (active bool, sources []string, rules ResolvedDispatchScopeRules) {
	if sourcesSet {
		defaultOn := len(storedSources) > 0 || len(roadmaps) > 0
		return true, storedSources, ResolveDispatchScopeRules(storedRules, defaultOn)
	}
	if len(roadmaps) > 0 {
		return true, slices.Clone(InterruptIntakeSources), ResolveDispatchScopeRules(storedRules, true)
	}
	return false, nil, DefaultDispatchScopeRules(true)
}

// EffectiveDispatchIntakeSources returns the intake_source doors that scope dispatch. A stored
// dispatch_intake_sources filter stands as set. With no stored filter, an active roadmap focus
// scopes dispatch to InterruptIntakeSources so other roadmaps stay paused; with neither, nil means
// every door dispatches.
func EffectiveDispatchIntakeSources(sources, roadmaps []string) []string {
	if len(sources) > 0 {
		return sources
	}
	if len(roadmaps) > 0 {
		return slices.Clone(InterruptIntakeSources)
	}
	return nil
}

// ReadDispatchIntakeSources reads the stored dispatch_intake_sources override from storePath.
// Missing stores, tables, or rows return nil, nil.
func ReadDispatchIntakeSources(ctx context.Context, storePath string) ([]string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer s.Close()
	var sources []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		sources, readErr = ReadDispatchIntakeSourcesFromReader(r)
		return readErr
	})
	return sources, err
}

// ReadDispatchScopeUnpausedFromReader reads the stored dispatch_scope_unpaused list inside
// an existing read transaction. Missing tables or absent rows return nil, nil.
func ReadDispatchScopeUnpausedFromReader(r *store.Reader) ([]string, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, DispatchScopeUnpaused).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var targets []string
	if err := json.Unmarshal([]byte(raw), &targets); err != nil {
		return nil, fmt.Errorf("decoding %s: %w", DispatchScopeUnpaused, err)
	}
	return targets, nil
}

// ReadDispatchScopeUnpaused reads the stored dispatch_scope_unpaused list from storePath.
// Missing stores, tables, or rows return nil, nil.
func ReadDispatchScopeUnpaused(ctx context.Context, storePath string) ([]string, error) {
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer s.Close()
	var targets []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		targets, readErr = ReadDispatchScopeUnpausedFromReader(r)
		return readErr
	})
	return targets, err
}

// SetDispatchScopeUnpaused replaces dispatch_scope_unpaused with targets (or clears it when empty).
func SetDispatchScopeUnpaused(ctx context.Context, storePath string, targets []string, actor string, at time.Time, loopPresent bool) (bool, error) {
	if len(targets) == 0 {
		return mutateDispatchScopeUnpaused(ctx, storePath, actor, at, loopPresent, func([]string) []string {
			return nil
		})
	}
	clean, err := normalizeScopeTargets(targets)
	if err != nil {
		return false, err
	}
	sort.Strings(clean)
	return mutateDispatchScopeUnpaused(ctx, storePath, actor, at, loopPresent, func([]string) []string {
		return clean
	})
}

// UnpauseDispatchScopeTargets adds one or more item or alert triage IDs to dispatch_scope_unpaused
// without widening dispatch_intake_sources.
func UnpauseDispatchScopeTargets(ctx context.Context, storePath string, targets []string, actor string, at time.Time, loopPresent bool) (bool, error) {
	clean, err := normalizeScopeTargets(targets)
	if err != nil {
		return false, err
	}
	return mutateDispatchScopeUnpaused(ctx, storePath, actor, at, loopPresent, func(existing []string) []string {
		merged := append([]string(nil), existing...)
		for _, id := range clean {
			if !slices.Contains(merged, id) {
				merged = append(merged, id)
			}
		}
		sort.Strings(merged)
		return merged
	})
}

// RepauseDispatchScopeTargets removes one or more item or alert triage IDs from dispatch_scope_unpaused.
func RepauseDispatchScopeTargets(ctx context.Context, storePath string, targets []string, actor string, at time.Time, loopPresent bool) (bool, error) {
	clean, err := normalizeScopeTargets(targets)
	if err != nil {
		return false, err
	}
	remove := make(map[string]bool, len(clean))
	for _, id := range clean {
		remove[id] = true
	}
	return mutateDispatchScopeUnpaused(ctx, storePath, actor, at, loopPresent, func(existing []string) []string {
		var next []string
		for _, id := range existing {
			if !remove[id] {
				next = append(next, id)
			}
		}
		return next
	})
}

func normalizeScopeTargets(targets []string) ([]string, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("%s requires at least one target ID", DispatchScopeUnpaused)
	}
	seen := make(map[string]bool, len(targets))
	clean := make([]string, 0, len(targets))
	for _, raw := range targets {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, fmt.Errorf("%s target ID must not be empty", DispatchScopeUnpaused)
		}
		if !seen[id] {
			seen[id] = true
			clean = append(clean, id)
		}
	}
	return clean, nil
}

func mutateDispatchScopeUnpaused(ctx context.Context, storePath, actor string, at time.Time, loopPresent bool, update func([]string) []string) (bool, error) {
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return false, err
	}
	defer s.Close()
	changed := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(storelog.RuntimeConfigSchema); err != nil {
			return err
		}
		var prevRaw string
		var existing []string
		hadPrev := true
		if err := tx.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, DispatchScopeUnpaused).Scan(&prevRaw); errors.Is(err, sql.ErrNoRows) {
			hadPrev = false
		} else if err != nil {
			return err
		} else if err := json.Unmarshal([]byte(prevRaw), &existing); err != nil {
			return fmt.Errorf("decoding %s: %w", DispatchScopeUnpaused, err)
		}
		next := update(existing)
		if len(next) == 0 {
			if !hadPrev {
				return nil
			}
			if _, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key=?`, DispatchScopeUnpaused); err != nil {
				return err
			}
			changed = true
			return emit(tx, DispatchScopeUnpaused, decode(prevRaw), nil, "operator", actor, loopPresent, at)
		}
		body, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if hadPrev && sameJSON(prevRaw, body) {
			return nil
		}
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
VALUES(?,?,'operator',?,?) ON CONFLICT(key) DO UPDATE SET
value_json=excluded.value_json,source=excluded.source,updated_at=excluded.updated_at,updated_by=excluded.updated_by`, DispatchScopeUnpaused, string(body), at.UTC().Format(time.RFC3339Nano), actor); err != nil {
			return err
		}
		var previous any
		if hadPrev {
			previous = decode(prevRaw)
		}
		changed = true
		return emit(tx, DispatchScopeUnpaused, previous, decode(string(body)), "operator", actor, loopPresent, at)
	})
	return changed, err
}

func contains(key string) bool {
	i := sort.SearchStrings(sortedKeys, key)
	return i < len(sortedKeys) && sortedKeys[i] == key
}

func validateExpressBonusSpec(spec ExpressBonusSpec) error {
	switch spec.Mode {
	case "", "ratio", "fixed", "floor":
	default:
		return fmt.Errorf("unknown mode %q (want ratio, fixed, or floor)", spec.Mode)
	}
	if spec.Ratio != nil && (math.IsNaN(*spec.Ratio) || math.IsInf(*spec.Ratio, 0) || *spec.Ratio < 0) {
		return fmt.Errorf("ratio must be zero or more")
	}
	if spec.Count != nil && *spec.Count < 0 {
		return fmt.Errorf("count must be zero or more")
	}
	if spec.Floor != nil && *spec.Floor < 0 {
		return fmt.Errorf("floor must be zero or more")
	}
	if spec.Mode == "fixed" && spec.Count == nil {
		return fmt.Errorf("mode fixed requires count")
	}
	if spec.Mode == "floor" && spec.Floor == nil {
		return fmt.Errorf("mode floor requires floor")
	}
	return nil
}

// ResolveExpressLimit computes the express lane cap as bonus capacity above ordinaryLanes.
// When hasOverride is true, override may be an int/float64 fixed count or an ExpressBonusSpec.
// When neither override nor positive settingsExpress is present, it defaults to
// DefaultExpressRatio (0.5) of ordinaryLanes with a floor of DefaultExpressFloor (1).
func ResolveExpressLimit(ordinaryLanes int, settingsExpress int64, override any, hasOverride bool) (int, bool) {
	if hasOverride {
		switch v := override.(type) {
		case int:
			return max(0, v), true
		case int64:
			return max(0, int(v)), true
		case float64:
			return max(0, int(v)), true
		case ExpressBonusSpec:
			return evalExpressBonusSpec(ordinaryLanes, v), true
		case *ExpressBonusSpec:
			if v != nil {
				return evalExpressBonusSpec(ordinaryLanes, *v), true
			}
		case map[string]any:
			raw, err := json.Marshal(v)
			if err == nil {
				var spec ExpressBonusSpec
				if json.Unmarshal(raw, &spec) == nil {
					return evalExpressBonusSpec(ordinaryLanes, spec), true
				}
			}
		}
	}
	if settingsExpress > 0 {
		return int(settingsExpress), true
	}
	n := int(math.Ceil(float64(max(0, ordinaryLanes)) * DefaultExpressRatio))
	if n < DefaultExpressFloor {
		n = DefaultExpressFloor
	}
	return n, true
}

func evalExpressBonusSpec(ordinaryLanes int, spec ExpressBonusSpec) int {
	switch {
	case spec.Mode == "fixed" || (spec.Mode == "" && spec.Count != nil && spec.Ratio == nil):
		n := 0
		if spec.Count != nil {
			n = *spec.Count
		}
		if spec.Floor != nil && n < *spec.Floor {
			n = *spec.Floor
		}
		return max(0, n)
	case spec.Mode == "floor" || (spec.Mode == "" && spec.Floor != nil && spec.Ratio == nil && spec.Count == nil):
		n := 0
		if spec.Floor != nil {
			n = *spec.Floor
		}
		return max(0, n)
	default:
		r := DefaultExpressRatio
		if spec.Ratio != nil {
			r = *spec.Ratio
		}
		n := int(math.Ceil(float64(max(0, ordinaryLanes)) * r))
		if spec.Floor != nil && n < *spec.Floor {
			n = *spec.Floor
		}
		return max(0, n)
	}
}

// ReadExpressOverrideFromReader reads the stored express_lanes override if present.
func ReadExpressOverrideFromReader(r *store.Reader) (any, bool, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, false, err
	}
	var raw string
	if err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key=?`, ExpressLanes).Scan(&raw); errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return decode(raw), true, nil
}

// ReadCapsFromReader reads positive backend_caps and seat_caps from drain_runtime_config.
// Caps of 0 or null impose no ceiling and are omitted from the returned maps.
func ReadCapsFromReader(r *store.Reader) (backendCaps map[string]int, seatCaps map[string]int, err error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil || !exists {
		return nil, nil, err
	}
	backendCaps, err = readPositiveCapMap(r, BackendCaps)
	if err != nil {
		return nil, nil, err
	}
	seatCaps, err = readPositiveCapMap(r, SeatCaps)
	if err != nil {
		return nil, nil, err
	}
	return backendCaps, seatCaps, nil
}

func readPositiveCapMap(r *store.Reader, key string) (map[string]int, error) {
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
	out := make(map[string]int, len(m))
	for k, v := range m {
		if v != nil && *v > 0 {
			out[k] = *v
		}
	}
	return out, nil
}

var sortedKeys = func() []string {
	k := append([]string(nil), Keys...)
	sort.Strings(k)
	return k
}()

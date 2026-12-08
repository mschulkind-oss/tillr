package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/pelletier/go-toml/v2"
)

const (
	ruleSetKind      = "watch.rule.set"
	ruleResetKind    = "watch.rule.reset"
	ruleOverridesDDL = `
CREATE TABLE IF NOT EXISTS watch_rule_overrides (
 rule_id TEXT PRIMARY KEY,
 rule_toml TEXT NOT NULL,
 set_by TEXT NOT NULL,
 set_at INTEGER NOT NULL
);
`
)

// EffectiveRule is a whole loaded rule with its effective source ("shipped", "file", or "store").
type EffectiveRule struct {
	Rule
	Source string
}

func isSortedUniqueByID(rules []Rule) bool {
	for i := 1; i < len(rules); i++ {
		if rules[i-1].ID >= rules[i].ID {
			return false
		}
	}
	return true
}

// EffectiveRules returns the validated effective rules in ID order with their source.
// A stored rule replaces the whole file or shipped rule of the same ID, even when disabled.
func EffectiveRules(rd StateQuerier, fileRules []Rule) ([]EffectiveRule, error) {
	stored, err := ReadStoredRules(rd)
	if err != nil {
		return nil, err
	}
	if len(stored) == 0 && isSortedUniqueByID(fileRules) {
		result := make([]EffectiveRule, len(fileRules))
		for i, r := range fileRules {
			src := r.origin
			if src == "" {
				src = RuleSourceFile
			}
			result[i] = EffectiveRule{Rule: r, Source: src}
		}
		return result, nil
	}
	byID := make(map[string]EffectiveRule, len(fileRules)+len(stored))
	for _, r := range fileRules {
		src := r.origin
		if src == "" {
			src = RuleSourceFile
		}
		byID[r.ID] = EffectiveRule{Rule: r, Source: src}
	}
	for _, r := range stored {
		r.origin = RuleSourceStore
		byID[r.ID] = EffectiveRule{Rule: r, Source: RuleSourceStore}
	}
	result := make([]EffectiveRule, 0, len(byID))
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		result = append(result, byID[id])
	}
	return result, nil
}

// ReadEffectiveRules returns the validated rules in ID order. A stored rule
// replaces the whole file rule, even when disabled. It never migrates the store.
func ReadEffectiveRules(rd StateQuerier, fileRules []Rule) ([]Rule, error) {
	rules, _, err := readEffectiveRules(rd, fileRules)
	return rules, err
}

func readEffectiveRules(rd StateQuerier, fileRules []Rule) ([]Rule, map[string]bool, error) {
	stored, err := ReadStoredRules(rd)
	if err != nil {
		return nil, nil, err
	}
	if len(stored) == 0 && isSortedUniqueByID(fileRules) {
		return fileRules, nil, nil
	}
	byID := make(map[string]EffectiveRule, len(fileRules)+len(stored))
	for _, r := range fileRules {
		src := r.origin
		if src == "" {
			src = RuleSourceFile
		}
		byID[r.ID] = EffectiveRule{Rule: r, Source: src}
	}
	for _, r := range stored {
		r.origin = RuleSourceStore
		byID[r.ID] = EffectiveRule{Rule: r, Source: RuleSourceStore}
	}
	disabledOverrides := make(map[string]bool)
	result := make([]Rule, 0, len(byID))
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		r := byID[id]
		result = append(result, r.Rule)
		if r.Source == RuleSourceStore && !r.Enabled {
			disabledOverrides[r.ID] = true
		}
	}
	return result, disabledOverrides, nil
}

type storedRuleKey struct {
	id, text   string
	standalone bool
}

var storedRuleCache sync.Map

// ReadStoredRules returns validated stored rules in ID order. A store without
// watch_rule_overrides has no stored rules, so readers need not migrate the store.
func ReadStoredRules(rd StateQuerier) ([]Rule, error) {
	rows, err := rd.Query(`SELECT rule_id, rule_toml FROM watch_rule_overrides ORDER BY rule_id`)
	if err != nil {
		if isMissingTableError(err, "watch_rule_overrides") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var stored []Rule
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		_, standalone := rd.(stateTabler)
		if sc, ok := rd.(interface{ isSidecar() bool }); ok && sc.isSidecar() {
			standalone = false
		}
		key := storedRuleKey{id: id, text: text, standalone: standalone}
		if cached, ok := storedRuleCache.Load(key); ok {
			stored = append(stored, cached.(Rule))
			continue
		}
		source := fmt.Sprintf("store (stored rule %q)", id)
		load := LoadRuleDocument
		if standalone {
			load = LoadStandaloneRuleDocument
		}
		rules, err := load(source, []byte(text))
		if err != nil {
			return nil, err
		}
		if len(rules) != 1 || rules[0].ID != id {
			return nil, fmt.Errorf("%s: expected one rule with the row's id", source)
		}
		storedRuleCache.Store(key, rules[0])
		stored = append(stored, rules[0])
	}
	return stored, rows.Err()
}

func isMissingTableError(err error, table string) bool {
	return err != nil && strings.Contains(err.Error(), "no such table: "+table)
}

func tableExists(rd StateQuerier, table string) (bool, error) {
	if sp, ok := rd.(schemaCacheProvider); ok {
		return sp.schemaCache().tableExists(rd, table)
	}
	var exists bool
	err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)`, table).Scan(&exists)
	return exists, err
}

// RuleStore writes rule overrides and their events in one store transaction.
// FileRules are the validated baseline rules loaded from --rules.
type RuleStore struct {
	Store *store.Store
	// State is a standalone watch state, used when Store is nil.
	State     WatchState
	FileRules []Rule
	Clock     func() time.Time
}

func (s RuleStore) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

func (s RuleStore) Add(ctx context.Context, source string, doc []byte, by string) error {
	if by == "" {
		return fmt.Errorf("--by is required and must not be empty")
	}
	load := LoadRuleDocument
	if s.Store == nil && s.State != nil {
		load = LoadStandaloneRuleDocument
	}
	rules, err := load(source, doc)
	if err != nil {
		return err
	}
	return s.change(ctx, by, func(tx StateWriter, _ []EffectiveRule, now time.Time) error {
		return setRules(tx, rules, by, now)
	})
}

func (s RuleStore) Tune(ctx context.Context, id string, sets []string, by string) error {
	if len(sets) == 0 {
		return fmt.Errorf("tune requires at least one --set")
	}
	return s.change(ctx, by, func(tx StateWriter, effective []EffectiveRule, now time.Time) error {
		i := slices.IndexFunc(effective, func(r EffectiveRule) bool { return r.ID == id })
		if i < 0 {
			return fmt.Errorf("no effective rule %q", id)
		}
		table := cloneTable(effective[i].table)
		if table == nil {
			return fmt.Errorf("rule %q was not loaded from TOML", id)
		}
		for _, set := range sets {
			if err := setRuleKey(table, set); err != nil {
				return err
			}
		}
		text, err := EncodeRules([]Rule{{ID: id, table: table}})
		if err != nil {
			return err
		}
		load := LoadRuleDocument
		if s.Store == nil && s.State != nil {
			load = LoadStandaloneRuleDocument
		}
		rules, err := load("store", text)
		if err != nil {
			return err
		}
		return setRules(tx, rules, by, now)
	})
}

func (s RuleStore) Reset(ctx context.Context, id, by string) error {
	return s.change(ctx, by, func(tx StateWriter, effective []EffectiveRule, now time.Time) error {
		if !slices.ContainsFunc(effective, func(r EffectiveRule) bool { return r.ID == id && r.Source == "store" }) {
			return fmt.Errorf("no stored rule %q", id)
		}
		if _, err := tx.Exec(`DELETE FROM watch_rule_overrides WHERE rule_id=?`, id); err != nil {
			return err
		}
		changeSeq, err := appendRuleChange(tx, ruleResetKind, id, by, now)
		if err != nil {
			return err
		}
		if changeSeq, err = ruleChangeBaselineSeq(tx, changeSeq); err != nil {
			return err
		}
		if _, err := tx.Exec(ruleBaselinesDDL); err != nil {
			return err
		}
		return updateBaselineOnReset(tx, id, s.FileRules, changeSeq, now.UnixMilli())
	})
}

func (s RuleStore) change(ctx context.Context, by string, apply func(StateWriter, []EffectiveRule, time.Time) error) error {
	if by == "" {
		return fmt.Errorf("--by is required and must not be empty")
	}
	var state WatchState = s.State
	if state == nil && s.Store != nil {
		state = StoreState{Store: s.Store}
	}
	if state == nil {
		return fmt.Errorf("watch: RuleStore requires Store or State")
	}
	return state.WriteState(ctx, func(tx StateWriter) error {
		effective, err := EffectiveRules(tx, s.FileRules)
		if err != nil {
			return err
		}
		return apply(tx, effective, s.now())
	})
}

func setRules(tx StateWriter, rules []Rule, by string, now time.Time) error {
	if len(rules) == 0 {
		return nil
	}
	// A pre-watch store can accept its first override without a separate
	// migration commit. If any override or event fails, this DDL rolls back too.
	if _, err := tx.Exec(ruleOverridesDDL); err != nil {
		return err
	}
	if _, err := tx.Exec(ruleBaselinesDDL); err != nil {
		return err
	}
	for _, r := range rules {
		text, err := EncodeRules([]Rule{r})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO watch_rule_overrides(rule_id, rule_toml, set_by, set_at)
VALUES (?,?,?,?) ON CONFLICT(rule_id) DO UPDATE SET
rule_toml=excluded.rule_toml, set_by=excluded.set_by, set_at=excluded.set_at`, r.ID, string(text), by, now.UnixMilli()); err != nil {
			return err
		}
		changeSeq, err := appendRuleChange(tx, ruleSetKind, r.ID, by, now)
		if err != nil {
			return err
		}
		if changeSeq, err = ruleChangeBaselineSeq(tx, changeSeq); err != nil {
			return err
		}
		if err := updateBaselineForRule(tx, r, changeSeq, now.UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

func appendRuleChange(tx StateWriter, kind, id, by string, now time.Time) (int64, error) {
	payload, err := json.Marshal(map[string]string{"rule_id": id, "by": by})
	if err != nil {
		return 0, err
	}
	return tx.AppendNotice(StateEvent{Kind: kind, ObjectType: "rule", ObjectID: id, Payload: payload, At: now})
}

// ruleChangeBaselineSeq answers the observation sequence a rule change
// baselines at. The tillr store numbers its notices and observations in one
// sequence, so the change's own notice is that point; a standalone state file
// numbers notices apart from its source, so the point is the source head.
func ruleChangeBaselineSeq(tx StateWriter, changeSeq int64) (int64, error) {
	if storeTxOf(tx) != nil {
		return changeSeq, nil
	}
	return stateHeadSeq(tx)
}

func setRuleKey(table map[string]any, set string) error {
	path, raw, ok := strings.Cut(set, "=")
	if !ok || !validEventPath(path) {
		return fmt.Errorf("invalid --set %q: expected key=value", set)
	}
	parts := strings.Split(path, ".")
	if parts[0] == "id" {
		return fmt.Errorf("--set cannot change id")
	}
	var value map[string]any
	if err := toml.Unmarshal([]byte("value = "+raw), &value); err != nil {
		return fmt.Errorf("--set %s: %w", path, err)
	}
	v, ok := value["value"]
	if !ok || len(value) != 1 {
		return fmt.Errorf("--set %s: expected one TOML value", path)
	}
	for _, key := range parts[:len(parts)-1] {
		next := make(map[string]any)
		if existing, ok := table[key]; ok {
			old, ok := existing.(map[string]any)
			if !ok {
				return fmt.Errorf("--set %s: %s is not a table", path, key)
			}
			next = cloneTable(old)
		}
		table[key] = next
		table = next
	}
	table[parts[len(parts)-1]] = v
	return nil
}

func cloneTable(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneTOMLValue(v)
	}
	return out
}

func cloneTOMLValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneTable(x)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = cloneTOMLValue(elem)
		}
		return out
	default:
		return v
	}
}

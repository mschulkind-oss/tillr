package watch

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"
)

const ruleBaselinesDDL = `
CREATE TABLE IF NOT EXISTS watch_rule_baselines (
 rule_id TEXT PRIMARY KEY,
 definition_hash TEXT NOT NULL,
 eval_definition_hash TEXT,
 enabled INTEGER NOT NULL,
 first_loaded_seq INTEGER NOT NULL,
 first_loaded_at INTEGER NOT NULL,
 loaded_seq INTEGER NOT NULL,
 loaded_at INTEGER NOT NULL
);
`

type ruleBaselineColKey string

func watchRuleBaselinesHasColumn(rd StateQuerier, name string) (bool, error) {
	if sp, ok := rd.(schemaCacheProvider); ok {
		return sp.schemaCache().tableHasColumn(rd, "watch_rule_baselines", name)
	}
	v, err := readOnce(rd, ruleBaselineColKey(name), func() (any, error) {
		var ok bool
		err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('watch_rule_baselines') WHERE name = ?)`, name).Scan(&ok)
		return ok, err
	})
	if err != nil {
		return false, err
	}
	return v.(bool), nil
}

func ensureRuleBaselinesEvalColumn(tx StateWriter) error {
	var ok bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('watch_rule_baselines') WHERE name = 'eval_definition_hash')`).Scan(&ok); err != nil {
		return err
	}
	if ok {
		return nil
	}
	_, err := tx.Exec(`ALTER TABLE watch_rule_baselines ADD COLUMN eval_definition_hash TEXT`)
	return err
}

func ruleDefinitionChanged(r Rule, baselines map[string]ruleBaseline) bool {
	return ruleDefinitionChangedWith(r, baselines, definitionHash)
}

func ruleDefinitionChangedWith(r Rule, baselines map[string]ruleBaseline, hashFn func(Rule) string) bool {
	b, ok := baselines[r.ID]
	if !ok {
		return false
	}
	evalHash := b.evalDefinitionHash
	if evalHash == "" {
		evalHash = b.definitionHash
	}
	return evalHash != hashFn(r)
}

func readRuleBaselines(rd StateQuerier) (map[string]ruleBaseline, error) {
	hasTable, err := tableExists(rd, "watch_rule_baselines")
	if err != nil || !hasTable {
		return nil, err
	}
	hasEvalCol, err := watchRuleBaselinesHasColumn(rd, "eval_definition_hash")
	if err != nil {
		return nil, err
	}
	cols := `rule_id, definition_hash, definition_hash, enabled, first_loaded_seq, first_loaded_at, loaded_seq, loaded_at`
	if hasEvalCol {
		cols = `rule_id, definition_hash, COALESCE(eval_definition_hash, definition_hash), enabled, first_loaded_seq, first_loaded_at, loaded_seq, loaded_at`
	}
	rows, err := rd.Query(`SELECT ` + cols + ` FROM watch_rule_baselines`)
	if err != nil {
		if isMissingTableError(err, "watch_rule_baselines") {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]ruleBaseline{}
	for rows.Next() {
		var b ruleBaseline
		var enabled int
		if err := rows.Scan(&b.ruleID, &b.definitionHash, &b.evalDefinitionHash, &enabled, &b.firstLoadedSeq, &b.firstLoadedAt, &b.loadedSeq, &b.loadedAt); err != nil {
			return nil, err
		}
		b.enabled = enabled != 0
		out[b.ruleID] = b
	}
	return out, rows.Err()
}

func readRuleBaselineRow(q interface {
	QueryRow(string, ...any) *sql.Row
}, ruleID string) (ruleBaseline, bool, error) {
	var hasEvalCol bool
	if err := q.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('watch_rule_baselines') WHERE name = 'eval_definition_hash')`).Scan(&hasEvalCol); err != nil {
		return ruleBaseline{}, false, err
	}
	cols := `rule_id, definition_hash, definition_hash, enabled, first_loaded_seq, first_loaded_at, loaded_seq, loaded_at`
	if hasEvalCol {
		cols = `rule_id, definition_hash, COALESCE(eval_definition_hash, definition_hash), enabled, first_loaded_seq, first_loaded_at, loaded_seq, loaded_at`
	}
	var b ruleBaseline
	var enabled int
	err := q.QueryRow(`SELECT `+cols+` FROM watch_rule_baselines WHERE rule_id=?`, ruleID).
		Scan(&b.ruleID, &b.definitionHash, &b.evalDefinitionHash, &enabled, &b.firstLoadedSeq, &b.firstLoadedAt, &b.loadedSeq, &b.loadedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ruleBaseline{}, false, nil
	}
	if err != nil {
		return ruleBaseline{}, false, err
	}
	b.enabled = enabled != 0
	return b, true, nil
}

func (changes *episodeChanges) planBaselines(rules []Rule, results []RuleResult, fullRules []Rule, live bool, baselines map[string]ruleBaseline, startHead int64, now time.Time) {
	changes.planBaselinesWith(rules, results, fullRules, live, baselines, startHead, now, definitionHash)
}

func (changes *episodeChanges) planBaselinesWith(rules []Rule, results []RuleResult, fullRules []Rule, live bool, baselines map[string]ruleBaseline, startHead int64, now time.Time, hashFn func(Rule) string) {
	nowMS := now.UnixMilli()
	seen := make(map[string]bool, len(rules))
	for i, r := range rules {
		seen[r.ID] = true
		res := results[i]
		if !res.Disabled && res.Diagnostic() == "" {
			hash := hashFn(r)
			row, exists := baselines[r.ID]
			if !exists {
				ruleID := r.ID
				*changes = append(*changes, func(tx StateWriter) error {
					if err := ensureRuleBaselinesEvalColumn(tx); err != nil {
						return err
					}
					_, err := tx.Exec(`INSERT INTO watch_rule_baselines(rule_id, definition_hash, eval_definition_hash, enabled, first_loaded_seq, first_loaded_at, loaded_seq, loaded_at) VALUES (?,?,?,1,?,?,?,?)`,
						ruleID, hash, hash, startHead, nowMS, startHead, nowMS)
					return err
				})
			} else if !row.enabled || row.definitionHash != hash {
				ruleID := r.ID
				*changes = append(*changes, func(tx StateWriter) error {
					if err := ensureRuleBaselinesEvalColumn(tx); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE watch_rule_baselines SET definition_hash=?, eval_definition_hash=?, enabled=1, loaded_seq=?, loaded_at=? WHERE rule_id=?`,
						hash, hash, startHead, nowMS, ruleID)
					return err
				})
			} else if row.evalDefinitionHash != hash {
				ruleID := r.ID
				*changes = append(*changes, func(tx StateWriter) error {
					if err := ensureRuleBaselinesEvalColumn(tx); err != nil {
						return err
					}
					_, err := tx.Exec(`UPDATE watch_rule_baselines SET eval_definition_hash=? WHERE rule_id=?`,
						hash, ruleID)
					return err
				})
			}
		} else if res.Diagnostic() != "" {
			if row, exists := baselines[r.ID]; exists {
				hash := hashFn(r)
				if row.enabled || row.definitionHash != hash || row.evalDefinitionHash != hash {
					ruleID := r.ID
					*changes = append(*changes, func(tx StateWriter) error {
						if err := ensureRuleBaselinesEvalColumn(tx); err != nil {
							return err
						}
						_, err := tx.Exec(`UPDATE watch_rule_baselines SET definition_hash=?, eval_definition_hash=?, enabled=0 WHERE rule_id=?`,
							hash, hash, ruleID)
						return err
					})
				}
			}
		} else if !r.Enabled {
			if row, exists := baselines[r.ID]; exists && row.enabled {
				ruleID := r.ID
				*changes = append(*changes, func(tx StateWriter) error {
					_, err := tx.Exec(`UPDATE watch_rule_baselines SET enabled=0 WHERE rule_id=?`, ruleID)
					return err
				})
			}
		}
	}
	if !live {
		for _, r := range fullRules {
			if seen[r.ID] || r.Enabled {
				continue
			}
			if row, exists := baselines[r.ID]; exists && row.enabled {
				ruleID := r.ID
				*changes = append(*changes, func(tx StateWriter) error {
					_, err := tx.Exec(`UPDATE watch_rule_baselines SET enabled=0 WHERE rule_id=?`, ruleID)
					return err
				})
			}
		}
		return
	}
	for _, id := range slices.Sorted(maps.Keys(baselines)) {
		if seen[id] || !baselines[id].enabled {
			continue
		}
		ruleID := id
		*changes = append(*changes, func(tx StateWriter) error {
			_, err := tx.Exec(`UPDATE watch_rule_baselines SET enabled=0 WHERE rule_id=?`, ruleID)
			return err
		})
	}
}

func updateBaselineForRule(tx StateWriter, r Rule, changeSeq, nowMS int64) error {
	if err := ensureRuleBaselinesEvalColumn(tx); err != nil {
		return err
	}
	row, exists, err := readRuleBaselineRow(tx, r.ID)
	if err != nil {
		return err
	}
	if r.Enabled && r.evaluatorReason() == "" {
		hash := definitionHash(r)
		if !exists {
			_, err = tx.Exec(`INSERT INTO watch_rule_baselines(rule_id, definition_hash, eval_definition_hash, enabled, first_loaded_seq, first_loaded_at, loaded_seq, loaded_at) VALUES (?,?,?,1,?,?,?,?)`,
				r.ID, hash, hash, changeSeq, nowMS, changeSeq, nowMS)
			return err
		}
		if !row.enabled || row.definitionHash != hash {
			_, err = tx.Exec(`UPDATE watch_rule_baselines SET eval_definition_hash=COALESCE(eval_definition_hash, definition_hash), definition_hash=?, enabled=1, loaded_seq=?, loaded_at=? WHERE rule_id=?`,
				hash, changeSeq, nowMS, r.ID)
			return err
		}
		return nil
	}
	if !r.Enabled && exists && row.enabled {
		_, err = tx.Exec(`UPDATE watch_rule_baselines SET enabled=0 WHERE rule_id=?`, r.ID)
		return err
	}
	return nil
}

func updateBaselineOnReset(tx StateWriter, id string, fileRules []Rule, changeSeq, nowMS int64) error {
	if i := slices.IndexFunc(fileRules, func(r Rule) bool { return r.ID == id }); i >= 0 {
		fr := fileRules[i]
		if fr.Enabled && fr.evaluatorReason() == "" {
			return updateBaselineForRule(tx, fr, changeSeq, nowMS)
		}
	}
	row, exists, err := readRuleBaselineRow(tx, id)
	if err != nil {
		return err
	}
	if exists && row.enabled {
		_, err = tx.Exec(`UPDATE watch_rule_baselines SET enabled=0 WHERE rule_id=?`, id)
		return err
	}
	return nil
}

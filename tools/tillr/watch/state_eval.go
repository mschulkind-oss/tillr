package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// DefaultSourceID keys an evaluator's source in source_cursors when the
// evaluator names none.
const DefaultSourceID = "default"

// sourceStateView is what a source derivation reads from a standalone state
// snapshot: each rule's first-loaded baseline within the recorded source
// epoch, and the active composite subjects of each rule.
type sourceStateView struct {
	hasEpoch  bool
	epoch     int64
	cursor    SourceCursor
	baselines map[string]ruleBaseline
	active    activeSnapshot
}

func (v *sourceStateView) firstLoadedSeq(ruleID string, cursor SourceCursor) int64 {
	if v == nil || !v.hasEpoch {
		return cursor.Seq
	}
	if v.epoch != cursor.Epoch {
		if cursor.Epoch > v.epoch && cursor.ReplayEpoch {
			// A rotated or truncated file restarted at byte 0, and everything
			// in the new epoch is new.
			return 0
		}
		return cursor.Seq
	}
	if b, ok := v.baselines[ruleID]; ok {
		return b.firstLoadedSeq
	}
	return cursor.Seq
}

func (v *sourceStateView) activeSubjects(ruleID string, n int) (map[string][]string, []string, error) {
	if v == nil {
		return nil, nil, nil
	}
	return v.active.compositeSubjects(ruleID, n), v.active.sortedCompositeKeys(ruleID, n), nil
}

// stateSnapshot is one read of a standalone state before a pass derives
// conditions from the source.
type stateSnapshot struct {
	rules             []Rule
	disabledOverrides map[string]bool
	view              sourceStateView
	token             string
}

func (e Evaluator) sourceID() string {
	if e.SourceID != "" {
		return e.SourceID
	}
	return DefaultSourceID
}

func checkpointKey(sourceID string) string { return "source_checkpoints:" + sourceID }

func extraKey(sourceID string) string { return "source_extra:" + sourceID }

// readSourceCursor answers the cursor recorded for sourceID, if any.
func readSourceCursor(q StateQuerier, sourceID string) (SourceCursor, bool, error) {
	var c SourceCursor
	var dev, ino int64
	err := q.QueryRow(`SELECT epoch, seq, byte_offset, dev, ino FROM source_cursors WHERE source_id = ?`, sourceID).
		Scan(&c.Epoch, &c.Seq, &c.ByteOffset, &dev, &ino)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return SourceCursor{}, false, nil
		}
		return SourceCursor{}, false, err
	}
	c.Dev, c.Ino = uint64(dev), uint64(ino)
	var raw string
	if err := q.QueryRow(`SELECT value FROM watch_meta WHERE key = ?`, checkpointKey(sourceID)).Scan(&raw); err == nil {
		_ = json.Unmarshal([]byte(raw), &c.Checkpoints) // a damaged list only dates old records by the pass clock
	}
	if err := q.QueryRow(`SELECT value FROM watch_meta WHERE key = ?`, extraKey(sourceID)).Scan(&raw); err == nil {
		c.Extra = raw
	}
	return c, true, nil
}

// readStateToken summarizes every row a pass's plan depends on, so a write
// transaction can tell that another writer changed them after the snapshot.
func readStateToken(q StateQuerier, sourceID string) (string, error) {
	var token string
	err := q.QueryRow(`SELECT
 (SELECT COALESCE(MAX(seq), 0) FROM watch_events) || ':' ||
 (SELECT COUNT(*) || '/' || COALESCE(SUM(last_observed_seq), 0) || '/' || COALESCE(SUM(observation_count), 0) FROM alert_episodes WHERE state != 'resolved') || ':' ||
 (SELECT COALESCE(group_concat(v, ','), '') FROM (SELECT rule_id || '/' || definition_hash || '/' || enabled || '/' || first_loaded_seq || '/' || loaded_seq AS v FROM watch_rule_baselines ORDER BY rule_id)) || ':' ||
 (SELECT COALESCE(group_concat(v, ','), '') FROM (SELECT rule_id || '/' || set_at AS v FROM watch_rule_overrides ORDER BY rule_id)) || ':' ||
 (SELECT COUNT(*) || '/' || COUNT(lifted_at) FROM watch_silences) || ':' ||
 COALESCE((SELECT epoch FROM source_cursors WHERE source_id = ?), '-')`, sourceID).Scan(&token)
	return token, err
}

// readStateSnapshot reads the rules, baselines and active episodes a pass
// derives with. live selects the effective rules (file rules with stored
// overrides); otherwise the caller's eligible file rules.
func (e Evaluator) readStateSnapshot(rd StateQuerier, live bool) (stateSnapshot, error) {
	var snap stateSnapshot
	var err error
	if live {
		snap.rules, snap.disabledOverrides, err = readEffectiveRules(rd, e.Rules)
		if err != nil {
			return snap, err
		}
	} else {
		snap.rules = commandRules(e.Rules)
	}
	if snap.view.baselines, err = readRuleBaselines(rd); err != nil {
		return snap, err
	}
	if snap.view.cursor, snap.view.hasEpoch, err = readSourceCursor(rd, e.sourceID()); err != nil {
		return snap, err
	}
	snap.view.epoch = snap.view.cursor.Epoch
	if snap.view.active, err = loadActiveEpisodes(rd, nil); err != nil {
		return snap, err
	}
	snap.token, err = readStateToken(rd, e.sourceID())
	return snap, err
}

// deriveFromState derives every rule's conditions from the source, reading
// baselines and active subjects from snap.
func (e Evaluator) deriveFromState(ctx context.Context, snap *stateSnapshot, git gitSnapshot, ancestors fixerAncestorFacts, now time.Time) ([]RuleResult, []map[string]*condition, int64, int64, bool, error) {
	derive := e
	derive.view = &snap.view
	return derive.deriveSourceRules(ctx, e.Source, snap.rules, git, ancestors, now)
}

func (e *Evaluator) sourceGitCache() *gitCache {
	if e.mem == nil {
		e.mem = newMemoryState()
	}
	return &e.mem.git
}

// stateRuleResults derives conditions over a standalone state without
// writing it.
func (e Evaluator) stateRuleResults(ctx context.Context, rules []Rule) ([]RuleResult, error) {
	if e.Source == nil && e.Store != nil {
		e.Source = e.storeSource()
	}
	if e.Source == nil {
		return nil, fmt.Errorf("watch: a standalone State needs a Source")
	}
	var snap stateSnapshot
	if err := e.State.ReadState(ctx, func(rd StateReader) error {
		var err error
		snap, err = e.readStateSnapshot(rd, false)
		return err
	}); err != nil {
		return nil, err
	}
	snap.rules = rules
	now := e.now()
	var cache gitCache
	for {
		git, ancestors, err := e.readSourceGit(ctx, rules, &cache)
		if err != nil {
			return nil, err
		}
		results, _, _, _, _, err := e.deriveFromState(ctx, &snap, git, ancestors, now)
		if errors.Is(err, errNewGitFact) {
			continue
		}
		return results, err
	}
}

// evaluateStateRules runs one pass against a standalone state: it reads a
// snapshot, derives conditions from the source without holding the write
// lock, and then applies episode transitions, notices, baselines and the
// source cursor in one short write transaction. A writer that changed the
// snapshot's rows in between sends the pass round again.
func (e *Evaluator) evaluateStateRules(ctx context.Context, live bool) ([]RuleResult, error) {
	if e.Source == nil && e.Store != nil {
		e.Source = e.storeSource()
	}
	if e.Source == nil {
		return nil, fmt.Errorf("watch: a standalone State needs a Source")
	}
	sourceID := e.sourceID()
	for {
		now := e.now()
		var snap stateSnapshot
		if err := e.State.ReadState(ctx, func(rd StateReader) error {
			var err error
			snap, err = e.readStateSnapshot(rd, live)
			return err
		}); err != nil {
			return nil, err
		}
		rules := snap.rules
		scopeRules, err := e.scopeRulesForStore(ctx, rules)
		if err != nil {
			return nil, err
		}
		if err := requireRoot(e.Root, scopeRules); err != nil {
			return nil, err
		}
		git, ancestors, err := e.readSourceGit(ctx, scopeRules, e.sourceGitCache())
		if err != nil {
			return nil, err
		}
		if e.afterGit != nil {
			e.afterGit()
		}
		results, derived, startHead, passEpoch, hasCursor, err := e.deriveFromState(ctx, &snap, git, ancestors, now)
		if errors.Is(err, errNewGitFact) {
			continue
		}
		if err != nil {
			return nil, err
		}
		lookup := newSourceItemTerminal(ctx, e.Source)
		foldDerivedCauses(rules, derived, lookup)
		var passCursor SourceCursor
		if cs, ok := e.Source.(CursorSource); ok {
			passCursor = cs.PassCursor()
		}
		var dispatchNotices func()
		stale := false
		err = e.State.WriteState(ctx, func(tx StateWriter) error {
			dispatchNotices = nil
			token, err := readStateToken(tx, sourceID)
			if err != nil {
				return err
			}
			if token != snap.token {
				stale = true
				return nil
			}
			baselines := snap.view.baselines
			baselineHead := startHead
			var changes episodeChanges
			if hasCursor {
				if snap.view.hasEpoch && snap.view.epoch != passEpoch {
					// A new source epoch restarts sequence numbering, so
					// every rule's baseline restarts with it.
					baselines = map[string]ruleBaseline{}
					if passEpoch > snap.view.epoch && passCursor.ReplayEpoch {
						baselineHead = 0
					}
					changes = append(changes, func(tx StateWriter) error {
						_, err := tx.Exec(`DELETE FROM watch_rule_baselines`)
						return err
					})
				}
				changes = append(changes, func(tx StateWriter) error {
					_, err := tx.Exec(`INSERT INTO source_cursors (source_id, epoch, seq, byte_offset, dev, ino, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
 ON CONFLICT(source_id) DO UPDATE SET epoch = excluded.epoch, seq = excluded.seq, byte_offset = excluded.byte_offset,
 dev = excluded.dev, ino = excluded.ino, updated_at = excluded.updated_at
 WHERE epoch != excluded.epoch OR seq != excluded.seq OR byte_offset != excluded.byte_offset OR dev != excluded.dev OR ino != excluded.ino`,
						sourceID, passEpoch, startHead, passCursor.ByteOffset, int64(passCursor.Dev), int64(passCursor.Ino), now.UnixMilli())
					if err != nil {
						return err
					}
					if passCursor.Extra != "" {
						if _, err := tx.Exec(`INSERT INTO watch_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value WHERE value != excluded.value`,
							extraKey(sourceID), passCursor.Extra); err != nil {
							return err
						}
					}
					if passCursor.Checkpoints == nil {
						return nil
					}
					raw, err := json.Marshal(passCursor.Checkpoints)
					if err != nil {
						return err
					}
					_, err = tx.Exec(`INSERT INTO watch_meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
						checkpointKey(sourceID), string(raw))
					return err
				})
			}
			activeSnap := snap.view.active
			silences, err := loadSilenceEvalState(tx)
			if err != nil {
				return err
			}
			silences.evaluateAutoLift(rules, derived, activeSnap.forRule, startHead, now, lookup)
			ruleByID := make(map[string]*Rule, len(e.Rules)+len(rules))
			for i := range e.Rules {
				r := e.Rules[i]
				ruleByID[r.ID] = &r
			}
			for i := range rules {
				r := rules[i]
				ruleByID[r.ID] = &r
			}
			reconciled := make(map[string]bool, len(rules))
			var quietCfg *QuietConfig
			if e.Store != nil {
				qc := e.quietConfig()
				quietCfg = &qc
			}
			changes.liftSilences(silences.liftedNow, now)
			for i, subjects := range derived {
				rule := rules[i]
				defChanged := ruleDefinitionChanged(rule, baselines)
				if subjects == nil {
					if !snap.disabledOverrides[rule.ID] && !(defChanged && results[i].Diagnostic() != "") {
						continue
					}
					// A disabled override or newly out-of-scope rule no longer fires for any subject.
					subjects = make(map[string]*condition)
				}
				reconciled[rule.ID] = true
				loadedSeq := effectiveLoadedSeq(rule, baselines, baselineHead)
				if err := changes.reconcile(tx, rule, subjects, activeSnap.forRule(rule.ID), startHead, startHead, loadedSeq, defChanged, now, lookup, silences, quietCfg); err != nil {
					return fmt.Errorf("rule %s: %w", rule.ID, err)
				}
			}
			if err := changes.resolveTerminalRemaining(tx, activeSnap, ruleByID, reconciled, startHead, now, lookup); err != nil {
				return err
			}
			fullRules := rules
			if !live {
				fullRules = e.Rules
			}
			changes.planBaselines(rules, results, fullRules, live, baselines, baselineHead, now)
			if err := changes.apply(tx); err != nil {
				return err
			}
			if e.Store != nil {
				var err error
				dispatchNotices, err = e.applyEscalationsDeferred(ctx, tx, rules, now)
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if stale {
			continue
		}
		if dispatchNotices != nil {
			dispatchNotices()
		}
		return results, nil
	}
}

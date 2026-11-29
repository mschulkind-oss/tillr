package watch

import (
	"context"
	"database/sql"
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
	baselines map[string]ruleBaseline
	active    activeSnapshot
}

func (v *sourceStateView) firstLoadedSeq(ruleID string, cursor SourceCursor) int64 {
	if v == nil || !v.hasEpoch || v.epoch != cursor.Epoch {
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

// readSourceEpoch answers the epoch recorded for sourceID, if any.
func readSourceEpoch(q StateQuerier, sourceID string) (int64, bool, error) {
	var epoch int64
	err := q.QueryRow(`SELECT epoch FROM source_cursors WHERE source_id = ?`, sourceID).Scan(&epoch)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return epoch, true, nil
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
	if snap.view.epoch, snap.view.hasEpoch, err = readSourceEpoch(rd, e.sourceID()); err != nil {
		return snap, err
	}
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
		if err := requireRoot(e.Root, rules); err != nil {
			return nil, err
		}
		git, ancestors, err := e.readSourceGit(ctx, rules, e.sourceGitCache())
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
		stale := false
		err = e.State.WriteState(ctx, func(tx StateWriter) error {
			token, err := readStateToken(tx, sourceID)
			if err != nil {
				return err
			}
			if token != snap.token {
				stale = true
				return nil
			}
			baselines := snap.view.baselines
			var changes episodeChanges
			if hasCursor {
				if snap.view.hasEpoch && snap.view.epoch != passEpoch {
					// A new source epoch restarts sequence numbering, so
					// every rule's baseline restarts with it.
					baselines = map[string]ruleBaseline{}
					changes = append(changes, func(tx StateWriter) error {
						_, err := tx.Exec(`DELETE FROM watch_rule_baselines`)
						return err
					})
				}
				changes = append(changes, func(tx StateWriter) error {
					_, err := tx.Exec(`INSERT INTO source_cursors (source_id, epoch, seq, updated_at) VALUES (?, ?, ?, ?)
 ON CONFLICT(source_id) DO UPDATE SET epoch = excluded.epoch, seq = excluded.seq, updated_at = excluded.updated_at
 WHERE epoch != excluded.epoch OR seq != excluded.seq`,
						sourceID, passEpoch, startHead, now.UnixMilli())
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
			changes.liftSilences(silences.liftedNow, now)
			for i, subjects := range derived {
				rule := rules[i]
				if subjects == nil {
					if !snap.disabledOverrides[rule.ID] {
						continue
					}
					// A disabled override no longer fires for any subject.
					subjects = make(map[string]*condition)
				}
				reconciled[rule.ID] = true
				loadedSeq := effectiveLoadedSeq(rule, baselines, startHead)
				if err := changes.reconcile(tx, rule, subjects, activeSnap.forRule(rule.ID), startHead, startHead, loadedSeq, now, lookup, silences); err != nil {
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
			changes.planBaselines(rules, results, fullRules, live, baselines, startHead, now)
			return changes.apply(tx)
		})
		if err != nil {
			return nil, err
		}
		if stale {
			continue
		}
		return results, nil
	}
}

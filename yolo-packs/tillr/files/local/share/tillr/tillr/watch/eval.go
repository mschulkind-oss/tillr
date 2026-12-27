package watch

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	openedKind   = "watch.alert.opened"
	resolvedKind = "watch.alert.resolved"
)

func init() {
	if err := store.RegisterDDL("watch", schema); err != nil {
		panic(err)
	}
	for _, col := range []struct{ name, decl string }{
		{"tracking_item_id", "TEXT"},
		{"tracked_lag_pair", "TEXT"},
		{"acked_seq", "INTEGER"},
		{"acked_fingerprint", "TEXT"},
		{"acked_lag_pair", "TEXT"},
		{"variables_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"settlement_state", "TEXT NOT NULL DEFAULT 'uninvestigated'"},
		{"investigated_by", "TEXT"},
		{"investigated_at", "INTEGER"},
		{"investigation_cause", "TEXT"},
		{"investigation_evidence", "TEXT"},
		{"outcome", "TEXT"},
		{"item_link_kind", "TEXT"},
		{"settled_by", "TEXT"},
		{"settled_at", "INTEGER"},
		{"settled_seq", "INTEGER"},
		{"settled_fingerprint", "TEXT"},
		{"settled_lag_pair", "TEXT"},
		{"settled_repo", "TEXT"},
		{"settled_commit", "TEXT"},
		{"settled_ref", "TEXT"},
		{"settled_reason", "TEXT"},
		{"reopen_count_for_item", "INTEGER NOT NULL DEFAULT 0"},
		{"silence_id", "TEXT"},
		{"escalated_to", "TEXT"},
		{"last_reminded_at", "INTEGER"},
		{"unsettled_at", "INTEGER"},
		{"triage_state", "TEXT NOT NULL DEFAULT 'untriaged'"},
		{"triage_outcome", "TEXT"},
		{"triage_outcome_kind", "TEXT"},
		{"triage_run_id", "TEXT"},
		{"triage_finding", "TEXT"},
		{"triage_action_needed", "TEXT"},
		{"triage_question", "TEXT"},
		{"triage_options_json", "TEXT"},
		{"triaged_at", "INTEGER"},
		{"occurrence_count", "INTEGER NOT NULL DEFAULT 1"},
		{"quiet_wake_cause", "TEXT"},
		{"escalation_rung", "INTEGER NOT NULL DEFAULT 0"},
		{"escalation_reason", "TEXT"},
	} {
		if err := store.RegisterColumn("watch", "alert_episodes", col.name, col.decl); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterPostColumnDDL("watch-alert-active-indexes", alertEpisodesUnsettledIndexDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("watch", "foreground_delivery", "last_reminder_batch_at", "INTEGER"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumn("watch", "watch_rule_baselines", "eval_definition_hash", "TEXT"); err != nil {
		panic(err)
	}
	if err := store.RegisterColumnBackfill("watch", "alert_episodes", "settlement_state",
		`UPDATE alert_episodes SET settlement_state = 'settled' WHERE state = 'resolved'`); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill("watch", "alert_item_links", backfillAlertItemLinks); err != nil {
		panic(err)
	}
	for _, kind := range watchEventKinds {
		if err := event.Register(kind, "watch"); err != nil {
			panic(err)
		}
	}
}

// alertEpisodesDDL is the episode table both state backends create: the tillr
// store through RegisterDDL and the standalone --state file (state_sqlite.go).
const alertEpisodesDDL = `
CREATE TABLE IF NOT EXISTS alert_episodes (
 alert_id TEXT PRIMARY KEY,
 rule_id TEXT NOT NULL,
 subject_key TEXT NOT NULL,
 episode_num INTEGER NOT NULL,
 state TEXT NOT NULL CHECK (state IN ('open', 'acknowledged', 'silenced', 'resolved')),
 severity TEXT NOT NULL,
 condition_fingerprint TEXT NOT NULL,
 opened_seq INTEGER NOT NULL,
 opened_at INTEGER NOT NULL,
 unsettled_at INTEGER,
 last_observed_seq INTEGER NOT NULL,
 last_observed_at INTEGER NOT NULL,
 observation_count INTEGER NOT NULL DEFAULT 1,
 occurrence_count INTEGER NOT NULL DEFAULT 1,
 quiet_wake_cause TEXT,
 acked_by TEXT,
 acked_note TEXT,
 acked_at INTEGER,
 acked_seq INTEGER,
 acked_fingerprint TEXT,
 acked_lag_pair TEXT,
 silence_until_ms INTEGER,
 silence_on_fingerprint TEXT,
 active_triage_run_id TEXT,
 tracking_item_id TEXT,
 tracked_lag_pair TEXT,
 resolved_seq INTEGER,
 resolved_at INTEGER,
 resolved_reason TEXT,
 bundle_json TEXT NOT NULL,
 variables_json TEXT NOT NULL DEFAULT '{}',
 settlement_state TEXT NOT NULL DEFAULT 'uninvestigated',
 investigated_by TEXT,
 investigated_at INTEGER,
 investigation_cause TEXT,
 investigation_evidence TEXT,
 outcome TEXT,
 item_link_kind TEXT,
 settled_by TEXT,
 settled_at INTEGER,
 settled_seq INTEGER,
 settled_fingerprint TEXT,
 settled_lag_pair TEXT,
 settled_repo TEXT,
 settled_commit TEXT,
 settled_ref TEXT,
 settled_reason TEXT,
 reopen_count_for_item INTEGER NOT NULL DEFAULT 0,
 silence_id TEXT,
 escalated_to TEXT,
 last_reminded_at INTEGER,
 triage_state TEXT NOT NULL DEFAULT 'untriaged',
 triage_outcome TEXT,
 triage_outcome_kind TEXT,
 triage_run_id TEXT,
 triage_finding TEXT,
 triage_action_needed TEXT,
 triage_question TEXT,
 triage_options_json TEXT,
 triaged_at INTEGER,
 escalation_rung INTEGER NOT NULL DEFAULT 0,
 escalation_reason TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS alert_episodes_one_active
    ON alert_episodes(rule_id, subject_key) WHERE state != 'resolved';
CREATE INDEX IF NOT EXISTS alert_episodes_history ON alert_episodes(rule_id,subject_key,episode_num);
CREATE INDEX IF NOT EXISTS alert_episodes_active_status
    ON alert_episodes(opened_seq, alert_id) WHERE state != 'resolved';
`

const alertEpisodesUnsettledIndexDDL = `
CREATE INDEX IF NOT EXISTS alert_episodes_unsettled
    ON alert_episodes(unsettled_at, opened_at, alert_id)
    WHERE state != 'resolved' AND settlement_state != 'settled';
`

const foregroundDeliveryDDL = `CREATE TABLE IF NOT EXISTS foreground_delivery (
 owner_handle TEXT PRIMARY KEY,
 seen_seq INTEGER NOT NULL DEFAULT 0,
 shown_seq INTEGER NOT NULL DEFAULT 0,
 waiting_since INTEGER,
 last_wait_at INTEGER,
 last_reminder_batch_at INTEGER
);
`

const schema = alertEpisodesDDL + foregroundDeliveryDDL + watchSilencesDDL + ruleOverridesDDL + ruleBaselinesDDL + alertItemLinksDDL + alertEscalationsDDL + watchConsumersDDL

// Evaluator derives rule conditions from a single store snapshot per pass.
// Only the watch episode transitions and their corresponding events are written.
type Evaluator struct {
	Store *store.Store
	// State is a standalone watch state (a --state file). With Store nil,
	// episodes, cursors and notices persist there and observations come from
	// Source.
	State  WatchState
	Source ObservationSource
	// SourceID keys Source's cursor in a standalone State; empty means
	// DefaultSourceID.
	SourceID string
	Rules    []Rule // validated file rules
	// Root is the repository whose Git refs projections read. It must be explicit.
	Root  string
	Clock func() time.Time

	// FixStallAfter and UnqueuedGrace override the item-linked quiet-period
	// thresholds when positive (defaulting to 2h and 10m).
	FixStallAfter time.Duration
	UnqueuedGrace time.Duration

	// OwnerAttached reports whether an owner handle (such as "operator-session"
	// or "whale") is currently attached. When nil, attachment is checked from flock/delivery state.
	OwnerAttached func(owner string) bool
	// OwnerNotifier dispatches Rung 3 owner notifications after commit. When nil,
	// Store-backed evaluators use notify.DispatchOwnerEscalation.
	OwnerNotifier func(ctx context.Context, n notify.OwnerEscalationNotice) error

	// Test seams for concurrent commits before and during planning, and for
	// observing event queries and Git subprocesses without timing.
	afterGit, afterPlan func()
	onEventQuery        func(kind string, sinceSeq int64, rows int)
	onGitExec           func(args []string)

	cache *evalCache
	mem   *memoryState
	// view is the standalone state snapshot a source derivation reads
	// baselines and active composite subjects from.
	view *sourceStateView
}

// watchState answers where this evaluator keeps episodes, cursors and
// notices: the standalone State when set, else the tillr store, else nil for
// the in-memory state of a source-only evaluator.
func (e Evaluator) watchState() WatchState {
	if e.State != nil {
		return e.State
	}
	if e.Store != nil {
		return StoreState{Store: e.Store}
	}
	return nil
}

func (e Evaluator) storeSource() *TillrStoreSource {
	return &TillrStoreSource{Store: e.Store, Clock: e.Clock}
}

func (e Evaluator) gitCheckIO() func(string) error {
	if e.Store != nil {
		return e.storeSource().checkIO
	}
	if ts, ok := e.Source.(*TillrStoreSource); ok && ts != nil {
		return ts.checkIO
	}
	return nil
}

func (e Evaluator) now() time.Time {
	if e.Clock != nil {
		return e.Clock()
	}
	return time.Now()
}

// RuleResult describes an evaluated rule and any runtime unreadability.
type RuleResult struct {
	ID, GroupBy             string
	Disabled                bool
	Skipped                 int
	Unsupported, Unreadable string
	OutOfScope              string
}

func (r RuleResult) Diagnostic() string {
	switch {
	case r.Unsupported != "":
		return r.Unsupported
	case r.Unreadable != "":
		return r.Unreadable
	case r.OutOfScope != "":
		return "the store's charter is " + r.OutOfScope
	default:
		return ""
	}
}

func skippedCounts(results []RuleResult) map[string]int {
	counts := map[string]int{}
	for _, r := range results {
		if !r.Disabled && r.Diagnostic() == "" {
			counts[r.ID] = r.Skipped
		}
	}
	return counts
}

// Skipped returns the legacy command-facing counts without writing. Use
// RuleResults for the extended patterns, projections and diagnostics.
func (e Evaluator) Skipped(ctx context.Context) (map[string]int, error) {
	e.Rules = commandRules(e.Rules)
	results, err := e.RuleResults(ctx)
	return skippedCounts(results), err
}

// Evaluate reconciles episodes for rules supported by the legacy command.
// Use EvaluateRules to opt into the extended evaluator.
func (e *Evaluator) Evaluate(ctx context.Context) (map[string]int, error) {
	results, err := e.evaluateRules(ctx, false)
	return skippedCounts(results), err
}

func commandRules(rules []Rule) []Rule {
	var eligible []Rule
	for _, r := range rules {
		if r.Enabled && r.UnevaluatedReason() == "" {
			eligible = append(eligible, r)
		}
	}
	return eligible
}

// RuleResults derives conditions without changing episodes.
func (e Evaluator) RuleResults(ctx context.Context) ([]RuleResult, error) {
	if e.State != nil {
		return e.stateRuleResults(ctx, e.Rules)
	}
	if e.Store == nil {
		if e.Source == nil {
			return nil, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		now := e.now()
		var cache gitCache
		for {
			git, ancestors, err := e.readSourceGit(ctx, e.Rules, &cache)
			if err != nil {
				return nil, err
			}
			results, _, _, _, _, err := e.deriveSourceRules(ctx, e.Source, e.Rules, git, ancestors, now)
			if errors.Is(err, errNewGitFact) {
				continue
			}
			return results, err
		}
	}
	var results []RuleResult
	var charterName string
	if e.Store != nil {
		_ = e.Store.ReadTx(ctx, func(rd *store.Reader) error {
			charterName = charterNameForReader(rd)
			return nil
		})
	}
	err := e.readEvaluation(ctx, e.Rules, charterName, func(_ *store.Reader, rows []RuleResult) error {
		results = rows
		return nil
	})
	return results, err
}

// readEvaluation reads Git before the store snapshot. The caller provides one
// fixed set of rules for both reads and may inspect other rows in that snapshot.
func (e Evaluator) readEvaluation(ctx context.Context, rules []Rule, charterName string, visit func(*store.Reader, []RuleResult) error) error {
	now := e.now()
	gitRules := rulesInCharterScope(rules, charterName)
	needFixers := needsFixerCandidates(gitRules)
	var cache gitCache
	for {
		var fixerSHAs []string
		if needFixers {
			if err := e.Store.ReadTx(ctx, func(rd *store.Reader) error {
				var err error
				fixerSHAs, err = readFixerCandidateSHAs(rd)
				return err
			}); err != nil {
				return err
			}
		}
		git, err := readGit(ctx, e.Root, gitRules, &cache, e.gitCheckIO(), e.onGitExec)
		if err != nil {
			return err
		}
		if err := filterCheckMarksToLandings(ctx, e.Store, git); err != nil {
			return err
		}
		ancestors, err := readFixerAncestors(ctx, e.Root, gitRules, git, &cache, fixerSHAs, e.gitCheckIO(), e.onGitExec)
		if err != nil {
			return err
		}
		err = e.Store.ReadTx(ctx, func(rd *store.Reader) error {
			head, err := rd.EventHeadSeq()
			if err != nil {
				return err
			}
			baselines, err := readRuleBaselines(rd)
			if err != nil {
				return err
			}
			results, _, err := e.deriveRules(rd, rules, git, ancestors, now, nil, baselines, head, nil)
			if err != nil {
				return err
			}
			return visit(rd, results)
		})
		if errors.Is(err, errNewGitFact) {
			continue
		}
		return err
	}
}

// CheckRules validates effective rules before wait records any delivery state.
// The actual evaluation checks again against the rules of that pass.
func (e Evaluator) CheckRules(ctx context.Context) error {
	if e.State != nil {
		var charterName string
		if e.Store != nil {
			_ = e.Store.ReadTx(ctx, func(rd *store.Reader) error {
				charterName = charterNameForReader(rd)
				return nil
			})
		}
		return e.State.ReadState(ctx, func(rd StateReader) error {
			rules, _, err := readEffectiveRules(rd, e.Rules)
			if err == nil {
				err = requireRoot(e.Root, rulesInCharterScope(rules, charterName))
			}
			return err
		})
	}
	if e.Store == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return requireRoot(e.Root, e.Rules)
	}
	return e.Store.ReadTx(ctx, func(rd *store.Reader) error {
		_, _, err := e.effective(rd)
		return err
	})
}

func (e Evaluator) effective(rd StateQuerier) ([]Rule, map[string]bool, error) {
	rules, disabledOverrides, err := readEffectiveRules(rd, e.Rules)
	if err == nil {
		err = requireRoot(e.Root, rulesInCharterScope(rules, charterNameForReader(rd)))
	}
	return rules, disabledOverrides, err
}

type fixerAncestorKey struct {
	shortSHA string
	greenOID string
}

type fixerAncestorFacts map[fixerAncestorKey]projectionFact[bool]

func needsFixerCandidates(rules []Rule) bool {
	for _, r := range rules {
		if !r.Enabled || r.evaluatorReason() != "" {
			continue
		}
		if len(r.greenProofRefs()) > 0 {
			return true
		}
	}
	return false
}

func readFixerAncestors(ctx context.Context, root string, rules []Rule, git gitSnapshot, cache *gitCache, shortSHAs []string, checkIO func(string) error, onExec func([]string)) (fixerAncestorFacts, error) {
	if len(shortSHAs) == 0 {
		return nil, nil
	}
	trunkRef := (settings.Settings{}).TrunkRef()
	if cfg, cfgErr := settings.Read(root); cfgErr == nil {
		trunkRef = cfg.TrunkRef()
	}
	out := fixerAncestorFacts{}
	for _, r := range rules {
		if !r.Enabled || r.evaluatorReason() != "" {
			continue
		}
		for _, ref := range r.greenProofRefs() {
			pf, ok := git.greenProofs[ref]
			if !ok || pf.err != nil || !pf.value.recorded || len(pf.value.passed) == 0 {
				continue
			}
			greenOID := pf.value.oid
			for _, shortSHA := range shortSHAs {
				key := fixerAncestorKey{shortSHA: shortSHA, greenOID: greenOID}
				if _, done := out[key]; done {
					continue
				}
				anc, err := cache.fixerAncestorOfGreen(ctx, root, trunkRef, shortSHA, greenOID, checkIO, onExec)
				if err != nil {
					out[key] = projectionFact[bool]{err: unreadableProjection{"green_proof", err}}
				} else {
					out[key] = projectionFact[bool]{value: anc}
				}
			}
		}
	}
	return out, ctx.Err()
}

func (e Evaluator) readSourceGit(ctx context.Context, rules []Rule, cache *gitCache) (gitSnapshot, fixerAncestorFacts, error) {
	var fixerSHAs []string
	if ts, ok := e.Source.(*TillrStoreSource); ok && ts != nil && ts.Store != nil && needsFixerCandidates(rules) {
		if err := ts.Store.ReadTx(ctx, func(rd *store.Reader) error {
			var err error
			fixerSHAs, err = readFixerCandidateSHAs(rd)
			return err
		}); err != nil {
			return gitSnapshot{}, nil, err
		}
	}
	git, err := readGit(ctx, e.Root, rules, cache, e.gitCheckIO(), e.onGitExec)
	if err != nil {
		return gitSnapshot{}, nil, err
	}
	if ts, ok := e.Source.(*TillrStoreSource); ok && ts != nil {
		if err := filterCheckMarksToLandings(ctx, ts.Store, git); err != nil {
			return gitSnapshot{}, nil, err
		}
	}
	ancestors, err := readFixerAncestors(ctx, e.Root, rules, git, cache, fixerSHAs, e.gitCheckIO(), e.onGitExec)
	if err != nil {
		return gitSnapshot{}, nil, err
	}
	return git, ancestors, nil
}

var errNewGitFact = errors.New("effective rules need another Git fact")

// EvaluateRules uses live overrides and leaves episodes with unreadable projections untouched.
func (e *Evaluator) EvaluateRules(ctx context.Context) ([]RuleResult, error) {
	return e.evaluateRules(ctx, true)
}

func (e *Evaluator) evaluateRules(ctx context.Context, live bool) ([]RuleResult, error) {
	if e.State != nil {
		return e.evaluateStateRules(ctx, live)
	}
	if e.Store == nil {
		if e.Source == nil {
			return nil, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		rules := e.Rules
		if !live {
			rules = commandRules(e.Rules)
		}
		if err := requireRoot(e.Root, rules); err != nil {
			return nil, err
		}
		if e.mem == nil {
			e.mem = newMemoryState()
		}
		for {
			now := e.now()
			git, ancestors, err := e.readSourceGit(ctx, rules, &e.mem.git)
			if err != nil {
				return nil, err
			}
			if e.afterGit != nil {
				e.afterGit()
			}
			results, derived, startHead, passEpoch, hasCursor, err := e.deriveSourceRules(ctx, e.Source, rules, git, ancestors, now)
			if errors.Is(err, errNewGitFact) {
				continue
			}
			if err != nil {
				return nil, err
			}
			lookup := newSourceItemTerminal(ctx, e.Source)
			foldDerivedCauses(rules, derived, lookup)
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
			var replay bool
			if cs, ok := e.Source.(CursorSource); ok {
				replay = cs.PassCursor().ReplayEpoch
			}
			baselines, rotated := e.mem.prepareEpoch(hasCursor, passEpoch, replay)
			baselineHead := startHead
			if rotated {
				baselineHead = 0
			}
			silences, err := e.mem.evaluateSilences(rules, derived, startHead, now, lookup)
			if err != nil {
				return nil, err
			}
			for i, subjects := range derived {
				rule := rules[i]
				defChanged := ruleDefinitionChanged(rule, baselines)
				if subjects == nil {
					if !(defChanged && results[i].Diagnostic() != "") {
						continue
					}
					subjects = make(map[string]*condition)
				}
				reconciled[rule.ID] = true
				loadedSeq := effectiveLoadedSeq(rule, baselines, baselineHead)
				if err := e.mem.reconcileRule(rule, subjects, startHead, loadedSeq, defChanged, now, lookup, silences); err != nil {
					return nil, fmt.Errorf("rule %s: %w", rule.ID, err)
				}
			}
			if err := e.mem.resolveTerminalRemaining(ruleByID, reconciled, startHead, now, lookup); err != nil {
				return nil, err
			}
			fullRules := rules
			if !live {
				fullRules = e.Rules
			}
			e.mem.updateBaselines(rules, results, fullRules, live, baselineHead, now)
			return results, nil
		}
	}
	if e.cache == nil || e.cache.sourceKey != e.Store {
		e.cache = newEvalCache(e.Store)
	}
	readRules := e.effective
	if !live {
		eligible := commandRules(e.Rules)
		// The legacy event-only API evaluates the caller's fixed rules.
		readRules = func(StateQuerier) ([]Rule, map[string]bool, error) { return eligible, nil, nil }
	}
	const (
		initialStalePlanDelay = 50 * time.Millisecond
		maxStalePlanBackoff   = 500 * time.Millisecond
		maxStalePlanDelay     = 5 * time.Second
		stalePlanCooldownMult = 9
	)
	stalePlanDelay := initialStalePlanDelay
	for {
		attemptStart := time.Now()
		now := e.now()
		var startHead int64
		var rules []Rule
		var fixerSHAs []string
		var charterName string
		if err := e.Store.ReadTx(ctx, func(rawRd *store.Reader) error {
			rd := withSchemaCache(rawRd, e.cache)
			var err error
			startHead, err = rawRd.EventHeadSeq()
			if err == nil {
				rules, _, err = readRules(rd)
			}
			if err == nil {
				charterName = charterNameForReaderWith(rawRd, e.cache)
			}
			if err == nil && needsFixerCandidates(rulesInCharterScope(rules, charterName)) {
				fixerSHAs, err = readFixerCandidateSHAs(rawRd)
			}
			return err
		}); err != nil {
			return nil, err
		}
		gitRules := rulesInCharterScope(rules, charterName)
		git, err := readGit(ctx, e.Root, gitRules, &e.cache.git, e.gitCheckIO(), e.onGitExec)
		if err != nil {
			return nil, err
		}
		if err := filterCheckMarksToLandings(ctx, e.Store, git); err != nil {
			return nil, err
		}
		ancestors, err := readFixerAncestors(ctx, e.Root, gitRules, git, &e.cache.git, fixerSHAs, e.gitCheckIO(), e.onGitExec)
		if err != nil {
			return nil, err
		}
		if e.afterGit != nil {
			e.afterGit()
		}
		var results []RuleResult
		var ownerNotices []notify.OwnerEscalationNotice
		err = e.Store.ApplyPlan(ctx, func(rawRd *store.Reader) (func(*store.Tx) error, error) {
			rd := withSchemaCache(rawRd, e.cache)
			rules, disabledOverrides, err := readRules(rd)
			if err != nil {
				return nil, err
			}
			if !git.covers(rulesInCharterScope(rules, charterNameForReaderWith(rawRd, e.cache))) {
				return nil, errNewGitFact
			}
			baselines, err := readRuleBaselines(rd)
			if err != nil {
				return nil, err
			}
			activeSnap, err := loadActiveEpisodes(rd, e.cache)
			if err != nil {
				return nil, err
			}
			silences, err := loadSilenceEvalState(rd)
			if err != nil {
				return nil, err
			}
			var derived []map[string]*condition
			results, derived, err = e.deriveRules(rawRd, rules, git, ancestors, now, e.cache, baselines, startHead, &activeSnap)
			if err != nil {
				return nil, err
			}
			var lookup itemTerminalChecker
			if candidateIDs := candidateItemTerminalIDs(derived, rules, activeSnap, silences.active); len(candidateIDs) > 0 {
				lookup, err = newStoreItemTerminal(rawRd, e.cache, candidateIDs)
				if err != nil {
					return nil, err
				}
			}
			foldDerivedCauses(rules, derived, lookup)
			silences.evaluateAutoLift(rules, derived, activeSnap.forRule, startHead, now, lookup)
			snapHead, err := rawRd.EventHeadSeq()
			if err != nil {
				return nil, err
			}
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
			var changes episodeChanges
			changes.liftSilences(silences.liftedNow, now)
			for i, subjects := range derived {
				rule := rules[i]
				defChanged := ruleDefinitionChangedWith(rule, baselines, e.cache.definitionHash)
				if subjects == nil {
					if !disabledOverrides[rule.ID] && !(defChanged && results[i].Diagnostic() != "") {
						continue
					}
					// A disabled override or newly out-of-scope rule no longer fires for any subject.
					subjects = make(map[string]*condition)
				}
				reconciled[rule.ID] = true
				loadedSeq := effectiveLoadedSeqWith(rule, baselines, startHead, e.cache.definitionHash)
				qCfg := e.quietConfig()
				if err := changes.reconcile(rd, rule, subjects, activeSnap.forRule(rule.ID), startHead, snapHead, loadedSeq, defChanged, now, lookup, silences, &qCfg); err != nil {
					return nil, fmt.Errorf("rule %s: %w", rule.ID, err)
				}
			}
			if err := changes.resolveTerminalRemaining(rd, activeSnap, ruleByID, reconciled, snapHead, now, lookup); err != nil {
				return nil, err
			}
			if err := changes.autoSettleInvestigated(rd, rawRd, now); err != nil {
				return nil, err
			}
			fullRules := rules
			if !live {
				fullRules = e.Rules
			}
			changes.planBaselinesWith(rules, results, fullRules, live, baselines, startHead, now, e.cache.definitionHash)
			escTransitions, err := e.planEscalations(rd, rules, now)
			if err != nil {
				return nil, err
			}
			if len(changes) == 0 && len(escTransitions) == 0 {
				return nil, nil
			}
			if e.afterPlan != nil {
				e.afterPlan()
			}
			return func(tx *store.Tx) error {
				w := storeWriter(tx)
				if err := changes.apply(w); err != nil {
					return err
				}
				var err error
				ownerNotices, err = e.applyEscalationsTx(w, rules, now)
				return err
			}, nil
		})
		if errors.Is(err, errNewGitFact) {
			// No mutation was made. Re-derive from current facts, not from the
			// invalidated snapshot. SQLite lock errors are not retried here.
			continue
		}
		if errors.Is(err, store.ErrStalePlan) {
			// Another writer committed during planning. Back off proportional
			// to the attempt duration (up to maxStalePlanDelay) so continuous
			// store writes cannot pin EvaluateRules in a tight CPU loop.
			delay := stalePlanDelay
			if scaled := max(0, time.Since(attemptStart)) * stalePlanCooldownMult; scaled > delay {
				delay = min(scaled, maxStalePlanDelay)
			}
			stalePlanDelay = min(stalePlanDelay*2, maxStalePlanBackoff)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(ownerNotices) > 0 {
			_ = e.dispatchOwnerNotices(ctx, ownerNotices)
		}
		return results, nil
	}
}

func (e Evaluator) deriveRules(rd *store.Reader, rules []Rule, git gitSnapshot, ancestors fixerAncestorFacts, now time.Time, cache *evalCache, baselines map[string]ruleBaseline, defaultHead int64, activeSnap *activeSnapshot) ([]RuleResult, []map[string]*condition, error) {
	ts := e.storeSource()
	if cache != nil {
		if err := ts.syncKinds(rd, cache, rules, now, baselines, defaultHead, e.onEventQuery); err != nil {
			return nil, nil, err
		}
	}
	maxLookback := maxRuleLookbackWindow(rules)
	neededSeedSeqs := map[int64]bool{}
	facts := ts.readFacts(rd)
	activeSubjects := func(ruleID string, n int) (map[string][]string, []string, error) {
		if activeSnap != nil && activeSnap.loaded {
			return activeSnap.compositeSubjects(ruleID, n), activeSnap.sortedCompositeKeys(ruleID, n), nil
		}
		return ts.activeCompositeSubjects(rd, ruleID, n)
	}
	results := make([]RuleResult, len(rules))
	derived := make([]map[string]*condition, len(rules))
	for i, r := range rules {
		result := &results[i]
		groupBy := r.When.GroupBy
		if len(r.When.GroupByList) >= 2 {
			groupBy = strings.Join(r.When.GroupByList, ", ")
		} else if len(r.When.GroupByAny) >= 2 {
			groupBy = strings.Join(r.When.GroupByAny, " | ")
		} else if len(r.When.GroupByAny) == 1 && groupBy == "" {
			groupBy = r.When.GroupByAny[0]
		}
		*result = RuleResult{ID: r.ID, GroupBy: groupBy, Disabled: !r.Enabled, Unsupported: r.evaluatorReason()}
		if result.Disabled || result.Unsupported != "" {
			continue
		}
		if r.Scope != "" && r.Scope != "*" && !isTillrScope(r.Scope) {
			result.Unsupported = fmt.Sprintf("unsupported scope %q", r.Scope)
			continue
		}
		rf, outOfScope, err := facts.forRule(r, git, ancestors)
		if err != nil {
			if errors.Is(err, errNewGitFact) {
				return nil, nil, err
			}
			result.Unreadable = err.Error()
			continue
		}
		if outOfScope != "" {
			result.OutOfScope = outOfScope
			continue
		}
		if r.When.Pattern == LagBehind {
			lag, err := deriveLag(r, git, now)
			if err != nil {
				result.Unreadable = err.Error()
				continue
			}
			if r.When.ReopenWhen != nil {
				firstLoadedSeq := effectiveFirstLoadedSeq(r, baselines, defaultHead)
				reopenEv, err := deriveLagReopenEvent(rd, ts, r, now, rf, cache, firstLoadedSeq)
				if errors.Is(err, errNewGitFact) {
					return nil, nil, err
				}
				var unreadable unreadableProjection
				if errors.As(err, &unreadable) {
					result.Unreadable = unreadable.Error()
					continue
				}
				if err != nil {
					return nil, nil, fmt.Errorf("rule %s: %w", r.ID, err)
				}
				if lag.fires(r.When) {
					lag.lag.reopenEvent = reopenEv
				}
			}
			derived[i] = map[string]*condition{"global": lag}
			continue
		}
		if r.isProjectionPredicateMatch() {
			subjects, err := deriveProjectionMatch(r, rf, now)
			if errors.Is(err, errNewGitFact) {
				return nil, nil, err
			}
			var unreadable unreadableProjection
			if errors.As(err, &unreadable) {
				result.Unreadable = unreadable.Error()
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("rule %s: %w", r.ID, err)
			}
			derived[i] = subjects
			continue
		}
		firstLoadedSeq := effectiveFirstLoadedSeq(r, baselines, defaultHead)
		var subjects map[string]*condition
		var n int
		if cache != nil {
			winLo := boundedWindowStartMillis(r.When, now, maxLookback)
			activeSeeds, seedErr := ts.loadActiveSeedEvents(rd, r, activeSnap, cache, firstLoadedSeq, winLo, neededSeedSeqs)
			if seedErr != nil {
				return nil, nil, fmt.Errorf("rule %s: %w", r.ID, seedErr)
			}
			subjects, n, err = deriveCached(r, now, rf, cache, firstLoadedSeq, activeSubjects, maxLookback, activeSeeds)
		} else {
			subjects, n, err = ts.deriveRule(rd, r, now, rf, firstLoadedSeq)
		}
		if errors.Is(err, errNewGitFact) {
			return nil, nil, err
		}
		var unreadable unreadableProjection
		if errors.As(err, &unreadable) {
			result.Unreadable = unreadable.Error()
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("rule %s: %w", r.ID, err)
		}
		result.Skipped, derived[i] = n, subjects
	}
	if cache != nil {
		for seq := range cache.activeSeedEvents {
			if !neededSeedSeqs[seq] {
				delete(cache.activeSeedEvents, seq)
			}
		}
	}
	return results, derived, nil
}

func (e Evaluator) deriveSourceRules(ctx context.Context, src ObservationSource, rules []Rule, git gitSnapshot, ancestors fixerAncestorFacts, now time.Time) ([]RuleResult, []map[string]*condition, int64, int64, bool, error) {
	if cs, ok := src.(CursorSource); ok {
		var restored SourceCursor
		has := e.view != nil && e.view.hasEpoch
		if has {
			restored = e.view.cursor
		}
		cs.BeginPass(restored, has, now)
	}
	firstLoaded := e.mem.resolveFirstLoadedSeq
	var resolveBaseline func(string, SourceCursor) int64
	var activeSubjects activeCompositeFunc
	if e.mem != nil {
		resolveBaseline = e.mem.resolveFirstLoadedSeq
		activeSubjects = e.mem.activeCompositeSubjects
	}
	if e.view != nil {
		firstLoaded = e.view.firstLoadedSeq
		resolveBaseline = e.view.firstLoadedSeq
		activeSubjects = e.view.activeSubjects
	}
	results := make([]RuleResult, len(rules))
	derived := make([]map[string]*condition, len(rules))
	var (
		maxHead     int64
		passEpoch   int64
		hasCursor   bool
		hasProjOnly bool
	)
	for i, r := range rules {
		result := &results[i]
		groupBy := r.When.GroupBy
		if len(r.When.GroupByList) >= 2 {
			groupBy = strings.Join(r.When.GroupByList, ", ")
		} else if len(r.When.GroupByAny) >= 2 {
			groupBy = strings.Join(r.When.GroupByAny, " | ")
		} else if len(r.When.GroupByAny) == 1 && groupBy == "" {
			groupBy = r.When.GroupByAny[0]
		}
		*result = RuleResult{ID: r.ID, GroupBy: groupBy, Disabled: !r.Enabled, Unsupported: r.evaluatorReason()}
		if result.Disabled || result.Unsupported != "" {
			continue
		}
		rf, outOfScope, unsupported, err := prepareSourceRule(ctx, src, r, git, ancestors)
		if err != nil {
			if errors.Is(err, errNewGitFact) {
				return nil, nil, 0, 0, false, err
			}
			result.Unreadable = err.Error()
			continue
		}
		if unsupported != "" {
			result.Unsupported = unsupported
			continue
		}
		if outOfScope != "" {
			result.OutOfScope = outOfScope
			continue
		}
		if r.When.Pattern == LagBehind {
			lag, err := deriveLag(r, git, now)
			if err != nil {
				result.Unreadable = err.Error()
				continue
			}
			if r.When.ReopenWhen != nil {
				reopenEv, cursor, err := deriveSourceLagReopenEvent(ctx, src, r, now, rf, resolveBaseline)
				if errors.Is(err, errNewGitFact) {
					return nil, nil, 0, 0, false, err
				}
				var unreadable unreadableProjection
				if errors.As(err, &unreadable) {
					result.Unreadable = unreadable.Error()
					continue
				}
				if err != nil {
					return nil, nil, 0, 0, false, fmt.Errorf("rule %s: %w", r.ID, err)
				}
				if !hasCursor {
					hasCursor = true
					passEpoch = cursor.Epoch
				}
				if cursor.Seq > maxHead {
					maxHead = cursor.Seq
				}
				if lag.fires(r.When) {
					lag.lag.reopenEvent = reopenEv
				}
			}
			derived[i] = map[string]*condition{"global": lag}
			continue
		}
		if r.isProjectionPredicateMatch() {
			hasProjOnly = true
			subjects, err := deriveProjectionMatch(r, rf, now)
			if errors.Is(err, errNewGitFact) {
				return nil, nil, 0, 0, false, err
			}
			var unreadable unreadableProjection
			if errors.As(err, &unreadable) {
				result.Unreadable = unreadable.Error()
				continue
			}
			if err != nil {
				return nil, nil, 0, 0, false, fmt.Errorf("rule %s: %w", r.ID, err)
			}
			derived[i] = subjects
			continue
		}
		subjects, n, cursor, err := deriveFromSource(ctx, src, r, now, rf, firstLoaded, activeSubjects)
		if errors.Is(err, errNewGitFact) {
			return nil, nil, 0, 0, false, err
		}
		var unreadable unreadableProjection
		if errors.As(err, &unreadable) {
			result.Unreadable = unreadable.Error()
			continue
		}
		if err != nil {
			return nil, nil, 0, 0, false, fmt.Errorf("rule %s: %w", r.ID, err)
		}
		if !hasCursor {
			hasCursor = true
			passEpoch = cursor.Epoch
		}
		if cursor.Seq > maxHead {
			maxHead = cursor.Seq
		}
		result.Skipped, derived[i] = n, subjects
	}
	if hasProjOnly && !hasCursor && src != nil {
		_, cursor, _, err := src.ReadWindow(ctx, now.UnixMilli(), nil)
		if err == nil {
			hasCursor = true
			passEpoch = cursor.Epoch
			if cursor.Seq > maxHead {
				maxHead = cursor.Seq
			}
		}
	}
	return results, derived, maxHead, passEpoch, hasCursor, nil
}

type episode struct {
	id, state, severity  string
	opened, last         int64
	lastObservedAt       int64
	conditionFingerprint string
	silenceUntil         sql.NullInt64
	silenceOn            sql.NullString
	silenceID            sql.NullString
	variablesJSON        string
	trackingItem         sql.NullString
	trackedLagPair       sql.NullString
	ackedSeq             sql.NullInt64
	ackedFingerprint     sql.NullString
	ackedLagPair         sql.NullString
	ackedWatermark       int64
	hasAckCols           bool
	settlementState      string
	outcome              sql.NullString
	settledSeq           sql.NullInt64
	settledFingerprint   sql.NullString
	settledLagPair       sql.NullString
	reopenCountForItem   int64
	hasSettlementCols    bool
	quietWakeCause       sql.NullString
}

func (ep episode) reopenCause(r Rule, now time.Time, newest observation, events []observation, lagPair string, silences silenceEvalState) string {
	// A no-change settlement adjudicates the existing count window. Treat a later
	// refusal as a new instance only after the rule accumulates a fresh threshold.
	if ep.settlementState == "settled" && ep.outcome.Valid && ep.outcome.String == OutcomeNoChange && r.When.Pattern == CountInWindow && ep.settledSeq.Valid {
		fresh := int64(0)
		for _, event := range events {
			if event.Seq > ep.settledSeq.Int64 {
				fresh++
			}
		}
		if fresh < r.When.Threshold {
			return ""
		}
	}

	switch ep.state {
	case "silenced":
		if cause := silences.liftCauseFor(ep.silenceID.String); cause != "" {
			return cause
		}
		if ep.silenceID.Valid && ep.silenceID.String != "" && !silences.isActiveID(ep.silenceID.String) {
			return "silence-lifted"
		}
		if ep.silenceUntil.Valid && !now.Before(time.UnixMilli(ep.silenceUntil.Int64)) {
			return "silence-expired"
		}
		if ep.silenceOn.Valid && ep.silenceOn.String != newest.fingerprint {
			return "fingerprint-changed"
		}
		return ""
	}
	if ep.settlementState == "settled" {
		settledFP := ep.conditionFingerprint
		if ep.settledFingerprint.Valid {
			settledFP = ep.settledFingerprint.String
		}
		if newest.fingerprint != settledFP && (r.When.Pattern == LagBehind || r.isProjectionPredicateMatch() || newest.Seq >= ep.last || !ep.settledSeq.Valid || newest.Seq > ep.settledSeq.Int64) {
			return "new-instance"
		}
		if r.When.Pattern == LagBehind {
			if r.When.ReopenWhen != nil {
				return ""
			}
			if ep.settledLagPair.Valid {
				if lagPair != ep.settledLagPair.String {
					return "new-instance"
				}
			} else if ep.trackedLagPair.Valid && ep.trackedLagPair.String != "" {
				if lagPair != ep.trackedLagPair.String {
					return "new-instance"
				}
			}
			return ""
		}
		if len(r.When.Fingerprint) > 0 && newest.hasFingerprintScalar {
			return ""
		}
		settledSeq := ep.last
		if ep.settledSeq.Valid {
			settledSeq = ep.settledSeq.Int64
		}
		if newest.Seq > settledSeq {
			return "new-instance"
		}
		return ""
	}
	if ep.state == "acknowledged" {
		ackedFP := ep.conditionFingerprint
		if ep.ackedFingerprint.Valid {
			ackedFP = ep.ackedFingerprint.String
		}
		if newest.fingerprint != ackedFP && (r.When.Pattern == LagBehind || r.isProjectionPredicateMatch() || newest.Seq >= ep.last || !ep.ackedSeq.Valid || newest.Seq > ep.ackedSeq.Int64) {
			return "new-instance"
		}
		if r.When.Pattern == LagBehind {
			if r.When.ReopenWhen != nil {
				return ""
			}
			if ep.ackedLagPair.Valid {
				if lagPair != ep.ackedLagPair.String {
					return "new-instance"
				}
			} else if ep.trackedLagPair.Valid && ep.trackedLagPair.String != "" {
				if lagPair != ep.trackedLagPair.String {
					return "new-instance"
				}
			}
			return ""
		}
		ackedSeq := ep.last
		if ep.ackedSeq.Valid {
			ackedSeq = ep.ackedSeq.Int64
		}
		if newest.Seq > ackedSeq {
			return "new-instance"
		}
	}
	return ""
}

type activeEpisodeRow struct {
	ruleID  string
	subject string
	epNum   int64
	ep      episode
}

type activeSnapshot struct {
	loaded  bool
	byRule  map[string]map[string]episode
	ordered []activeEpisodeRow
}

func (s activeSnapshot) forRule(ruleID string) map[string]episode {
	return s.byRule[ruleID]
}

func (s activeSnapshot) compositeSubjects(ruleID string, n int) map[string][]string {
	eps := s.byRule[ruleID]
	if len(eps) == 0 {
		return nil
	}
	tuples := map[string][]string{}
	for key := range eps {
		if tuple, ok := decodeSubjectKey(key, n); ok {
			tuples[key] = tuple
		}
	}
	return tuples
}

func (s activeSnapshot) sortedCompositeKeys(ruleID string, n int) []string {
	eps := s.byRule[ruleID]
	if len(eps) == 0 {
		return nil
	}
	var keys []string
	for key := range eps {
		if _, ok := decodeSubjectKey(key, n); ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

func loadActiveEpisodes(rd StateQuerier, cache *evalCache) (activeSnapshot, error) {
	var hasTracking, hasLagPair, hasAckCols, hasSettlementCols bool
	if cache != nil && cache.hasAlertTrackingCols {
		hasTracking, hasLagPair = true, true
	} else {
		var err error
		hasTracking, err = alertEpisodesHasColumn(rd, "tracking_item_id")
		if err != nil {
			return activeSnapshot{}, err
		}
		hasLagPair, err = alertEpisodesHasColumn(rd, "tracked_lag_pair")
		if err != nil {
			return activeSnapshot{}, err
		}
		if cache != nil && hasTracking && hasLagPair {
			cache.hasAlertTrackingCols = true
		}
	}
	if cache != nil && cache.hasAlertAckCols {
		hasAckCols = true
	} else {
		ackedSeqCol, err := alertEpisodesHasColumn(rd, "acked_seq")
		if err != nil {
			return activeSnapshot{}, err
		}
		ackedFPCol, err := alertEpisodesHasColumn(rd, "acked_fingerprint")
		if err != nil {
			return activeSnapshot{}, err
		}
		ackedLagCol, err := alertEpisodesHasColumn(rd, "acked_lag_pair")
		if err != nil {
			return activeSnapshot{}, err
		}
		hasAckCols = ackedSeqCol && ackedFPCol && ackedLagCol
		if cache != nil && hasAckCols {
			cache.hasAlertAckCols = true
		}
	}
	if cache != nil && cache.hasAlertSettlementCols {
		hasSettlementCols = true
	} else {
		var err error
		hasSettlementCols, err = hasSettlementColumns(rd)
		if err != nil {
			return activeSnapshot{}, err
		}
		if cache != nil && hasSettlementCols {
			cache.hasAlertSettlementCols = true
		}
	}
	cols := "rule_id,subject_key,episode_num,alert_id,severity,opened_seq,last_observed_seq,last_observed_at,condition_fingerprint,state,silence_until_ms,silence_on_fingerprint"
	if hasTracking {
		cols += ",tracking_item_id"
	}
	if hasLagPair {
		cols += ",tracked_lag_pair"
	}
	if hasAckCols {
		cols += ",acked_seq,acked_fingerprint,acked_lag_pair,COALESCE(acked_seq,(SELECT MAX(seq) FROM " + noticeTables(rd).Events + " WHERE object_type='alert' AND object_id=alert_episodes.alert_id AND kind IN ('watch.alert.acknowledged','watch.alert.tracked')),last_observed_seq)"
	} else {
		cols += ",COALESCE((SELECT MAX(seq) FROM " + noticeTables(rd).Events + " WHERE object_type='alert' AND object_id=alert_episodes.alert_id AND kind IN ('watch.alert.acknowledged','watch.alert.tracked')),last_observed_seq)"
	}
	if hasSettlementCols {
		cols += ",settlement_state,outcome,settled_seq,settled_fingerprint,settled_lag_pair,reopen_count_for_item"
	}
	hasSilenceIDCol, err := alertEpisodesHasColumn(rd, "silence_id")
	if err != nil {
		return activeSnapshot{}, err
	}
	if hasSilenceIDCol {
		cols += ",silence_id"
	}
	hasVarsCol, err := alertEpisodesHasColumn(rd, "variables_json")
	if err != nil {
		return activeSnapshot{}, err
	}
	if hasVarsCol {
		cols += ",variables_json"
	}
	hasQuietWakeCol, err := alertEpisodesHasColumn(rd, "quiet_wake_cause")
	if err != nil {
		return activeSnapshot{}, err
	}
	if hasQuietWakeCol {
		cols += ",quiet_wake_cause"
	}
	rows, err := rd.Query("SELECT " + cols + " FROM alert_episodes WHERE state!='resolved'")
	if err != nil {
		if isMissingTableError(err, "alert_episodes") {
			return activeSnapshot{loaded: true}, nil
		}
		return activeSnapshot{}, err
	}
	defer rows.Close()
	snap := activeSnapshot{loaded: true}
	for rows.Next() {
		var row activeEpisodeRow
		row.ep.hasAckCols = hasAckCols
		row.ep.hasSettlementCols = hasSettlementCols
		dest := []any{&row.ruleID, &row.subject, &row.epNum, &row.ep.id, &row.ep.severity, &row.ep.opened, &row.ep.last, &row.ep.lastObservedAt, &row.ep.conditionFingerprint, &row.ep.state, &row.ep.silenceUntil, &row.ep.silenceOn}
		if hasTracking {
			dest = append(dest, &row.ep.trackingItem)
		}
		if hasLagPair {
			dest = append(dest, &row.ep.trackedLagPair)
		}
		if hasAckCols {
			dest = append(dest, &row.ep.ackedSeq, &row.ep.ackedFingerprint, &row.ep.ackedLagPair)
		}
		dest = append(dest, &row.ep.ackedWatermark)
		if hasSettlementCols {
			dest = append(dest, &row.ep.settlementState, &row.ep.outcome, &row.ep.settledSeq, &row.ep.settledFingerprint, &row.ep.settledLagPair, &row.ep.reopenCountForItem)
		}
		if hasSilenceIDCol {
			dest = append(dest, &row.ep.silenceID)
		}
		if hasVarsCol {
			dest = append(dest, &row.ep.variablesJSON)
		}
		if hasQuietWakeCol {
			dest = append(dest, &row.ep.quietWakeCause)
		}
		scanErr := rows.Scan(dest...)
		if scanErr != nil {
			return activeSnapshot{}, scanErr
		}
		if snap.byRule == nil {
			snap.byRule = map[string]map[string]episode{}
		}
		bySubject := snap.byRule[row.ruleID]
		if bySubject == nil {
			bySubject = map[string]episode{}
			snap.byRule[row.ruleID] = bySubject
		}
		bySubject[row.subject] = row.ep
		snap.ordered = append(snap.ordered, row)
	}
	if err := rows.Err(); err != nil {
		return activeSnapshot{}, err
	}
	if len(snap.ordered) > 1 {
		slices.SortFunc(snap.ordered, func(a, b activeEpisodeRow) int {
			if c := cmp.Compare(a.epNum, b.epNum); c != 0 {
				return c
			}
			return cmp.Compare(a.ep.id, b.ep.id)
		})
	}
	return snap, nil
}

func candidateItemTerminalIDs(derived []map[string]*condition, rules []Rule, activeSnap activeSnapshot, activeSilences []SilenceRecord) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if id == "" || id == "global" || seen[id] {
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	addSubject := func(r *Rule, subject string) {
		if subject == "" || subject == "global" {
			return
		}
		if r != nil {
			if r.When.KeepOnTerminalItem {
				return
			}
			if len(r.When.GroupByList) >= 2 {
				if tuple, ok := decodeCompositeSubject(subject, len(r.When.GroupByList)); ok {
					add(tuple[0])
				}
				return
			}
			if r.When.GroupBy == "global" {
				return
			}
			add(subject)
			return
		}
		add(subject)
		if strings.Contains(subject, "/") {
			seg, _, _ := strings.Cut(subject, "/")
			if u, ok := unescapeSubjectPart(seg); ok {
				add(u)
			}
		}
	}
	for i, subjects := range derived {
		var rPtr *Rule
		if i < len(rules) {
			rPtr = &rules[i]
		}
		for key, c := range subjects {
			if rPtr != nil && (!rPtr.Enabled || c == nil || !c.fires(rPtr.When)) {
				continue
			}
			addSubject(rPtr, key)
		}
	}
	for _, row := range activeSnap.ordered {
		addSubject(nil, row.subject)
		if row.ep.trackingItem.Valid {
			add(row.ep.trackingItem.String)
		}
	}
	for _, sil := range activeSilences {
		add(sil.TrackingItemID)
	}
	return ids
}

func newStoreItemTerminal(rd *store.Reader, evalC *evalCache, preloadIDs []string) (itemTerminalChecker, error) {
	ir := currentItemTableReader()
	if ir == nil {
		return itemTerminalChecker{}, nil
	}
	if evalC == nil || !evalC.hasItemsEventSeq {
		hasItems, err := ir.HasItemsTable(rd)
		if err != nil || !hasItems {
			return itemTerminalChecker{}, err
		}
		hasEventSeq, err := ir.HasItemEventSeq(rd)
		if err != nil {
			return itemTerminalChecker{}, err
		}
		if evalC != nil && hasEventSeq {
			evalC.hasItemsEventSeq = true
		}
	}
	rec, err := definition.ForReader(rd)
	if err != nil {
		return itemTerminalChecker{}, nil
	}
	d := rec.Parsed
	closedState := d.Closed
	if len(d.Kinds) > 0 {
		for k := range d.Kinds {
			if lc, ok := d.LifecycleFor(k); ok {
				closedState = lc.Closed
			}
			break
		}
	}
	type cachedItem struct {
		state    sql.NullString
		kind     sql.NullString
		eventSeq int64
	}
	cache := map[string]cachedItem{}
	const preloadBatchSize = 128
	if len(preloadIDs) >= 2 {
		for start := 0; start < len(preloadIDs); start += preloadBatchSize {
			batch := preloadIDs[start:min(start+preloadBatchSize, len(preloadIDs))]
			for _, id := range batch {
				cache[id] = cachedItem{}
			}
			loaded, err := ir.GetItems(rd, batch)
			if err != nil {
				return itemTerminalChecker{}, err
			}
			for id, row := range loaded {
				cache[id] = cachedItem{
					state:    row.State,
					kind:     row.Kind,
					eventSeq: row.EventSeq,
				}
			}
		}
	}
	load := func(itemID string) (cachedItem, error) {
		if cached, ok := cache[itemID]; ok {
			return cached, nil
		}
		row, exists, err := ir.GetItem(rd, itemID)
		if err != nil {
			return cachedItem{}, err
		}
		if !exists {
			cache[itemID] = cachedItem{}
			return cachedItem{}, nil
		}
		item := cachedItem{
			state:    row.State,
			kind:     row.Kind,
			eventSeq: row.EventSeq,
		}
		cache[itemID] = item
		return item, nil
	}
	allFinished := d.AllFinished()
	return itemTerminalChecker{
		ready:       true,
		closedState: closedState,
		stateOf: func(itemID string) (string, bool, error) {
			item, err := load(itemID)
			if err != nil {
				return "", false, err
			}
			return item.state.String, item.state.Valid && item.state.String != "", nil
		},
		seqOf: func(itemID string) int64 {
			item, err := load(itemID)
			if err != nil {
				return 0
			}
			return item.eventSeq
		},
		isTerminal: func(state string) bool {
			return state != "" && (state == closedState || slices.Contains(allFinished, state))
		},
		isTerminalFor: func(itemID, state string) bool {
			if state == "" {
				return false
			}
			item, err := load(itemID)
			if err == nil {
				if lc, ok := d.LifecycleFor(item.kind.String); ok {
					return state == lc.Closed || lc.IsFinished(state)
				}
			}
			return state == closedState || slices.Contains(allFinished, state)
		},
	}, nil
}

// liftSilences plans the evaluator's automatic lifts.
func (changes *episodeChanges) liftSilences(lifted []SilenceRecord, now time.Time) {
	for _, sil := range lifted {
		silCopy := sil
		*changes = append(*changes, func(tx StateWriter) error {
			if _, err := tx.Exec(`UPDATE watch_silences SET lifted_at=?, lifted_by='evaluator', lifted_reason=? WHERE silence_id=? AND lifted_at IS NULL`,
				now.UnixMilli(), silCopy.LiftedReason, silCopy.SilenceID); err != nil {
				return err
			}
			return appendSilenceLifted(tx, silCopy.SilenceID, now, map[string]any{
				"silence_id": silCopy.SilenceID,
				"rule_id":    silCopy.RuleID,
				"vars":       silCopy.Vars,
				"item_id":    silCopy.TrackingItemID,
				"by":         "evaluator",
				"reason":     silCopy.LiftedReason,
			})
		})
	}
}

// episodeChanges holds only the mutations a read-only evaluation found necessary.
// Bundles and transition payloads are prepared before the writer is acquired.
type episodeChanges []func(StateWriter) error

func (changes episodeChanges) apply(tx StateWriter) error {
	for _, change := range changes {
		if err := change(tx); err != nil {
			return err
		}
	}
	return nil
}

func preserveBundleTriage(rd StateQuerier, alertID string, bundle []byte) []byte {
	var oldRaw []byte
	if err := rd.QueryRow(`SELECT bundle_json FROM alert_episodes WHERE alert_id=?`, alertID).Scan(&oldRaw); err != nil || len(oldRaw) == 0 {
		return bundle
	}
	var oldB Bundle
	if err := json.Unmarshal(oldRaw, &oldB); err != nil || oldB.Triage == nil {
		return bundle
	}
	var newB Bundle
	if err := json.Unmarshal(bundle, &newB); err != nil {
		return bundle
	}
	newB.Triage = oldB.Triage
	merged, err := json.Marshal(newB)
	if err != nil {
		return bundle
	}
	return merged
}

func (changes *episodeChanges) reconcile(rd StateQuerier, r Rule, subjects map[string]*condition, episodes map[string]episode, startHead, snapHead, loadedSeq int64, definitionChanged bool, now time.Time, lookup itemTerminalChecker, silences silenceEvalState, quietCfg *QuietConfig) error {
	keys := make([]string, 0, len(subjects)+len(episodes))
	for key := range subjects {
		keys = append(keys, key)
	}
	for key := range episodes {
		if _, ok := subjects[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		c := subjects[key]
		if c == nil {
			c = &condition{}
		}
		ep, exists := episodes[key]
		firing := r.Enabled && c.fires(r.When)
		if !exists && !firing {
			continue
		}
		var silenceItemLandedState string
		var landedSeq int64
		if exists && ep.state == "silenced" && ep.trackingItem.Valid && ep.trackingItem.String != "" && lookup.ready {
			if liftCause := silences.liftCauseFor(ep.silenceID.String); strings.HasPrefix(liftCause, "silence-item-") {
				if st := strings.TrimPrefix(liftCause, "silence-item-"); lookup.isLandedFor(ep.trackingItem.String, st) {
					silenceItemLandedState = st
					landedSeq = ep.last
					if ep.settledSeq.Valid && ep.settledSeq.Int64 > landedSeq {
						landedSeq = ep.settledSeq.Int64
					}
					if itemSeq := lookup.terminalSeq(ep.trackingItem.String); itemSeq > 0 && itemSeq <= snapHead && itemSeq > landedSeq {
						landedSeq = itemSeq
					}
				}
			}
		}
		termReason, err := lookup.reason(&r, key)
		if err != nil {
			return err
		}
		if termReason != "" {
			if exists {
				rMeta := r
				if ep.severity != "" {
					rMeta.Severity = ep.severity
				}
				if silenceItemLandedState != "" {
					if err := changes.recordSilenceLandedBeforeResolve(rMeta, key, ep.id, landedSeq, ep.trackingItem.String, silenceItemLandedState, now); err != nil {
						return err
					}
				}
				if err := changes.resolveEpisodeWithReason(rMeta, key, ep.id, ep.state, ep.settlementState, ep.trackingItem, snapHead, now, termReason); err != nil {
					return err
				}
			}
			continue
		}
		firstClear := sort.Search(len(c.clears), func(i int) bool { return c.clears[i] > ep.last })
		if exists && (!firing || firstClear < len(c.clears)) {
			seq := startHead
			if firstClear < len(c.clears) {
				seq = c.clears[firstClear]
			}
			reason := "condition-cleared"
			if definitionChanged && r.Enabled {
				reason = "rule-changed"
			}
			if silenceItemLandedState != "" {
				if err := changes.recordSilenceLandedBeforeResolve(r, key, ep.id, landedSeq, ep.trackingItem.String, silenceItemLandedState, now); err != nil {
					return err
				}
			}
			if err := changes.resolveEpisodeWithReason(r, key, ep.id, ep.state, ep.settlementState, ep.trackingItem, seq, now, reason); err != nil {
				return err
			}
			exists = false
		}
		if !firing {
			continue
		}
		newest := conditionNewest(r, c, startHead)
		if !exists {
			if r.When.Pattern != LagBehind && !r.isProjectionPredicateMatch() && newest.Seq <= loadedSeq {
				continue
			}
			if err := changes.open(rd, r, key, c, newest, now, silences); err != nil {
				return err
			}
			continue
		}
		var currentLagPair string
		if r.When.Pattern == LagBehind {
			currentLagPair = c.lag.leaderOID + ":" + c.lag.followerOID
		} else {
			newest = conditionNewest(r, c, ep.last)
		}
		var qDec QuietDecision
		if quietCfg != nil {
			govItemID, err := governingFixItemID(rd, ep.id, ep.trackingItem.String)
			if err != nil {
				return err
			}
			if govItemID != "" {
				qItem, activeLease, lastActivityAt, err := quietCfg.readItemInfo(rd, govItemID, now)
				if err != nil {
					return err
				}
				if qItem.ItemID != "" {
					postLanding := false
					if qItem.Exists && (qItem.State == "landed" || qItem.State == "resolved-elsewhere") {
						if r.When.Pattern == LagBehind {
							postLanding = (ep.settledLagPair.Valid && currentLagPair != ep.settledLagPair.String) ||
								(ep.trackedLagPair.Valid && ep.trackedLagPair.String != "" && currentLagPair != ep.trackedLagPair.String) ||
								(c.lag != nil && c.lag.reopenEvent != nil && c.lag.reopenEvent.Seq > qItem.EventSeq)
						} else if r.isProjectionPredicateMatch() {
							settledFP := ep.conditionFingerprint
							if ep.settledFingerprint.Valid {
								settledFP = ep.settledFingerprint.String
							}
							postLanding = c.subjectSeq > qItem.EventSeq || newest.fingerprint != settledFP
						} else {
							postLanding = newest.Seq > qItem.EventSeq
						}
					}
					qDec = evaluateItemQuietState(qItem, activeLease, lastActivityAt, QuietEpisode{
						AlertID:               ep.id,
						State:                 ep.state,
						SettlementState:       ep.settlementState,
						Outcome:               ep.outcome.String,
						QuietWakeCause:        ep.quietWakeCause.String,
						ConditionFiring:       true,
						PostLandingRecurrence: postLanding,
					}, now, *quietCfg)
				}
			}
		}
		if silenceItemLandedState != "" {
			trackedID := ep.trackingItem.String
			postLanding := false
			if r.When.Pattern == LagBehind {
				settledFP := ep.conditionFingerprint
				if ep.settledFingerprint.Valid {
					settledFP = ep.settledFingerprint.String
				}
				if newest.fingerprint != settledFP {
					postLanding = true
				}
				if r.When.ReopenWhen != nil {
					if c.lag != nil && c.lag.reopenEvent != nil && c.lag.reopenEvent.Seq > max(landedSeq, loadedSeq) {
						postLanding = true
					}
				} else if ep.settledLagPair.Valid {
					if currentLagPair != ep.settledLagPair.String {
						postLanding = true
					}
				} else if ep.trackedLagPair.Valid && ep.trackedLagPair.String != "" {
					if currentLagPair != ep.trackedLagPair.String {
						postLanding = true
					}
				}
			} else if r.isProjectionPredicateMatch() {
				settledFP := ep.conditionFingerprint
				if ep.settledFingerprint.Valid {
					settledFP = ep.settledFingerprint.String
				}
				postLanding = c.subjectSeq > landedSeq || newest.fingerprint != settledFP
			} else {
				postLanding = newest.Seq > landedSeq
			}
			if !postLanding {
				if err := changes.settleSilencedOnLanding(rd, r, key, ep, c, newest, currentLagPair, landedSeq, trackedID, silenceItemLandedState, definitionChanged, now); err != nil {
					return err
				}
				continue
			}
			var lagPairArg any
			var nextSeq int64
			if r.When.Pattern == LagBehind {
				lagPairArg = currentLagPair
				if r.When.ReopenWhen != nil && c.lag != nil && c.lag.reopenEvent != nil {
					nextSeq = max(ep.last, max(startHead, c.lag.reopenEvent.Seq))
				}
			} else if newest.Seq > ep.last {
				nextSeq = newest.Seq
			}
			if err := changes.reopenSettledTerminal(r, key, ep.id, c, newest.fingerprint, lagPairArg, nextSeq, "silence-item-"+silenceItemLandedState, trackedID, silenceItemLandedState, now); err != nil {
				return err
			}
			continue
		}
		if r.When.Pattern == LagBehind {
			watermark := ep.ackedWatermark
			if ep.settlementState == "settled" && ep.settledSeq.Valid {
				watermark = max(watermark, ep.settledSeq.Int64)
			}
			if ep.state != "silenced" && (ep.state == "acknowledged" || ep.settlementState == "settled") && r.When.ReopenWhen != nil &&
				c.lag != nil && c.lag.reopenEvent != nil &&
				c.lag.reopenEvent.Seq > max(watermark, loadedSeq) {
				nextSeq := max(ep.last, max(startHead, c.lag.reopenEvent.Seq))
				if ep.settlementState == "settled" && ep.trackingItem.Valid && ep.trackingItem.String != "" && lookup.ready {
					trackedID := ep.trackingItem.String
					itemState, itemExists, err := lookup.stateOf(trackedID)
					if err == nil && itemExists && !lookup.terminal(trackedID, itemState) {
						if qDec.QuietActive {
							bundle, err := makeBundle(r, key, ep.id, c)
							if err != nil {
								return err
							}
							bundle = preserveBundleTriage(rd, ep.id, bundle)
							varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
							clearWake := ep.quietWakeCause.String != ""
							epID := ep.id
							*changes = append(*changes, func(tx StateWriter) error {
								hasVarsCol, err := alertEpisodesHasColumn(tx, "variables_json")
								if err != nil {
									return err
								}
								hasLagPair, err := alertEpisodesHasColumn(tx, "tracked_lag_pair")
								if err != nil {
									return err
								}
								hasQuietCol, err := alertEpisodesHasColumn(tx, "quiet_wake_cause")
								if err != nil {
									return err
								}
								sets := []string{"last_observed_seq=?", "last_observed_at=?", "observation_count=observation_count+1", "bundle_json=?"}
								args := []any{nextSeq, now.UnixMilli(), string(bundle)}
								if hasVarsCol {
									sets = append(sets, "variables_json=?")
									args = append(args, varsJSON)
								}
								if hasLagPair {
									sets = append(sets, "tracked_lag_pair=?")
									args = append(args, currentLagPair)
								}
								if clearWake && hasQuietCol {
									sets = append(sets, "quiet_wake_cause=''")
								}
								args = append(args, epID)
								_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
								return err
							})
							continue
						}
						if err := changes.reopenLagWhenSettledOpenItem(r, key, ep.id, c, currentLagPair, nextSeq, trackedID, now); err != nil {
							return err
						}
						continue
					}
					if err == nil {
						recCause, recState := lookup.reopenCause(itemState, itemExists)
						if ep.outcome.String == "silence" && lookup.isLandedFor(trackedID, itemState) {
							recCause = "silence-item-" + itemState
						}
						if err := changes.reopenSettledTerminal(r, key, ep.id, c, newest.fingerprint, currentLagPair, nextSeq, recCause, trackedID, recState, now); err != nil {
							return err
						}
						continue
					}
				}
				if err := changes.reopenLagWhen(r, key, ep.id, c, currentLagPair, nextSeq, "", now); err != nil {
					return err
				}
				continue
			}
			if !ep.trackedLagPair.Valid {
				*changes = append(*changes, func(tx StateWriter) error {
					_, err := tx.Exec(`UPDATE alert_episodes SET tracked_lag_pair=? WHERE alert_id=?`, currentLagPair, ep.id)
					return err
				})
			} else if ep.trackedLagPair.String != currentLagPair {
				nextSeq := max(ep.last, startHead)
				*changes = append(*changes, func(tx StateWriter) error {
					_, err := tx.Exec(`UPDATE alert_episodes SET tracked_lag_pair=?,last_observed_seq=?,last_observed_at=?,observation_count=observation_count+1 WHERE alert_id=?`, currentLagPair, nextSeq, now.UnixMilli(), ep.id)
					return err
				})
			}
		}
		if r.When.Pattern != LagBehind {
			if definitionChanged && !r.isProjectionPredicateMatch() {
				bundle, err := makeBundle(r, key, ep.id, c)
				if err != nil {
					return err
				}
				bundle = preserveBundleTriage(rd, ep.id, bundle)
				varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
				obsAt := now.UnixMilli()
				if newest.TS > 0 {
					obsAt = newest.TS
				}
				obsCount := int64(len(c.events))
				updateSettledFP := newest.Seq < ep.last && ep.settlementState == "settled" && ep.settledSeq.Valid && newest.Seq <= ep.settledSeq.Int64
				updateAckedFP := newest.Seq < ep.last && ep.state == "acknowledged" && ep.ackedSeq.Valid && newest.Seq <= ep.ackedSeq.Int64
				*changes = append(*changes, func(tx StateWriter) error {
					hasVarsCol, err := alertEpisodesHasColumn(tx, "variables_json")
					if err != nil {
						return err
					}
					sets := []string{"last_observed_seq=?", "last_observed_at=?", "observation_count=?", "condition_fingerprint=?", "bundle_json=?"}
					args := []any{newest.Seq, obsAt, obsCount, newest.fingerprint, string(bundle)}
					if hasVarsCol {
						sets = append(sets, "variables_json=?")
						args = append(args, varsJSON)
					}
					if updateSettledFP {
						sets = append(sets, "settled_fingerprint=?")
						args = append(args, newest.fingerprint)
					}
					if updateAckedFP {
						sets = append(sets, "acked_fingerprint=?")
						args = append(args, newest.fingerprint)
					}
					args = append(args, ep.id)
					_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
					return err
				})
			} else if newest.Seq > ep.last {
				bundle, err := makeBundle(r, key, ep.id, c)
				if err != nil {
					return err
				}
				bundle = preserveBundleTriage(rd, ep.id, bundle)
				varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
				*changes = append(*changes, func(tx StateWriter) error {
					hasVarsCol, err := alertEpisodesHasColumn(tx, "variables_json")
					if err != nil {
						return err
					}
					if hasVarsCol {
						_, err = tx.Exec(`UPDATE alert_episodes SET last_observed_seq=?,last_observed_at=?,observation_count=observation_count+1,condition_fingerprint=?,bundle_json=?,variables_json=? WHERE alert_id=?`, newest.Seq, now.UnixMilli(), newest.fingerprint, string(bundle), varsJSON, ep.id)
						return err
					}
					_, err = tx.Exec(`UPDATE alert_episodes SET last_observed_seq=?,last_observed_at=?,observation_count=observation_count+1,condition_fingerprint=?,bundle_json=? WHERE alert_id=?`, newest.Seq, now.UnixMilli(), newest.fingerprint, string(bundle), ep.id)
					return err
				})
			}
		}
		if cause := ep.reopenCause(r, now, newest, c.events, currentLagPair, silences); cause != "" {
			if ep.state != "silenced" && ep.settlementState == "settled" && ep.trackingItem.Valid && ep.trackingItem.String != "" && lookup.ready {
				trackedID := ep.trackingItem.String
				itemState, itemExists, err := lookup.stateOf(trackedID)
				if err == nil && itemExists && !lookup.terminal(trackedID, itemState) {
					if qDec.QuietActive && len(r.When.Fingerprint) == 0 && (ep.outcome.String == "fix-fault" || ep.outcome.String == "fix-rule") {
						if ep.quietWakeCause.String != "" {
							epID := ep.id
							*changes = append(*changes, func(tx StateWriter) error {
								hasQuietCol, err := alertEpisodesHasColumn(tx, "quiet_wake_cause")
								if err != nil || !hasQuietCol {
									return err
								}
								_, err = tx.Exec(`UPDATE alert_episodes SET quiet_wake_cause='' WHERE alert_id=?`, epID)
								return err
							})
						}
						continue
					}
					if err := changes.reopenSettledOpenItem(r, key, ep.id, c, newest.fingerprint, currentLagPair, cause, trackedID, now); err != nil {
						return err
					}
					continue
				}
				if err == nil {
					if ep.outcome.String != "silence" && itemExists && lookup.isLandedFor(trackedID, itemState) {
						// Events recorded at or before the fix landing are not a recurrence.
						if itemSeq := lookup.terminalSeq(trackedID); itemSeq > 0 && newest.Seq <= itemSeq {
							if itemSeq <= snapHead && (!ep.settledSeq.Valid || ep.settledSeq.Int64 < itemSeq) {
								epID := ep.id
								*changes = append(*changes, func(tx StateWriter) error {
									_, err := tx.Exec(`UPDATE alert_episodes SET settled_seq=? WHERE alert_id=?`, itemSeq, epID)
									return err
								})
							}
							continue
						}
					}
					recCause, recState := lookup.reopenCause(itemState, itemExists)
					if ep.outcome.String == "silence" && lookup.isLandedFor(trackedID, itemState) {
						recCause = "silence-item-" + itemState
					}
					var lagPair any
					if r.When.Pattern == LagBehind {
						lagPair = currentLagPair
					}
					if err := changes.reopenSettledTerminal(r, key, ep.id, c, newest.fingerprint, lagPair, 0, recCause, trackedID, recState, now); err != nil {
						return err
					}
					continue
				}
			}
			if err := changes.reopen(r, key, ep.id, c, newest.fingerprint, cause, ep.state == "silenced", now); err != nil {
				return err
			}
		} else {
			if ep.state != "silenced" && ep.settlementState == "settled" && ep.trackingItem.Valid && ep.trackingItem.String != "" && lookup.ready && r.When.Pattern != LagBehind {
				if itemState, itemExists, err := lookup.stateOf(ep.trackingItem.String); err == nil && itemExists && lookup.isLandedFor(ep.trackingItem.String, itemState) {
					if itemSeq := lookup.terminalSeq(ep.trackingItem.String); itemSeq > 0 && itemSeq <= snapHead && ep.settledSeq.Valid && newest.Seq <= ep.settledSeq.Int64 && itemSeq > ep.settledSeq.Int64 {
						epID := ep.id
						newSettledSeq := itemSeq
						*changes = append(*changes, func(tx StateWriter) error {
							_, err := tx.Exec(`UPDATE alert_episodes SET settled_seq=? WHERE alert_id=?`, newSettledSeq, epID)
							return err
						})
					}
				}
			}
			if ep.state == "acknowledged" && ep.hasAckCols && !ep.ackedSeq.Valid {
				var backfillLag any
				if r.When.Pattern == LagBehind {
					backfillLag = currentLagPair
				}
				ackedSeq := ep.ackedWatermark
				*changes = append(*changes, func(tx StateWriter) error {
					_, err := tx.Exec(`UPDATE alert_episodes SET acked_seq=?,acked_fingerprint=condition_fingerprint,acked_lag_pair=? WHERE alert_id=? AND state='acknowledged' AND acked_seq IS NULL`, ackedSeq, backfillLag, ep.id)
					return err
				})
			}
			if ep.state == "open" && ep.settlementState != "settled" && qDec.ItemID != "" {
				if qDec.QuietActive {
					_, _ = Step(context.Background(), StateFiring, EventHold, HoldInput{
						AlertID:     ep.id,
						ItemID:      qDec.ItemID,
						ItemState:   qDec.ItemState,
						QuietActive: true,
						QuietReason: qDec.QuietReason,
					}, episodeHandlers{})
				}
				terminalClear := !qDec.ShouldEmitWake && qDec.NextWakeCause == "" &&
					(qDec.ItemState == "landed" || qDec.ItemState == "resolved-elsewhere")
				if (qDec.QuietActive || terminalClear) && ep.quietWakeCause.String != "" {
					epID := ep.id
					*changes = append(*changes, func(tx StateWriter) error {
						hasQuietCol, err := alertEpisodesHasColumn(tx, "quiet_wake_cause")
						if err != nil || !hasQuietCol {
							return err
						}
						_, err = tx.Exec(`UPDATE alert_episodes SET quiet_wake_cause='' WHERE alert_id=?`, epID)
						return err
					})
				} else if qDec.ShouldEmitWake {
					wakeRes, stepErr := Step(context.Background(), StateHolding, EventWake, WakeInput{
						AlertID:        ep.id,
						ItemID:         qDec.ItemID,
						ItemState:      qDec.ItemState,
						ShouldEmitWake: qDec.ShouldEmitWake,
						WakeCause:      qDec.WakeCause,
					}, episodeHandlers{})
					if stepErr != nil {
						return stepErr
					}
					wakeOut := wakeRes.Output.(WakeOutput)
					body := map[string]any{
						"cause":      wakeOut.WakeCause,
						"item_id":    qDec.ItemID,
						"item_state": qDec.ItemState,
					}
					if qDec.WaitingOn != "" {
						body["waiting_on"] = qDec.WaitingOn
					}
					if qDec.IdleDuration > 0 {
						body["idle_duration"] = formatDurationCompact(qDec.IdleDuration)
					}
					wakeCause := wakeOut.WakeCause
					epID := ep.id
					if err := changes.transition(r, key, epID, reopenedKind, now, body, func(tx StateWriter) error {
						hasQuietCol, err := alertEpisodesHasColumn(tx, "quiet_wake_cause")
						if err != nil {
							return err
						}
						hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
						if err != nil {
							return err
						}
						var sets []string
						var args []any
						if hasQuietCol {
							sets = append(sets, "quiet_wake_cause=?")
							args = append(args, wakeCause)
						}
						if hasReminded {
							sets = append(sets, "last_reminded_at=NULL")
						}
						if len(sets) == 0 {
							return nil
						}
						args = append(args, epID)
						_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
						return err
					}); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func (changes *episodeChanges) recordSilenceLandedBeforeResolve(r Rule, key, id string, landedSeq int64, trackedID, itemState string, now time.Time) error {
	body := map[string]any{
		"by":          "evaluator",
		"outcome":     "silence",
		"item_id":     trackedID,
		"item_state":  itemState,
		"settled_seq": landedSeq,
	}
	return changes.transition(r, key, id, settledKind, now, body, func(tx StateWriter) error {
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		if !hasSettle {
			_, err = tx.Exec(`UPDATE alert_episodes SET silence_until_ms=NULL,silence_on_fingerprint=NULL WHERE alert_id=?`, id)
			return err
		}
		nowMS := now.UnixMilli()
		_, err = tx.Exec(`UPDATE alert_episodes SET silence_until_ms=NULL,silence_on_fingerprint=NULL,settlement_state='settled',outcome=COALESCE(NULLIF(outcome,''),'silence'),settled_by=COALESCE(settled_by,'evaluator'),settled_at=COALESCE(settled_at,?),settled_seq=? WHERE alert_id=?`,
			nowMS, landedSeq, id)
		return err
	})
}

func (changes *episodeChanges) settleSilencedOnLanding(rd StateQuerier, r Rule, key string, ep episode, c *condition, newest observation, currentLagPair string, landedSeq int64, trackedID, itemState string, definitionChanged bool, now time.Time) error {
	var lagPairArg any
	if r.When.Pattern == LagBehind {
		lagPairArg = currentLagPair
	}
	needCondUpdate := r.When.Pattern != LagBehind && ((definitionChanged && !r.isProjectionPredicateMatch()) || newest.Seq > ep.last)
	var bundle []byte
	var varsJSON string
	if needCondUpdate {
		var err error
		bundle, err = makeBundle(r, key, ep.id, c)
		if err != nil {
			return err
		}
		bundle = preserveBundleTriage(rd, ep.id, bundle)
		varsJSON = encodeVariablesJSON(extractVariables(r, key, c))
	}
	body := map[string]any{
		"by":          "evaluator",
		"outcome":     "silence",
		"item_id":     trackedID,
		"item_state":  itemState,
		"settled_seq": landedSeq,
	}
	return changes.transition(r, key, ep.id, settledKind, now, body, func(tx StateWriter) error {
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasVarsCol, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasLagCol, err := alertEpisodesHasColumn(tx, "settled_lag_pair")
		if err != nil {
			return err
		}
		sets := []string{
			"state='open'",
			"silence_until_ms=NULL",
			"silence_on_fingerprint=NULL",
		}
		var args []any
		if hasSettle {
			nowMS := now.UnixMilli()
			sets = append(sets,
				"settlement_state='settled'",
				"outcome=COALESCE(NULLIF(outcome,''),'silence')",
				"settled_by=COALESCE(settled_by,'evaluator')",
				"settled_at=COALESCE(settled_at,?)",
				"settled_seq=?",
				"settled_fingerprint=?",
			)
			args = append(args, nowMS, landedSeq, newest.fingerprint)
			if hasLagCol {
				sets = append(sets, "settled_lag_pair=?")
				args = append(args, lagPairArg)
			}
		}
		if r.When.Pattern == LagBehind {
			if !ep.trackedLagPair.Valid {
				sets = append(sets, "tracked_lag_pair=?")
				args = append(args, currentLagPair)
			}
		} else if needCondUpdate {
			obsAt := now.UnixMilli()
			if definitionChanged && newest.TS > 0 {
				obsAt = newest.TS
			}
			sets = append(sets, "last_observed_seq=?", "last_observed_at=?")
			args = append(args, newest.Seq, obsAt)
			if definitionChanged && !r.isProjectionPredicateMatch() {
				sets = append(sets, "observation_count=?")
				args = append(args, int64(len(c.events)))
			} else {
				sets = append(sets, "observation_count=observation_count+1")
			}
			sets = append(sets, "condition_fingerprint=?", "bundle_json=?")
			args = append(args, newest.fingerprint, string(bundle))
			if hasVarsCol {
				sets = append(sets, "variables_json=?")
				args = append(args, varsJSON)
			}
		}
		args = append(args, ep.id)
		_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
		return err
	})
}

func (changes *episodeChanges) resolveTerminalRemaining(rd StateQuerier, activeSnap activeSnapshot, ruleByID map[string]*Rule, reconciled map[string]bool, startHead int64, now time.Time, lookup itemTerminalChecker) error {
	if !lookup.ready || len(activeSnap.ordered) == 0 {
		return nil
	}
	for _, m := range activeSnap.ordered {
		if reconciled[m.ruleID] {
			continue
		}
		rPtr := ruleByID[m.ruleID]
		termReason, err := lookup.reason(rPtr, m.subject)
		if err != nil {
			return err
		}
		if termReason == "" {
			continue
		}
		receiver := ""
		if rPtr != nil {
			receiver = rPtr.Delivery.Receiver
		}
		if receiver == "" {
			_ = rd.QueryRow(
				`SELECT COALESCE(json_extract(payload, '$.receiver'), '') FROM `+noticeTables(rd).Events+` WHERE kind = ? AND object_id = ? ORDER BY seq DESC LIMIT 1`,
				openedKind, m.ep.id,
			).Scan(&receiver)
			if receiver == "" {
				receiver = "foreground"
			}
		}
		rMeta := Rule{
			ID:       m.ruleID,
			Severity: m.ep.severity,
			Delivery: Delivery{Receiver: receiver},
		}
		if err := changes.resolveEpisodeWithReason(rMeta, m.subject, m.ep.id, m.ep.state, m.ep.settlementState, m.ep.trackingItem, startHead, now, termReason); err != nil {
			return err
		}
	}
	return nil
}

type openOrReuseAction int

const (
	openActionNew openOrReuseAction = iota
	openActionSkip
	openActionReuse
)

type priorEpisodeSnapshot struct {
	Exists          bool
	AlertID         string
	EpisodeNum      int64
	State           string
	SettlementState string
	ResolvedReason  string
	ResolvedSeq     int64
	OccurrenceCount int64
	OpenedAt        int64
	ResolvedAt      int64
}

type openOrReusePlan struct {
	Action              openOrReuseAction
	NextEpisodeNum      int64
	NextOccurrenceCount int64
	NewState            string
	ResetSettlement     bool
	ClearAcked          bool
	Silence             *SilenceRecord
	LiftCause           string
}

func planOpenOrReuse(prev priorEpisodeSnapshot, r Rule, newest observation, varsJSON string, silences silenceEvalState) openOrReusePlan {
	if prev.Exists && isSuppressiveResolutionReason(r.When, prev.ResolvedReason) && newest.Seq <= prev.ResolvedSeq {
		return openOrReusePlan{Action: openActionSkip}
	}
	sil := silences.matchActive(r.ID, varsJSON)
	newState := "open"
	if sil != nil {
		newState = "silenced"
	}
	if prev.Exists && prev.State == "resolved" && prev.SettlementState != "settled" && !isSuppressiveResolutionReason(r.When, prev.ResolvedReason) {
		occ := prev.OccurrenceCount
		if occ < 1 {
			occ = 1
		}
		sinceMS := max(prev.OpenedAt, prev.ResolvedAt)
		var liftCause string
		if sil == nil {
			liftCause = silences.recentItemLiftCause(r.ID, varsJSON, sinceMS)
		}
		return openOrReusePlan{
			Action:              openActionReuse,
			NextEpisodeNum:      prev.EpisodeNum,
			NextOccurrenceCount: occ + 1,
			NewState:            newState,
			ResetSettlement:     prev.SettlementState == "investigating",
			ClearAcked:          true,
			Silence:             sil,
			LiftCause:           liftCause,
		}
	}
	sinceMS := max(prev.OpenedAt, prev.ResolvedAt)
	if prev.SettlementState == "settled" {
		sinceMS = prev.OpenedAt
	}
	var liftCause string
	if sil == nil {
		liftCause = silences.recentItemLiftCause(r.ID, varsJSON, sinceMS)
	}
	return openOrReusePlan{
		Action:              openActionNew,
		NextEpisodeNum:      prev.EpisodeNum + 1,
		NextOccurrenceCount: 1,
		NewState:            newState,
		Silence:             sil,
		LiftCause:           liftCause,
	}
}

func (changes *episodeChanges) open(rd StateQuerier, r Rule, key string, c *condition, newest observation, now time.Time, silences silenceEvalState) error {
	hasPrevSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
	if err != nil {
		return err
	}
	hasPrevOcc, err := alertEpisodesHasColumn(rd, "occurrence_count")
	if err != nil {
		return err
	}
	prevSettlementExpr := "CASE WHEN state='resolved' THEN 'settled' ELSE 'uninvestigated' END"
	if hasPrevSettlement {
		prevSettlementExpr = "COALESCE(NULLIF(settlement_state, ''), 'uninvestigated')"
	}
	prevOccExpr := "1"
	if hasPrevOcc {
		prevOccExpr = "COALESCE(occurrence_count, 1)"
	}
	var prev priorEpisodeSnapshot
	var reason sql.NullString
	var resolvedSeq sql.NullInt64
	err = rd.QueryRow(`SELECT alert_id,episode_num,state,`+prevSettlementExpr+`,resolved_reason,resolved_seq,`+prevOccExpr+`,opened_at,COALESCE(resolved_at,0) FROM alert_episodes WHERE rule_id=? AND subject_key=? ORDER BY episode_num DESC LIMIT 1`, r.ID, key).
		Scan(&prev.AlertID, &prev.EpisodeNum, &prev.State, &prev.SettlementState, &reason, &resolvedSeq, &prev.OccurrenceCount, &prev.OpenedAt, &prev.ResolvedAt)
	if err == nil {
		prev.Exists = true
		prev.ResolvedReason = reason.String
		prev.ResolvedSeq = resolvedSeq.Int64
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
	plan := planOpenOrReuse(prev, r, newest, varsJSON, silences)
	switch plan.Action {
	case openActionSkip:
		return nil
	case openActionReuse:
		id := prev.AlertID
		var silID string
		if plan.Silence != nil {
			silID = plan.Silence.SilenceID
		}
		reuseRes, stepErr := Step(context.Background(), StateResolved, EventReopen, ReopenInput{
			AlertID:          id,
			Cause:            "recurred-after-clear",
			SettlementState:  prev.SettlementState,
			HasActiveSilence: plan.Silence != nil,
			SilenceID:        silID,
		}, episodeHandlers{})
		if stepErr != nil {
			return stepErr
		}
		reuseOut := reuseRes.Output.(ReopenOutput)
		bundle, err := makeBundle(r, key, id, c)
		if err != nil {
			return err
		}
		var lagPair any
		if r.When.Pattern == LagBehind {
			lagPair = c.lag.leaderOID + ":" + c.lag.followerOID
		}
		reopenedPayload := map[string]any{
			"cause":            "recurred-after-clear",
			"occurrence_count": plan.NextOccurrenceCount,
			"reopened_seq":     newest.Seq,
		}
		if plan.Silence != nil {
			reopenedPayload["state"] = reuseOut.EpisodeState
			reopenedPayload["silence_id"] = plan.Silence.SilenceID
		}
		return changes.transitionAfter(r, key, id, reopenedKind, now, reopenedPayload, func(tx StateWriter) error {
			hasOccCol, err := alertEpisodesHasColumn(tx, "occurrence_count")
			if err != nil {
				return err
			}
			hasLagCol, err := alertEpisodesHasColumn(tx, "tracked_lag_pair")
			if err != nil {
				return err
			}
			hasVarsCol, err := alertEpisodesHasColumn(tx, "variables_json")
			if err != nil {
				return err
			}
			hasSilenceIDCol, err := alertEpisodesHasColumn(tx, "silence_id")
			if err != nil {
				return err
			}
			hasSettleCols, err := hasSettlementColumns(tx)
			if err != nil {
				return err
			}
			hasAckCols, err := alertEpisodesHasColumn(tx, "acked_seq")
			if err != nil {
				return err
			}
			hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
			if err != nil {
				return err
			}
			hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
			if err != nil {
				return err
			}
			sets := []string{
				"state=?",
				"severity=?",
				"condition_fingerprint=?",
				"last_observed_seq=?",
				"last_observed_at=?",
				"observation_count=observation_count+1",
				"resolved_seq=NULL",
				"resolved_at=NULL",
				"resolved_reason=NULL",
				"acked_by=NULL",
				"acked_note=NULL",
				"acked_at=NULL",
				"bundle_json=?",
			}
			args := []any{plan.NewState, r.Severity, newest.fingerprint, newest.Seq, now.UnixMilli(), string(bundle)}
			if hasOccCol {
				sets = append(sets, "occurrence_count=?")
				args = append(args, plan.NextOccurrenceCount)
			}
			if hasAckCols {
				sets = append(sets, "acked_seq=NULL", "acked_fingerprint=NULL", "acked_lag_pair=NULL")
			}
			if hasReminded {
				sets = append(sets, "last_reminded_at=NULL")
			}
			if hasLagCol && r.When.Pattern == LagBehind {
				sets = append(sets, "tracked_lag_pair=?")
				args = append(args, lagPair)
			}
			if hasVarsCol {
				sets = append(sets, "variables_json=?")
				args = append(args, varsJSON)
			}
			if plan.Silence != nil {
				sil := plan.Silence
				var untilArg, fpArg any
				if sil.SilenceUntilMS != nil {
					untilArg = *sil.SilenceUntilMS
				}
				if sil.SilenceOnFingerprint != "" {
					fpArg = sil.SilenceOnFingerprint
				}
				sets = append(sets, "silence_until_ms=?", "silence_on_fingerprint=?", "tracking_item_id=?")
				args = append(args, untilArg, fpArg, sil.TrackingItemID)
				if hasSilenceIDCol {
					sets = append(sets, "silence_id=?")
					args = append(args, sil.SilenceID)
				}
				if hasUnsettledAt {
					sets = append(sets, "unsettled_at=NULL")
				}
				if hasSettleCols {
					sets = append(sets,
						"settlement_state='settled'",
						"investigated_by=COALESCE(investigated_by,?)",
						"investigated_at=COALESCE(investigated_at,?)",
						"investigation_cause=COALESCE(investigation_cause,?)",
						"investigation_evidence=COALESCE(investigation_evidence,?)",
						"outcome='silence'",
						"settled_by=?",
						"settled_at=?",
						"settled_seq=?",
						"settled_fingerprint=?",
						"settled_lag_pair=?",
					)
					args = append(args,
						sil.CreatedBy, sil.CreatedAt, sil.InvestigationCause, sil.InvestigationEvidence,
						sil.CreatedBy, sil.CreatedAt, newest.Seq, newest.fingerprint, lagPair,
					)
				}
			} else {
				sets = append(sets, "silence_until_ms=NULL", "silence_on_fingerprint=NULL")
				if hasSilenceIDCol {
					sets = append(sets, "silence_id=NULL")
				}
				if hasUnsettledAt {
					sets = append(sets, "unsettled_at=COALESCE(unsettled_at, ?)")
					args = append(args, now.UnixMilli())
				}
				if hasSettleCols && plan.ResetSettlement {
					sets = append(sets, "settlement_state='uninvestigated'")
				}
			}
			if hasEsc, err := alertEpisodesHasColumn(tx, "escalated_to"); err != nil {
				return err
			} else if hasEsc {
				sets = append(sets, "escalated_to=NULL")
			}
			sets, err = appendEscalationResetSets(tx, sets)
			if err != nil {
				return err
			}
			args = append(args, id)
			if _, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...); err != nil {
				return err
			}
			return resetEscalationOnReopen(tx, id)
		}, func(tx StateWriter, seq int64) error {
			if plan.Silence == nil {
				return nil
			}
			return upsertAlertItemLink(tx, id, plan.Silence.TrackingItemID, LinkRelationSilence, plan.Silence.CreatedBy, plan.Silence.Reason, now.UnixMilli(), seq)
		})
	}
	var randomID [16]byte
	rand.Read(randomID[:])
	id := "alrt-" + hex.EncodeToString(randomID[:])
	sil := plan.Silence
	var silID string
	if sil != nil {
		silID = sil.SilenceID
	}
	fireRes, stepErr := Step(context.Background(), StateUnopened, EventFire, FireInput{
		AlertID:          id,
		RuleID:           r.ID,
		SubjectKey:       key,
		HasActiveSilence: sil != nil,
		SilenceID:        silID,
	}, episodeHandlers{})
	if stepErr != nil {
		return stepErr
	}
	fireOut := fireRes.Output.(FireOutput)
	bundle, err := makeBundle(r, key, id, c)
	if err != nil {
		return err
	}
	var lagPair any
	if r.When.Pattern == LagBehind {
		lagPair = c.lag.leaderOID + ":" + c.lag.followerOID
	}
	openedPayload := map[string]any{"opened_seq": newest.Seq}
	if sil != nil {
		openedPayload["state"] = fireOut.EpisodeState
		openedPayload["silence_id"] = sil.SilenceID
	} else if plan.LiftCause != "" {
		openedPayload["cause"] = plan.LiftCause
	}
	return changes.transitionAfter(r, key, id, openedKind, now, openedPayload, func(tx StateWriter) error {
		hasOccCol, err := alertEpisodesHasColumn(tx, "occurrence_count")
		if err != nil {
			return err
		}
		hasLagCol, err := alertEpisodesHasColumn(tx, "tracked_lag_pair")
		if err != nil {
			return err
		}
		hasVarsCol, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasSilenceIDCol, err := alertEpisodesHasColumn(tx, "silence_id")
		if err != nil {
			return err
		}
		hasSettleCols, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
		if err != nil {
			return err
		}
		cols := []string{"alert_id", "rule_id", "subject_key", "episode_num", "state", "severity", "condition_fingerprint", "opened_seq", "opened_at", "last_observed_seq", "last_observed_at"}
		vals := []any{id, r.ID, key, plan.NextEpisodeNum, plan.NewState, r.Severity, newest.fingerprint, newest.Seq, now.UnixMilli(), newest.Seq, now.UnixMilli()}
		placeholders := []string{"?", "?", "?", "?", "?", "?", "?", "?", "?", "?", "?"}
		if hasOccCol {
			cols = append(cols, "occurrence_count")
			vals = append(vals, plan.NextOccurrenceCount)
			placeholders = append(placeholders, "?")
		}
		if hasUnsettledAt && sil == nil {
			cols = append(cols, "unsettled_at")
			vals = append(vals, now.UnixMilli())
			placeholders = append(placeholders, "?")
		}
		if hasLagCol {
			cols = append(cols, "tracked_lag_pair")
			vals = append(vals, lagPair)
			placeholders = append(placeholders, "?")
		}
		cols = append(cols, "bundle_json")
		vals = append(vals, string(bundle))
		placeholders = append(placeholders, "?")
		if hasVarsCol {
			cols = append(cols, "variables_json")
			vals = append(vals, varsJSON)
			placeholders = append(placeholders, "?")
		}
		if sil != nil {
			var untilArg, fpArg any
			if sil.SilenceUntilMS != nil {
				untilArg = *sil.SilenceUntilMS
			}
			if sil.SilenceOnFingerprint != "" {
				fpArg = sil.SilenceOnFingerprint
			}
			cols = append(cols, "silence_until_ms", "silence_on_fingerprint", "tracking_item_id")
			vals = append(vals, untilArg, fpArg, sil.TrackingItemID)
			placeholders = append(placeholders, "?", "?", "?")
			if hasSilenceIDCol {
				cols = append(cols, "silence_id")
				vals = append(vals, sil.SilenceID)
				placeholders = append(placeholders, "?")
			}
			if hasSettleCols {
				cols = append(cols,
					"settlement_state", "investigated_by", "investigated_at", "investigation_cause", "investigation_evidence",
					"outcome", "settled_by", "settled_at", "settled_seq", "settled_fingerprint", "settled_lag_pair",
				)
				vals = append(vals,
					"settled", sil.CreatedBy, sil.CreatedAt, sil.InvestigationCause, sil.InvestigationEvidence,
					"silence", sil.CreatedBy, sil.CreatedAt, newest.Seq, newest.fingerprint, lagPair,
				)
				placeholders = append(placeholders, "?", "?", "?", "?", "?", "?", "?", "?", "?", "?", "?")
			}
		}
		_, err = tx.Exec(fmt.Sprintf(`INSERT INTO alert_episodes (%s) VALUES (%s)`, strings.Join(cols, ","), strings.Join(placeholders, ",")), vals...)
		return err
	}, func(tx StateWriter, seq int64) error {
		if sil == nil {
			return nil
		}
		return upsertAlertItemLink(tx, id, sil.TrackingItemID, LinkRelationSilence, sil.CreatedBy, sil.Reason, now.UnixMilli(), seq)
	})
}

func (changes *episodeChanges) reopen(r Rule, key, id string, c *condition, fingerprint, cause string, clearTracking bool, now time.Time) error {
	bundle, err := makeBundle(r, key, id, c)
	if err != nil {
		return err
	}
	varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
	return changes.transition(r, key, id, reopenedKind, now, map[string]any{"cause": cause}, func(tx StateWriter) error {
		hasAck, err := alertEpisodesHasColumn(tx, "acked_seq")
		if err != nil {
			return err
		}
		hasVars, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasSilenceID, err := alertEpisodesHasColumn(tx, "silence_id")
		if err != nil {
			return err
		}
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
		if err != nil {
			return err
		}
		hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
		if err != nil {
			return err
		}
		hasQuietWake, err := alertEpisodesHasColumn(tx, "quiet_wake_cause")
		if err != nil {
			return err
		}
		sets := []string{
			"state='open'",
			"silence_until_ms=NULL",
			"silence_on_fingerprint=NULL",
			"acked_by=NULL",
			"acked_note=NULL",
			"acked_at=NULL",
		}
		var args []any
		if clearTracking {
			sets = append(sets, "tracking_item_id=NULL")
		}
		if hasSilenceID {
			sets = append(sets, "silence_id=NULL")
		}
		if hasAck {
			sets = append(sets, "acked_seq=NULL", "acked_fingerprint=NULL", "acked_lag_pair=NULL")
		}
		if hasUnsettledAt {
			if hasSettle {
				sets = append(sets, "unsettled_at=CASE WHEN settlement_state='settled' THEN ? ELSE COALESCE(unsettled_at, opened_at) END")
				args = append(args, now.UnixMilli())
			} else {
				sets = append(sets, "unsettled_at=COALESCE(unsettled_at, opened_at)")
			}
		}
		if hasReminded && hasSettle {
			sets = append(sets, "last_reminded_at=CASE WHEN settlement_state='settled' THEN NULL ELSE last_reminded_at END")
		}
		if hasSettle {
			sets = append(sets,
				"settlement_state=CASE WHEN settlement_state IN ('investigating','settled') THEN 'uninvestigated' ELSE settlement_state END",
				"outcome=NULL",
				"item_link_kind=NULL",
				"settled_by=NULL",
				"settled_at=NULL",
				"settled_seq=NULL",
				"settled_fingerprint=NULL",
				"settled_lag_pair=NULL",
			)
		}
		sets, err = appendExternalSettleResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets, err = appendTriageResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets = append(sets, "condition_fingerprint=?", "bundle_json=?")
		args = append(args, fingerprint, string(bundle))
		if hasVars {
			sets = append(sets, "variables_json=?")
			args = append(args, varsJSON)
		}
		if hasQuietWake && strings.HasPrefix(cause, "silence-item-") {
			sets = append(sets, "quiet_wake_cause=?")
			args = append(args, cause)
		}
		args = append(args, id)
		_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
		return err
	})
}

func (changes *episodeChanges) reopenSettledOpenItem(r Rule, key, id string, c *condition, fingerprint string, lagPair string, cause, itemID string, now time.Time) error {
	bundle, err := makeBundle(r, key, id, c)
	if err != nil {
		return err
	}
	varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
	body := map[string]any{"cause": cause, "item_id": itemID}
	return changes.transition(r, key, id, reopenedKind, now, body, func(tx StateWriter) error {
		hasAck, err := alertEpisodesHasColumn(tx, "acked_seq")
		if err != nil {
			return err
		}
		hasVars, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
		if err != nil {
			return err
		}
		hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
		if err != nil {
			return err
		}
		sets := []string{
			"state='open'",
			"silence_until_ms=NULL",
			"silence_on_fingerprint=NULL",
			"acked_by=NULL",
			"acked_note=NULL",
			"acked_at=NULL",
		}
		var args []any
		if hasAck {
			sets = append(sets, "acked_seq=NULL", "acked_fingerprint=NULL", "acked_lag_pair=NULL")
		}
		if hasUnsettledAt {
			sets = append(sets, "unsettled_at=?")
			args = append(args, now.UnixMilli())
		}
		if hasReminded {
			sets = append(sets, "last_reminded_at=NULL")
		}
		if hasSettle {
			sets = append(sets,
				"settlement_state='uninvestigated'",
				"outcome=NULL",
				"item_link_kind=NULL",
				"settled_by=NULL",
				"settled_at=NULL",
				"settled_seq=NULL",
				"settled_fingerprint=NULL",
				"settled_lag_pair=NULL",
				"reopen_count_for_item=reopen_count_for_item+1",
			)
		}
		sets, err = appendExternalSettleResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets, err = appendTriageResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets = append(sets, "condition_fingerprint=?", "bundle_json=?")
		args = append(args, fingerprint, string(bundle))
		if hasVars {
			sets = append(sets, "variables_json=?")
			args = append(args, varsJSON)
		}
		args = append(args, id)
		_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
		return err
	})
}

func (changes *episodeChanges) reopenSettledTerminal(r Rule, key, id string, c *condition, fingerprint string, lagPair any, nextSeq int64, cause, itemID, itemState string, now time.Time) error {
	bundle, err := makeBundleWithPrefix(r, key, id, c, trackedPersistPrefix(itemID, itemState))
	if err != nil {
		return err
	}
	varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
	body := map[string]any{
		"cause":      cause,
		"item_id":    itemID,
		"item_state": itemState,
	}
	return changes.transition(r, key, id, reopenedKind, now, body, func(tx StateWriter) error {
		hasAck, err := alertEpisodesHasColumn(tx, "acked_seq")
		if err != nil {
			return err
		}
		hasVars, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasSilenceID, err := alertEpisodesHasColumn(tx, "silence_id")
		if err != nil {
			return err
		}
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
		if err != nil {
			return err
		}
		hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
		if err != nil {
			return err
		}
		hasQuietWake, err := alertEpisodesHasColumn(tx, "quiet_wake_cause")
		if err != nil {
			return err
		}
		sets := []string{
			"state='open'",
			"tracking_item_id=NULL",
			"tracked_lag_pair=?",
			"silence_until_ms=NULL",
			"silence_on_fingerprint=NULL",
			"acked_by=NULL",
			"acked_note=NULL",
			"acked_at=NULL",
		}
		if hasSilenceID {
			sets = append(sets, "silence_id=NULL")
		}
		args := []any{lagPair}
		if nextSeq > 0 {
			sets = append(sets, "last_observed_seq=?", "last_observed_at=?", "observation_count=observation_count+1")
			args = append(args, nextSeq, now.UnixMilli())
		}
		if hasAck {
			sets = append(sets, "acked_seq=NULL", "acked_fingerprint=NULL", "acked_lag_pair=NULL")
		}
		if hasUnsettledAt {
			sets = append(sets, "unsettled_at=?")
			args = append(args, now.UnixMilli())
		}
		if hasReminded {
			sets = append(sets, "last_reminded_at=NULL")
		}
		if hasSettle {
			sets = append(sets,
				"settlement_state='uninvestigated'",
				"outcome=NULL",
				"item_link_kind=NULL",
				"settled_by=NULL",
				"settled_at=NULL",
				"settled_seq=NULL",
				"settled_fingerprint=NULL",
				"settled_lag_pair=NULL",
			)
		}
		sets, err = appendExternalSettleResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets, err = appendTriageResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets = append(sets, "condition_fingerprint=?", "bundle_json=?")
		args = append(args, fingerprint, string(bundle))
		if hasVars {
			sets = append(sets, "variables_json=?")
			args = append(args, varsJSON)
		}
		if hasQuietWake && cause != "" {
			sets = append(sets, "quiet_wake_cause=?")
			args = append(args, cause)
		}
		args = append(args, id)
		_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
		return err
	})
}

func (changes *episodeChanges) reopenLagWhenSettledOpenItem(r Rule, key, id string, c *condition, lagPair string, nextSeq int64, trackedID string, now time.Time) error {
	bundle, err := makeLagReopenBundle(r, key, id, c, "")
	if err != nil {
		return err
	}
	varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
	body := map[string]any{"cause": "reopen-when", "item_id": trackedID}
	return changes.transition(r, key, id, reopenedKind, now, body, func(tx StateWriter) error {
		hasLagPair, err := alertEpisodesHasColumn(tx, "tracked_lag_pair")
		if err != nil {
			return err
		}
		hasAck, err := alertEpisodesHasColumn(tx, "acked_seq")
		if err != nil {
			return err
		}
		hasVars, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
		if err != nil {
			return err
		}
		hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
		if err != nil {
			return err
		}
		sets := []string{
			"state='open'",
			"silence_until_ms=NULL",
			"silence_on_fingerprint=NULL",
			"acked_by=NULL",
			"acked_note=NULL",
			"acked_at=NULL",
			"last_observed_seq=?",
			"last_observed_at=?",
			"observation_count=observation_count+1",
			"bundle_json=?",
		}
		args := []any{nextSeq, now.UnixMilli(), string(bundle)}
		if hasUnsettledAt {
			sets = append(sets, "unsettled_at=?")
			args = append(args, now.UnixMilli())
		}
		if hasReminded {
			sets = append(sets, "last_reminded_at=NULL")
		}
		if hasLagPair {
			sets = append(sets, "tracked_lag_pair=?")
			args = append(args, lagPair)
		}
		if hasAck {
			sets = append(sets, "acked_seq=NULL", "acked_fingerprint=NULL", "acked_lag_pair=NULL")
		}
		if hasSettle {
			sets = append(sets,
				"settlement_state='uninvestigated'",
				"outcome=NULL",
				"item_link_kind=NULL",
				"settled_by=NULL",
				"settled_at=NULL",
				"settled_seq=NULL",
				"settled_fingerprint=NULL",
				"settled_lag_pair=NULL",
				"reopen_count_for_item=reopen_count_for_item+1",
			)
		}
		sets, err = appendExternalSettleResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets, err = appendTriageResetSets(tx, sets)
		if err != nil {
			return err
		}
		if hasVars {
			sets = append(sets, "variables_json=?")
			args = append(args, varsJSON)
		}
		args = append(args, id)
		_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
		return err
	})
}

func (changes *episodeChanges) reopenLagWhen(r Rule, key, id string, c *condition, lagPair string, nextSeq int64, trackedID string, now time.Time) error {
	bundle, err := makeLagReopenBundle(r, key, id, c, "")
	if err != nil {
		return err
	}
	varsJSON := encodeVariablesJSON(extractVariables(r, key, c))
	body := map[string]any{"cause": "reopen-when"}
	if trackedID != "" {
		body["item_id"] = trackedID
	}
	return changes.transition(r, key, id, reopenedKind, now, body, func(tx StateWriter) error {
		hasTracking, err := alertEpisodesHasColumn(tx, "tracking_item_id")
		if err != nil {
			return err
		}
		hasLagPair, err := alertEpisodesHasColumn(tx, "tracked_lag_pair")
		if err != nil {
			return err
		}
		hasAck, err := alertEpisodesHasColumn(tx, "acked_seq")
		if err != nil {
			return err
		}
		hasVars, err := alertEpisodesHasColumn(tx, "variables_json")
		if err != nil {
			return err
		}
		hasSettle, err := hasSettlementColumns(tx)
		if err != nil {
			return err
		}
		hasUnsettledAt, err := alertEpisodesHasColumn(tx, "unsettled_at")
		if err != nil {
			return err
		}
		hasReminded, err := alertEpisodesHasColumn(tx, "last_reminded_at")
		if err != nil {
			return err
		}
		sets := []string{
			"state='open'",
			"silence_until_ms=NULL",
			"silence_on_fingerprint=NULL",
			"acked_by=NULL",
			"acked_note=NULL",
			"acked_at=NULL",
			"last_observed_seq=?",
			"last_observed_at=?",
			"observation_count=observation_count+1",
			"bundle_json=?",
		}
		args := []any{nextSeq, now.UnixMilli(), string(bundle)}
		if hasUnsettledAt {
			if hasSettle {
				sets = append(sets, "unsettled_at=CASE WHEN settlement_state='settled' THEN ? ELSE COALESCE(unsettled_at, opened_at) END")
				args = append(args, now.UnixMilli())
			} else {
				sets = append(sets, "unsettled_at=COALESCE(unsettled_at, opened_at)")
			}
		}
		if hasReminded && hasSettle {
			sets = append(sets, "last_reminded_at=CASE WHEN settlement_state='settled' THEN NULL ELSE last_reminded_at END")
		}
		if hasTracking {
			sets = append(sets, "tracking_item_id=NULL")
		}
		if hasLagPair {
			sets = append(sets, "tracked_lag_pair=?")
			args = append(args, lagPair)
		}
		if hasAck {
			sets = append(sets, "acked_seq=NULL", "acked_fingerprint=NULL", "acked_lag_pair=NULL")
		}
		if hasSettle {
			sets = append(sets,
				"settlement_state=CASE WHEN settlement_state IN ('investigating','settled') THEN 'uninvestigated' ELSE settlement_state END",
				"outcome=NULL",
				"item_link_kind=NULL",
				"settled_by=NULL",
				"settled_at=NULL",
				"settled_seq=NULL",
				"settled_fingerprint=NULL",
				"settled_lag_pair=NULL",
			)
		}
		sets, err = appendExternalSettleResetSets(tx, sets)
		if err != nil {
			return err
		}
		sets, err = appendTriageResetSets(tx, sets)
		if err != nil {
			return err
		}
		if hasVars {
			sets = append(sets, "variables_json=?")
			args = append(args, varsJSON)
		}
		args = append(args, id)
		_, err = tx.Exec("UPDATE alert_episodes SET "+strings.Join(sets, ",")+" WHERE alert_id=?", args...)
		return err
	})
}

func deriveLagReopenEvent(rd *store.Reader, ts *TillrStoreSource, r Rule, now time.Time, facts subjectFacts, cache *evalCache, firstLoadedSeq int64) (*observation, error) {
	if r.When.ReopenWhen == nil || len(r.Reads.Events) == 0 {
		return nil, nil
	}
	projection, inScope, err := facts.forSubject("global")
	if err != nil || !inScope {
		return nil, err
	}
	nowMillis := now.UnixMilli()
	var best *Observation
	visit := func(rec Observation) error {
		if rec.Seq <= firstLoadedSeq || rec.TS > nowMillis {
			return nil
		}
		if r.When.ReopenWhen.eval(expressionValues{event: rec.Lookup, projection: projection, nowMillis: nowMillis}) {
			if best == nil || rec.Seq > best.Seq {
				cp := rec
				best = &cp
			}
		}
		return nil
	}
	if cache != nil {
		if err := cache.forEachEvent(r.Reads.Events, visit); err != nil {
			return nil, err
		}
	} else {
		args := []any{firstLoadedSeq, nowMillis}
		for _, k := range r.Reads.Events {
			args = append(args, k)
		}
		rows, err := rd.Query(`SELECT seq,ts,kind,seat,object_type,object_id,revision,payload FROM events
 WHERE seq > ? AND ts <= ? AND kind IN (?`+strings.Repeat(",?", len(r.Reads.Events)-1)+`) ORDER BY seq`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			obs, err := scanTillrObservation(rows)
			if err != nil {
				return nil, err
			}
			if err := visit(obs); err != nil {
				return nil, err
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	if best == nil {
		return nil, nil
	}
	obs := toBundleObs(*best, r.When.Fingerprint)
	return &obs, nil
}

func deriveSourceLagReopenEvent(ctx context.Context, src ObservationSource, r Rule, now time.Time, facts subjectFacts, resolveBaseline func(ruleID string, cursor SourceCursor) int64) (*observation, SourceCursor, error) {
	if r.When.ReopenWhen == nil || len(r.Reads.Events) == 0 || src == nil {
		return nil, SourceCursor{}, nil
	}
	records, cursor, _, err := src.ReadWindow(ctx, math.MinInt64, r.Reads.Events)
	if err != nil {
		return nil, SourceCursor{}, err
	}
	firstLoadedSeq := cursor.Seq
	if resolveBaseline != nil {
		firstLoadedSeq = resolveBaseline(r.ID, cursor)
	}
	projection, inScope, err := facts.forSubject("global")
	if err != nil || !inScope {
		return nil, cursor, err
	}
	nowMillis := now.UnixMilli()
	var best *Observation
	for _, rec := range records {
		if rec.Seq <= firstLoadedSeq || rec.TS > nowMillis {
			continue
		}
		if !slices.Contains(r.Reads.Events, rec.Kind) {
			continue
		}
		if r.When.ReopenWhen.eval(expressionValues{event: rec.Lookup, projection: projection, nowMillis: nowMillis}) {
			if best == nil || rec.Seq > best.Seq {
				cp := rec
				best = &cp
			}
		}
	}
	if best == nil {
		return nil, cursor, nil
	}
	obs := toBundleObs(*best, r.When.Fingerprint)
	return &obs, cursor, nil
}

func (changes *episodeChanges) resolve(r Rule, key, id string, trackingItem sql.NullString, seq int64, now time.Time) error {
	return changes.resolveEpisodeWithReason(r, key, id, "open", "uninvestigated", trackingItem, seq, now, "condition-cleared")
}

func (changes *episodeChanges) resolveWithReason(r Rule, key, id string, trackingItem sql.NullString, seq int64, now time.Time, reason string) error {
	return changes.resolveEpisodeWithReason(r, key, id, "open", "uninvestigated", trackingItem, seq, now, reason)
}

func (changes *episodeChanges) resolveEpisodeWithReason(r Rule, key, id, epState, settlementState string, trackingItem sql.NullString, seq int64, now time.Time, reason string) error {
	res, stepErr := Step(context.Background(), episodeStateFor(epState, settlementState, false), EventResolve, ResolveInput{
		AlertID:         id,
		Reason:          reason,
		SettlementState: settlementState,
	}, episodeHandlers{})
	if stepErr != nil {
		return stepErr
	}
	out := res.Output.(ResolveOutput)
	body := map[string]any{"resolved_seq": seq, "reason": reason}
	if trackingItem.Valid && trackingItem.String != "" {
		body["item_id"] = trackingItem.String
	}
	return changes.transition(r, key, id, resolvedKind, now, body, func(tx StateWriter) error {
		_, err := tx.Exec(`UPDATE alert_episodes SET state=?,silence_until_ms=NULL,silence_on_fingerprint=NULL,resolved_seq=?,resolved_at=?,resolved_reason=? WHERE alert_id=?`, out.EpisodeState, seq, now.UnixMilli(), reason, id)
		return err
	})
}

func (changes *episodeChanges) transition(r Rule, key, id, kind string, now time.Time, body map[string]any, update func(StateWriter) error) error {
	return changes.transitionAfter(r, key, id, kind, now, body, update, nil)
}

func (changes *episodeChanges) transitionAfter(r Rule, key, id, kind string, now time.Time, body map[string]any, update func(StateWriter) error, after func(StateWriter, int64) error) error {
	body["alert_id"], body["rule_id"], body["subject_key"] = id, r.ID, key
	body["severity"], body["receiver"] = r.Severity, r.Delivery.Receiver
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	*changes = append(*changes, func(tx StateWriter) error {
		if err := update(tx); err != nil {
			return err
		}
		seq, err := tx.AppendNotice(StateEvent{Kind: kind, At: now, ObjectType: "alert", ObjectID: id, Payload: payload})
		if err != nil {
			return err
		}
		if after != nil {
			return after(tx, seq)
		}
		return nil
	})
	return nil
}

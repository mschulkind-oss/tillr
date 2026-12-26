package watch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// Status is a read-only snapshot: conditions are evaluated but episodes are not reconciled.
type Status struct {
	Summary  StatusSummary
	Rules    []RuleResult
	Alerts   []AlertStatus
	Silences []SilenceStatus
	Owners   []OwnerStatus
	// SourceNotes lists why a source cannot be read yet, such as
	// "source not ready: missing <path>".
	SourceNotes []string

	// triageAccepting is whether a live triage receiver can take alerts when
	// the snapshot was read.
	triageAccepting bool
	quietCfg        QuietConfig
}

// sourceNotes asks a source whether it is ready.
func sourceNotes(src ObservationSource) []string {
	if nr, ok := src.(NotReadySource); ok {
		if msg := nr.NotReady(); msg != "" {
			return []string{msg}
		}
	}
	return nil
}

// TriageSummary counts episodes by triage state.
type TriageSummary struct {
	Untriaged int `json:"untriaged"`
	Triaging  int `json:"triaging"`
	Settled   int `json:"settled"`
	Escalated int `json:"escalated"`
}

// StatusSummary counts episodes by settlement state and active silences.
type StatusSummary struct {
	Unsettled int `json:"unsettled"`
	// LiveUnsettled counts unsettled episodes whose condition has not
	// cleared; HistoricalUnsettled counts the resolved ones that still await
	// settlement. They sum to Unsettled.
	LiveUnsettled        int           `json:"live_unsettled"`
	HistoricalUnsettled  int           `json:"historical_unsettled"`
	Uninvestigated       int           `json:"uninvestigated"`
	Investigating        int           `json:"investigating"`
	Investigated         int           `json:"investigated"`
	Settled              int           `json:"settled"`
	ActiveSilences       int           `json:"active_silences"`
	HistoricalDuplicates int           `json:"historical_duplicates,omitempty"`
	Triage               TriageSummary `json:"triage"`
}

// StatusOptions controls what ReadStatusWithOptions returns.
type StatusOptions struct {
	OnlyUnsettled bool
	// IncludeResolved lists resolved unsettled (historical) alerts too when
	// OnlyUnsettled is set; by default only live unsettled alerts are listed.
	IncludeResolved bool
	Recent          time.Duration
}

// SilenceStatus describes one active silence in watch_silences.
type SilenceStatus struct {
	SilenceID     string            `json:"silence_id"`
	RuleID        string            `json:"rule_id"`
	Vars          map[string]string `json:"vars"`
	ItemID        string            `json:"item_id"`
	By            string            `json:"by"`
	Until         string            `json:"until"`
	MatchedAlerts int               `json:"matched_alerts"`
}

type AlertTriageStatus struct {
	State       string `json:"state"`
	Outcome     string `json:"outcome,omitempty"`
	OutcomeKind string `json:"outcome_kind,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	ItemID      string `json:"item_id,omitempty"`
	Finding     string `json:"finding,omitempty"`
}

type AlertStatus struct {
	ID                   string             `json:"alert_id"`
	RuleID               string             `json:"rule_id"`
	Subject              string             `json:"subject"`
	State                string             `json:"state"`
	Severity             string             `json:"severity"`
	Opened               string             `json:"opened"`
	UnsettledAt          string             `json:"unsettled_at,omitempty"`
	Observed             int64              `json:"observed"`
	OccurrenceCount      int64              `json:"occurrence_count"`
	HistoricalDuplicates int                `json:"historical_duplicates,omitempty"`
	Vars                 map[string]string  `json:"vars"`
	Settlement           string             `json:"settlement,omitempty"`
	UnsettledFor         string             `json:"unsettled_for,omitempty"`
	Outcome              string             `json:"outcome,omitempty"`
	SettledBy            string             `json:"settled_by,omitempty"`
	SettledRepo          string             `json:"settled_repo,omitempty"`
	SettledCommit        string             `json:"settled_commit,omitempty"`
	SettledRef           string             `json:"settled_ref,omitempty"`
	SettledReason        string             `json:"settled_reason,omitempty"`
	EscalatedTo          string             `json:"escalated_to,omitempty"`
	EscalationRung       int                `json:"escalation_rung,omitempty"`
	EscalationReason     string             `json:"escalation_reason,omitempty"`
	By                   *string            `json:"by,omitempty"`
	Until                string             `json:"until,omitempty"`
	ItemID               *string            `json:"item_id,omitempty"`
	LinkedItemID         string             `json:"linked_item_id,omitempty"`
	LinkedItemState      string             `json:"linked_item_state,omitempty"`
	QuietActive          bool               `json:"quiet_active,omitempty"`
	QuietReason          string             `json:"quiet_reason,omitempty"`
	QuietWakeCause       string             `json:"quiet_wake_cause,omitempty"`
	Triage               *AlertTriageStatus `json:"triage,omitempty"`
	// NextTaker is who is expected to take this unsettled alert next:
	// "triage", "operator-session", "owner" or the rule's receiver.
	NextTaker string `json:"next_taker,omitempty"`
}

type OwnerStatus struct {
	Owner    string  `json:"owner"`
	Attached bool    `json:"attached"`
	Since    *string `json:"since"`
	LastWait *string `json:"last_wait"`
	Pending  int     `json:"pending"`
}

// ReadStatus reads existing watch rows without migrating the store or writing
// attachment files. attached queries the kernel for each stored owner.
func (e Evaluator) ReadStatus(ctx context.Context, attached func(string) (bool, error)) (Status, error) {
	return e.ReadStatusWithOptions(ctx, attached, StatusOptions{})
}

// ReadStatusWithOptions reads existing watch rows without migrating the store
// or writing attachment files. When opts.OnlyUnsettled is true, Alerts contains
// every episode whose settlement_state is not settled (including resolved ones).
func (e Evaluator) ReadStatusWithOptions(ctx context.Context, attached func(string) (bool, error), opts StatusOptions) (Status, error) {
	now := e.now()
	if e.State != nil {
		return e.readStateStatus(ctx, attached, opts, now)
	}
	if e.watchState() == nil {
		if e.Source == nil {
			return Status{}, fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		var results []RuleResult
		if !opts.OnlyUnsettled && opts.Recent == 0 {
			if err := requireRoot(e.Root, e.Rules); err != nil {
				return Status{}, err
			}
			var err error
			results, err = e.RuleResults(ctx)
			if err != nil {
				return Status{}, err
			}
		}
		s := Status{Rules: results, Alerts: []AlertStatus{}, Silences: []SilenceStatus{}, Owners: []OwnerStatus{}, SourceNotes: sourceNotes(e.Source)}
		s.triageAccepting = e.triageAccepting()
		e.mem.readStatusInto(&s, e.Rules, opts)
		s.markNextTaker(e.Rules)
		for i := range s.Owners {
			owner := &s.Owners[i]
			var err error
			owner.Attached, err = attached(owner.Owner)
			if err != nil {
				return Status{}, err
			}
			if !owner.Attached {
				owner.Since = nil
			}
		}
		return s, nil
	}
	if opts.OnlyUnsettled || opts.Recent > 0 {
		s := Status{Alerts: []AlertStatus{}, Silences: []SilenceStatus{}, Owners: []OwnerStatus{}, triageAccepting: e.triageAccepting(), quietCfg: e.quietConfig()}
		if err := e.Store.ReadTx(ctx, func(rd *store.Reader) error {
			rules, _, err := readEffectiveRules(rd, e.Rules)
			if err != nil {
				return err
			}
			return s.readRows(rd, rules, now, opts)
		}); err != nil {
			return Status{}, err
		}
		return s.markAttached(attached)
	}
	var rules []Rule
	var charterName string
	if err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		var err error
		rules, _, err = e.effective(rd)
		if err == nil {
			charterName = charterNameForReader(rd)
		}
		return err
	}); err != nil {
		return Status{}, err
	}
	s := Status{Alerts: []AlertStatus{}, Silences: []SilenceStatus{}, Owners: []OwnerStatus{}, triageAccepting: e.triageAccepting(), quietCfg: e.quietConfig()}
	err := e.readEvaluation(ctx, rules, charterName, func(rd *store.Reader, results []RuleResult) error {
		s.Rules = results
		return s.readRows(rd, rules, now, opts)
	})
	if err != nil {
		return Status{}, err
	}
	return s.markAttached(attached)
}

// readStateStatus reads a standalone state's status: rule results derived
// from the source over one snapshot, then the state's rows. It never writes.
func (e Evaluator) readStateStatus(ctx context.Context, attached func(string) (bool, error), opts StatusOptions, now time.Time) (Status, error) {
	var charterName string
	if e.Store != nil {
		_ = e.Store.ReadTx(ctx, func(rd *store.Reader) error {
			charterName = charterNameForReader(rd)
			return nil
		})
	}
	if opts.OnlyUnsettled || opts.Recent > 0 {
		s := Status{Alerts: []AlertStatus{}, Silences: []SilenceStatus{}, Owners: []OwnerStatus{}, SourceNotes: sourceNotes(e.Source), triageAccepting: e.triageAccepting(), quietCfg: e.quietConfig()}
		if err := e.State.ReadState(ctx, func(rd StateReader) error {
			rules, _, err := readEffectiveRules(rd, e.Rules)
			if err != nil {
				return err
			}
			rules = rulesInCharterScope(rules, charterName)
			return s.readRows(rd, rules, now, opts)
		}); err != nil {
			return Status{}, err
		}
		return s.markAttached(attached)
	}
	var rules []Rule
	if err := e.State.ReadState(ctx, func(rd StateReader) error {
		var err error
		rules, _, err = readEffectiveRules(rd, e.Rules)
		if err == nil {
			err = requireRoot(e.Root, rulesInCharterScope(rules, charterName))
		}
		return err
	}); err != nil {
		return Status{}, err
	}
	inScope := rulesInCharterScope(rules, charterName)
	inScopeID := make(map[string]bool, len(inScope))
	for _, r := range inScope {
		inScopeID[r.ID] = true
	}
	var evalRules []Rule
	for _, r := range rules {
		if inScopeID[r.ID] {
			evalRules = append(evalRules, r)
		}
	}
	inScopeResults, err := e.stateRuleResults(ctx, evalRules)
	if err != nil {
		return Status{}, err
	}
	byID := make(map[string]RuleResult, len(inScopeResults))
	for _, res := range inScopeResults {
		byID[res.ID] = res
	}
	results := make([]RuleResult, 0, len(rules))
	for _, r := range rules {
		if res, ok := byID[r.ID]; ok {
			results = append(results, res)
		} else {
			results = append(results, RuleResult{ID: r.ID, GroupBy: r.When.GroupBy, Disabled: !r.Enabled, OutOfScope: charterName})
		}
	}
	s := Status{Rules: results, Alerts: []AlertStatus{}, Silences: []SilenceStatus{}, Owners: []OwnerStatus{}, SourceNotes: sourceNotes(e.Source), triageAccepting: e.triageAccepting(), quietCfg: e.quietConfig()}
	if err := e.State.ReadState(ctx, func(rd StateReader) error {
		return s.readRows(rd, rules, now, opts)
	}); err != nil {
		return Status{}, err
	}
	return s.markAttached(attached)
}

// readRows reads the alert, silence and owner rows of one snapshot.
func (s *Status) readRows(rd StateQuerier, rules []Rule, now time.Time, opts StatusOptions) error {
	hasAlerts, err := tableExists(rd, "alert_episodes")
	if err != nil {
		return err
	}
	if hasAlerts {
		if err := s.readSummary(rd); err != nil {
			return err
		}
		if err := s.readAlerts(rd, now, opts); err != nil {
			return err
		}
	}
	if err := s.readSilences(rd, hasAlerts); err != nil {
		return err
	}
	s.markNextTaker(rules)
	hasOwners, err := tableExists(rd, noticeTables(rd).Delivery)
	if err != nil || !hasOwners {
		return err
	}
	return s.readOwners(rd, rules, hasAlerts)
}

// markAttached asks attached about every stored owner.
func (s Status) markAttached(attached func(string) (bool, error)) (Status, error) {
	var err error
	for i := range s.Owners {
		owner := &s.Owners[i]
		owner.Attached, err = attached(owner.Owner)
		if err != nil {
			return Status{}, err
		}
		if !owner.Attached {
			owner.Since = nil
		}
	}
	return s, nil
}

func charterNameForReader(rd StateQuerier) string {
	return charterNameForReaderWith(rd, nil)
}

func charterNameForReaderWith(rd StateQuerier, cache *evalCache) string {
	srd := storeReaderOf(rd)
	if srd == nil {
		return ""
	}
	if cache != nil {
		var raw string
		err := srd.QueryRow(`SELECT value FROM meta WHERE key = 'definition'`).Scan(&raw)
		if err == nil && cache.charterLoaded && !cache.charterMissing && raw == cache.charterRaw {
			return cache.charterName
		}
		if errors.Is(err, sql.ErrNoRows) && cache.charterLoaded && cache.charterMissing {
			return cache.charterName
		}
		rec, defErr := definition.ForReader(srd)
		if defErr != nil {
			return ""
		}
		if err == nil {
			cache.charterLoaded = true
			cache.charterMissing = false
			cache.charterRaw = raw
			cache.charterName = rec.Parsed.Name
		} else if errors.Is(err, sql.ErrNoRows) {
			cache.charterLoaded = true
			cache.charterMissing = true
			cache.charterRaw = ""
			cache.charterName = rec.Parsed.Name
		}
		return rec.Parsed.Name
	}
	rec, err := definition.ForReader(srd)
	if err != nil {
		return ""
	}
	return rec.Parsed.Name
}

func rulesInCharterScope(rules []Rule, charterName string) []Rule {
	if charterName == "" {
		return rules
	}
	out := make([]Rule, 0, len(rules))
	for _, r := range rules {
		if name := namedScope(r.Scope, "charter:"); name != "" && name != charterName {
			continue
		}
		out = append(out, r)
	}
	return out
}

// ErrRootRequired marks a rule that reads repository refs but was given no --root.
var ErrRootRequired = errors.New("root required")

func requireRoot(root string, rules []Rule) error {
	if root == "" {
		for _, r := range rules {
			if r.Enabled && len(r.refs()) != 0 {
				return fmt.Errorf("rule %s requires --root: %w", r.ID, ErrRootRequired)
			}
		}
	}
	return nil
}

func statusTime(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }

type alertEpisodeColKey string

func alertEpisodesHasColumn(rd StateQuerier, name string) (bool, error) {
	if sp, ok := rd.(schemaCacheProvider); ok {
		return sp.schemaCache().tableHasColumn(rd, "alert_episodes", name)
	}
	v, err := readOnce(rd, alertEpisodeColKey(name), func() (any, error) {
		var ok bool
		err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('alert_episodes') WHERE name = ?)`, name).Scan(&ok)
		return ok, err
	})
	if err != nil {
		return false, err
	}
	return v.(bool), nil
}

func formatDurationCompact(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSec := int64(d / time.Second)
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	days := totalSec / 86400
	hours := (totalSec % 86400) / 3600
	mins := (totalSec % 3600) / 60
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%dd%dh", days, hours)
	case days > 0:
		return fmt.Sprintf("%dd", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%dh%dm", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

func (s *Status) readSummary(rd StateQuerier) error {
	hasSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
	if err != nil {
		return err
	}
	if !hasSettlement {
		rows, err := rd.Query(`SELECT state, COUNT(*) FROM alert_episodes GROUP BY state`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var state string
			var n int
			if err := rows.Scan(&state, &n); err != nil {
				return err
			}
			if state == "resolved" {
				s.Summary.Settled += n
				s.Summary.Triage.Settled += n
			} else {
				s.Summary.Uninvestigated += n
				s.Summary.Unsettled += n
				s.Summary.LiveUnsettled += n
				s.Summary.Triage.Untriaged += n
			}
		}
		return rows.Err()
	}
	rows, err := rd.Query(`SELECT COALESCE(NULLIF(settlement_state, ''), 'uninvestigated'), state = 'resolved', COUNT(*) FROM alert_episodes GROUP BY 1, 2`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sst string
		var resolved bool
		var n int
		if err := rows.Scan(&sst, &resolved, &n); err != nil {
			return err
		}
		if sst != "settled" {
			if resolved {
				s.Summary.HistoricalUnsettled += n
			} else {
				s.Summary.LiveUnsettled += n
			}
		}
		switch sst {
		case "settled":
			s.Summary.Settled += n
		case "investigating":
			s.Summary.Investigating += n
			s.Summary.Unsettled += n
		case "investigated":
			s.Summary.Investigated += n
			s.Summary.Unsettled += n
		default:
			s.Summary.Uninvestigated += n
			s.Summary.Unsettled += n
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	hasTriage, err := hasTriageColumns(rd)
	if err != nil {
		return err
	}
	if !hasTriage {
		s.Summary.Triage.Untriaged = s.Summary.Unsettled
		s.Summary.Triage.Settled = s.Summary.Settled
		return nil
	}
	tRows, err := rd.Query(`SELECT COALESCE(NULLIF(triage_state, ''), 'untriaged'), COUNT(*) FROM alert_episodes GROUP BY 1`)
	if err != nil {
		return err
	}
	defer tRows.Close()
	for tRows.Next() {
		var tst string
		var n int
		if err := tRows.Scan(&tst, &n); err != nil {
			return err
		}
		switch tst {
		case "triaging":
			s.Summary.Triage.Triaging += n
		case "settled":
			s.Summary.Triage.Settled += n
		case "escalated":
			s.Summary.Triage.Escalated += n
		default:
			s.Summary.Triage.Untriaged += n
		}
	}
	return tRows.Err()
}

func (s *Status) readSilences(rd StateQuerier, hasAlerts bool) error {
	hasSilences, err := tableExists(rd, "watch_silences")
	if err != nil || !hasSilences {
		return err
	}
	matchedExpr := "0"
	if hasAlerts {
		hasSilenceID, err := alertEpisodesHasColumn(rd, "silence_id")
		if err != nil {
			return err
		}
		if hasSilenceID {
			matchedExpr = "(SELECT COUNT(*) FROM alert_episodes a WHERE a.silence_id = s.silence_id)"
		}
	}
	rows, err := rd.Query(`SELECT s.silence_id, s.rule_id, s.vars_json, s.tracking_item_id, s.created_by, s.silence_until_ms, s.silence_on_fingerprint, ` + matchedExpr + `
		FROM watch_silences s
		WHERE s.lifted_at IS NULL
		ORDER BY s.created_at, s.silence_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sil SilenceStatus
		var rawVars string
		var untilMs sql.NullInt64
		var untilFP sql.NullString
		if err := rows.Scan(&sil.SilenceID, &sil.RuleID, &rawVars, &sil.ItemID, &sil.By, &untilMs, &untilFP, &sil.MatchedAlerts); err != nil {
			return err
		}
		sil.Vars = decodeVariablesJSON(rawVars)
		if untilMs.Valid {
			sil.Until = statusTime(untilMs.Int64)
		} else {
			sil.Until = "change"
		}
		s.Silences = append(s.Silences, sil)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.Summary.ActiveSilences = len(s.Silences)
	return nil
}

func (s *Status) readAlerts(rd StateQuerier, now time.Time, opts StatusOptions) error {
	hasTracking, err := alertEpisodesHasColumn(rd, "tracking_item_id")
	if err != nil {
		return err
	}
	hasVars, err := alertEpisodesHasColumn(rd, "variables_json")
	if err != nil {
		return err
	}
	hasSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
	if err != nil {
		return err
	}
	hasEscalated, err := alertEpisodesHasColumn(rd, "escalated_to")
	if err != nil {
		return err
	}
	hasEscRung, err := alertEpisodesHasColumn(rd, "escalation_rung")
	if err != nil {
		return err
	}
	hasEscReason, err := alertEpisodesHasColumn(rd, "escalation_reason")
	if err != nil {
		return err
	}
	hasExternal, err := hasExternalSettleColumns(rd)
	if err != nil {
		return err
	}
	hasExternal = hasExternal && hasSettlement
	hasSettledBy, err := alertEpisodesHasColumn(rd, "settled_by")
	if err != nil {
		return err
	}
	hasExternal = hasExternal && hasSettledBy
	hasTriage, err := hasTriageColumns(rd)
	if err != nil {
		return err
	}
	if opts.Recent > 0 && !hasTriage {
		return nil
	}
	hasUnsettledAt, err := alertEpisodesHasColumn(rd, "unsettled_at")
	if err != nil {
		return err
	}
	hasOccurrence, err := alertEpisodesHasColumn(rd, "occurrence_count")
	if err != nil {
		return err
	}
	hasQuietWake, err := alertEpisodesHasColumn(rd, "quiet_wake_cause")
	if err != nil {
		return err
	}
	hasItems, err := s.quietCfg.hasItemsTable(rd)
	if err != nil {
		return err
	}
	type ruleSubj struct{ ruleID, subject string }
	dupCounts := map[ruleSubj]int{}
	if hasSettlement && opts.Recent == 0 {
		dupRows, err := rd.Query(`SELECT rule_id, subject_key, COUNT(*) - 1 FROM alert_episodes WHERE settlement_state<>'settled' GROUP BY rule_id, subject_key HAVING COUNT(*) > 1`)
		if err != nil {
			return err
		}
		for dupRows.Next() {
			var rID, subj string
			var n int
			if err := dupRows.Scan(&rID, &subj, &n); err != nil {
				dupRows.Close()
				return err
			}
			dupCounts[ruleSubj{rID, subj}] = n
			s.Summary.HistoricalDuplicates += n
		}
		if err := dupRows.Err(); err != nil {
			dupRows.Close()
			return err
		}
		dupRows.Close()
	}
	cols := "alert_id, rule_id, subject_key, episode_num, state, severity, opened_at, observation_count, acked_by, silence_until_ms"
	if hasOccurrence {
		cols += ", COALESCE(occurrence_count, 1)"
	}
	if hasUnsettledAt {
		cols += ", COALESCE(unsettled_at, opened_at)"
	}
	if hasTracking {
		cols += ", tracking_item_id"
	}
	if hasVars {
		cols += ", variables_json"
	}
	if hasSettlement {
		cols += ", COALESCE(NULLIF(settlement_state, ''), 'uninvestigated'), COALESCE(outcome, ''), COALESCE(settled_by, '')"
	}
	if hasEscalated {
		cols += ", COALESCE(escalated_to, '')"
	}
	if hasEscRung {
		cols += ", COALESCE(escalation_rung, 0)"
	}
	if hasEscReason {
		cols += ", COALESCE(escalation_reason, '')"
	}
	if hasExternal {
		cols += ", COALESCE(settled_repo, ''), COALESCE(settled_commit, ''), COALESCE(settled_ref, ''), COALESCE(settled_reason, '')"
	}
	if hasTriage {
		cols += ", COALESCE(NULLIF(triage_state, ''), 'untriaged'), COALESCE(triage_outcome, ''), COALESCE(triage_outcome_kind, ''), COALESCE(triage_run_id, ''), COALESCE(triage_finding, '')"
	}
	if hasQuietWake {
		cols += ", COALESCE(quiet_wake_cause, '')"
	}
	var where string
	var args []any
	if opts.Recent > 0 {
		cutoff := now.Add(-opts.Recent).UnixMilli()
		where = "state='resolved' AND opened_at>=? AND triaged_at IS NOT NULL AND triaged_at>=? AND resolved_at IS NOT NULL AND resolved_at>=?"
		args = append(args, cutoff, cutoff, cutoff)
		if opts.OnlyUnsettled && hasSettlement {
			where += " AND COALESCE(NULLIF(settlement_state, ''), 'uninvestigated')<>'settled'"
		}
	} else {
		where = "state<>'resolved'"
		if opts.OnlyUnsettled {
			if hasSettlement {
				where = "settlement_state<>'settled'"
				if !opts.IncludeResolved {
					where += " AND state<>'resolved'"
				}
			}
		}
	}
	rows, err := rd.Query(`SELECT `+cols+` FROM alert_episodes WHERE `+where+` ORDER BY opened_seq, alert_id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	type scannedAlert struct {
		alert      AlertStatus
		episodeNum int64
	}
	var scanned []scannedAlert
	for rows.Next() {
		var alert AlertStatus
		var epNum int64
		var opened, unsettled int64
		var until sql.NullInt64
		var by, itemID *string
		var rawVars sql.NullString
		var settlement, settledOutcome, settledBy, escalated string
		var triageState, triageOutcome, triageOutcomeKind, triageRunID, triageFinding string
		dest := []any{&alert.ID, &alert.RuleID, &alert.Subject, &epNum, &alert.State, &alert.Severity, &opened, &alert.Observed, &by, &until}
		if hasOccurrence {
			dest = append(dest, &alert.OccurrenceCount)
		} else {
			alert.OccurrenceCount = 1
		}
		if hasUnsettledAt {
			dest = append(dest, &unsettled)
		}
		if hasTracking {
			dest = append(dest, &itemID)
		}
		if hasVars {
			dest = append(dest, &rawVars)
		}
		if hasSettlement {
			dest = append(dest, &settlement, &settledOutcome, &settledBy)
		}
		if hasEscalated {
			dest = append(dest, &escalated)
		}
		if hasEscRung {
			dest = append(dest, &alert.EscalationRung)
		}
		if hasEscReason {
			dest = append(dest, &alert.EscalationReason)
		}
		var ext struct{ repo, commit, ref, reason string }
		if hasExternal {
			dest = append(dest, &ext.repo, &ext.commit, &ext.ref, &ext.reason)
		}
		if hasTriage {
			dest = append(dest, &triageState, &triageOutcome, &triageOutcomeKind, &triageRunID, &triageFinding)
		}
		if hasQuietWake {
			dest = append(dest, &alert.QuietWakeCause)
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		alert.Opened = statusTime(opened)
		if hasVars {
			alert.Vars = decodeVariablesJSON(rawVars.String)
		} else {
			alert.Vars = map[string]string{}
		}
		if hasSettlement {
			alert.Settlement = settlement
		} else if alert.State == "resolved" {
			alert.Settlement = "settled"
		} else {
			alert.Settlement = "uninvestigated"
		}
		if hasSettlement && alert.Settlement == "settled" {
			if hasExternal && settledOutcome == OutcomeExternalFix {
				alert.Outcome, alert.SettledBy = settledOutcome, settledBy
				alert.SettledRepo, alert.SettledCommit, alert.SettledRef, alert.SettledReason = ext.repo, ext.commit, ext.ref, ext.reason
			} else if settledOutcome == OutcomeNoChange {
				alert.Outcome, alert.SettledBy = settledOutcome, settledBy
			}
		}
		if alert.Settlement != "settled" {
			unsettledAt := opened
			if hasUnsettledAt {
				unsettledAt = unsettled
			}
			alert.UnsettledAt = statusTime(unsettledAt)
			alert.UnsettledFor = formatDurationCompact(now.Sub(time.UnixMilli(unsettledAt)))
		}
		if hasEscalated && escalated != "" {
			alert.EscalatedTo = escalated
		}
		switch alert.State {
		case "acknowledged":
			alert.By = by
		case "silenced":
			alert.Until = "change"
			if until.Valid {
				alert.Until = statusTime(until.Int64)
			}
		}
		if itemID != nil {
			alert.ItemID = itemID
		}
		if hasTriage {
			t := &AlertTriageStatus{
				State:       triageState,
				Outcome:     triageOutcome,
				OutcomeKind: triageOutcomeKind,
				RunID:       triageRunID,
				Finding:     triageFinding,
			}
			if itemID != nil {
				t.ItemID = *itemID
			}
			alert.Triage = t
		}
		if d := dupCounts[ruleSubj{alert.RuleID, alert.Subject}]; d > 0 {
			alert.HistoricalDuplicates = d
		}
		scanned = append(scanned, scannedAlert{alert: alert, episodeNum: epNum})
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if opts.OnlyUnsettled && opts.Recent == 0 && len(dupCounts) > 0 {
		maxEp := map[ruleSubj]int64{}
		for _, item := range scanned {
			k := ruleSubj{item.alert.RuleID, item.alert.Subject}
			if item.episodeNum > maxEp[k] {
				maxEp[k] = item.episodeNum
			}
		}
		for _, item := range scanned {
			k := ruleSubj{item.alert.RuleID, item.alert.Subject}
			if dupCounts[k] > 0 && item.alert.State == "resolved" && item.episodeNum < maxEp[k] {
				continue
			}
			s.Alerts = append(s.Alerts, item.alert)
		}
	} else {
		for _, item := range scanned {
			s.Alerts = append(s.Alerts, item.alert)
		}
	}
	rows.Close()
	for i := range s.Alerts {
		a := &s.Alerts[i]
		trackingID := ""
		if a.ItemID != nil {
			trackingID = *a.ItemID
		}
		govItemID, err := governingFixItemID(rd, a.ID, trackingID)
		if err != nil {
			return err
		}
		if govItemID == "" {
			continue
		}
		a.LinkedItemID = govItemID
		if !hasItems {
			continue
		}
		qItem, activeLease, lastActivityAt, err := s.quietCfg.readItemInfo(rd, govItemID, now)
		if err != nil {
			return err
		}
		if qItem.Exists {
			a.LinkedItemState = qItem.State
		} else if qItem.ItemID != "" {
			a.LinkedItemState = "missing"
		}
		dec := evaluateItemQuietState(qItem, activeLease, lastActivityAt, QuietEpisode{
			AlertID:         a.ID,
			State:           a.State,
			SettlementState: a.Settlement,
			QuietWakeCause:  a.QuietWakeCause,
			ConditionFiring: a.State == "open",
		}, now, s.quietCfg)
		if dec.QuietActive {
			a.QuietActive = true
			a.QuietReason = dec.QuietReason
		}
	}
	return nil
}

func (s *Status) readOwners(rd StateQuerier, rules []Rule, hasAlerts bool) error {
	t := noticeTables(rd)
	rows, err := rd.Query(`SELECT owner_handle, waiting_since, last_wait_at FROM ` + t.Delivery + ` ORDER BY owner_handle`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var owner OwnerStatus
		var since, last sql.NullInt64
		if err := rows.Scan(&owner.Owner, &since, &last); err != nil {
			return err
		}
		if since.Valid {
			v := statusTime(since.Int64)
			owner.Since = &v
		}
		if last.Valid {
			v := statusTime(last.Int64)
			owner.LastWait = &v
		}
		s.Owners = append(s.Owners, owner)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if hasAlerts {
		for i := range s.Owners {
			if err := s.Owners[i].readPending(rd, rules, s.triageAccepting); err != nil {
				return err
			}
		}
	}
	return nil
}

func (owner *OwnerStatus) readPending(rd StateQuerier, rules []Rule, triageAccepting bool) error {
	t := noticeTables(rd)
	matched := rulesForOwnerWithFallback(owner.Owner, rules, triageAccepting)
	triageOwner := isTriageOwner(owner.Owner)
	acceptsEscalations := ownerAcceptsEscalations(owner.Owner)
	hasSettlement, err := alertEpisodesHasColumn(rd, "settlement_state")
	if err != nil {
		return err
	}
	hasActiveTriage, err := alertEpisodesHasColumn(rd, "active_triage_run_id")
	if err != nil {
		return err
	}
	hasEscalated, err := alertEpisodesHasColumn(rd, "escalated_to")
	if err != nil {
		return err
	}
	hasEscRung, err := alertEpisodesHasColumn(rd, "escalation_rung")
	if err != nil {
		return err
	}
	hasTriageState, err := alertEpisodesHasColumn(rd, "triage_state")
	if err != nil {
		return err
	}
	settlementExpr := "'uninvestigated'"
	if hasSettlement {
		settlementExpr = "COALESCE(NULLIF(a.settlement_state, ''), 'uninvestigated')"
	}
	activeTriageExpr := "''"
	if hasActiveTriage {
		activeTriageExpr = "COALESCE(a.active_triage_run_id, '')"
	}
	escalatedExpr := "''"
	if hasEscalated {
		escalatedExpr = "COALESCE(a.escalated_to, '')"
	}
	rungExpr := "0"
	if hasEscRung {
		rungExpr = "COALESCE(a.escalation_rung, 0)"
	}
	triageStateExpr := "'untriaged'"
	if hasTriageState {
		triageStateExpr = "COALESCE(NULLIF(a.triage_state, ''), 'untriaged')"
	}
	rows, err := rd.Query(`WITH latest_notice AS (
      SELECT n.object_id AS alert_id, MAX(n.seq) AS seq
      FROM `+t.Events+` n
      WHERE n.kind IN (?,?,?)
        AND n.seq > COALESCE((SELECT seen_seq FROM `+t.Delivery+` WHERE owner_handle=?),0)
        AND n.object_id IS NOT NULL
      GROUP BY n.object_id
   )
   SELECT v.kind,a.rule_id,a.state,`+settlementExpr+`,`+activeTriageExpr+`,`+escalatedExpr+`,`+rungExpr+`,`+triageStateExpr+`
   FROM latest_notice m
   JOIN alert_episodes a ON a.alert_id=m.alert_id
   JOIN `+t.Events+` v ON v.seq=m.seq`, openedKind, reopenedKind, escalatedKind, owner.Owner)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, ruleID, epState, settlement, activeRun, escalatedTo, triageState string
		var escRung int
		if err := rows.Scan(&kind, &ruleID, &epState, &settlement, &activeRun, &escalatedTo, &escRung, &triageState); err != nil {
			return err
		}
		if kind == escalatedKind {
			ownerEscalation := escalatedTo == "owner" && (owner.Owner == "operator-session" || owner.Owner == "owner")
			if acceptsEscalations && (escalatedTo != "owner" || ownerEscalation) && !(escRung == 1 && escalatedTo == "") &&
				(escRung < 2 || (epState == "open" && settlement != "settled" && (ownerEscalation || receiverMatchesOwner(escalatedTo, owner.Owner)))) {
				owner.Pending++
			}
			continue
		}
		if triageOwner {
			if triageState != "untriaged" || settlement == "settled" || activeRun != "" || escalatedTo != "" {
				continue
			}
			if epState != "open" && !(epState == "resolved" && settlement == "uninvestigated") {
				continue
			}
		} else {
			if epState != "open" || settlement == "settled" || activeRun != "" || escalatedTo == "owner" || (escRung == 1 && escalatedTo == "") {
				continue
			}
		}
		if matched[ruleID] {
			owner.Pending++
		}
	}
	return rows.Err()
}

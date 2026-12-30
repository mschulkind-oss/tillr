package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

const (
	acknowledgedKind = "watch.alert.acknowledged"
	trackedKind      = "watch.alert.tracked"
	silencedKind     = "watch.alert.silenced"
	reopenedKind     = "watch.alert.reopened"
	investigatedKind = "watch.alert.investigated"
	settledKind      = "watch.alert.settled"
)

// ErrAlertNotFound reports that no episode has the given alert ID.
var ErrAlertNotFound = watchlinks.ErrAlertNotFound

// ErrInvestigationRequired reports that settle was attempted without a recorded
// investigation or inline cause and evidence.
var ErrInvestigationRequired = errors.New("investigation required before settlement")

// SettleOptions configures Evaluator.Settle.
type SettleOptions struct {
	By       string
	Outcome  string // "fix-rule" | "fix-fault" | "external-fix" | "no-change"
	ItemID   string
	LinkKind string // optional: "filed" | "linked"
	Cause    string // optional inline investigation cause (required for no-change)
	Evidence string // optional inline investigation evidence (required for no-change)

	// External-fix fields (D-AW14): either Repo and Commit, or Ref, plus Reason.
	Repo   string
	Commit string
	Ref    string
	Reason string
}

// OutcomeExternalFix settles an episode whose fix landed outside the store.
const OutcomeExternalFix = "external-fix"

// OutcomeNoChange settles an investigated episode whose established cause
// requires neither a rule edit nor a code fix (TILLR-13).
const OutcomeNoChange = "no-change"

var externalSettleColumnNames = []string{"settled_repo", "settled_commit", "settled_ref", "settled_reason"}

func hasExternalSettleColumns(rd StateQuerier) (bool, error) {
	for _, col := range externalSettleColumnNames {
		ok, err := alertEpisodesHasColumn(rd, col)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

// appendExternalSettleResetSets adds the assignments that clear a recorded
// external-fix settlement when the store has the columns.
func appendExternalSettleResetSets(rd StateQuerier, sets []string) ([]string, error) {
	has, err := hasExternalSettleColumns(rd)
	if err != nil {
		return nil, err
	}
	if has {
		sets = append(sets, "settled_repo=NULL", "settled_commit=NULL", "settled_ref=NULL", "settled_reason=NULL")
	}
	return sets, nil
}

func clearExternalSettle(tx StateWriter, id string) error {
	sets, err := appendExternalSettleResetSets(tx, nil)
	if err != nil || len(sets) == 0 {
		return err
	}
	_, err = tx.Exec(`UPDATE alert_episodes SET `+strings.Join(sets, ",")+` WHERE alert_id=?`, id)
	return err
}

// externalTarget renders the external fix as "<repo>@<commit>" or the free-text reference.
func externalTarget(repo, commit, ref string) string {
	if strings.TrimSpace(ref) != "" {
		return ref
	}
	return repo + "@" + commit
}

// ExternalTarget renders the settle options' external fix for display.
func (o SettleOptions) ExternalTarget() string {
	return externalTarget(o.Repo, o.Commit, o.Ref)
}

var settlementColumnNames = []string{
	"settlement_state",
	"investigated_by",
	"investigated_at",
	"investigation_cause",
	"investigation_evidence",
	"outcome",
	"item_link_kind",
	"settled_by",
	"settled_at",
	"settled_seq",
	"settled_fingerprint",
	"settled_lag_pair",
	"reopen_count_for_item",
}

func hasSettlementColumns(rd StateQuerier) (bool, error) {
	for _, col := range settlementColumnNames {
		ok, err := alertEpisodesHasColumn(rd, col)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

type episodeAction struct {
	state, fingerprint    string
	openedSeq             int64
	lastObservedSeq       int64
	ackedBy               sql.NullString
	ackedNote             sql.NullString
	trackingItemID        sql.NullString
	trackedLagPair        sql.NullString
	settlementState       string
	outcome               sql.NullString
	settledBy             sql.NullString
	investigationCause    sql.NullString
	investigationEvidence sql.NullString
	settledRepo           sql.NullString
	settledCommit         sql.NullString
	settledRef            sql.NullString
	settledReason         sql.NullString
	hasExternalCols       bool
	hasTrackingCol        bool
	hasLagPairCol         bool
	hasAckCols            bool
	hasSettlementCols     bool
	payload               map[string]any
}

func (a episodeAction) refuse(id string) error {
	if a.state == "acknowledged" {
		msg := fmt.Sprintf("alert %s is acknowledged", id)
		if a.ackedBy.Valid && a.ackedBy.String != "" {
			msg += " by " + a.ackedBy.String
		}
		if a.trackingItemID.Valid && a.trackingItemID.String != "" {
			msg += fmt.Sprintf(" (tracked by %s)", a.trackingItemID.String)
		}
		return errors.New(msg)
	}
	if a.state == "silenced" && a.ackedBy.Valid && a.ackedBy.String != "" {
		return fmt.Errorf("alert %s is silenced (acknowledged by %s)", id, a.ackedBy.String)
	}
	return fmt.Errorf("alert %s is %s", id, a.state)
}

func (e Evaluator) validateSettleItem(ctx context.Context, rd StateQuerier, a episodeAction, id string, opts SettleOptions) error {
	if opts.Outcome == OutcomeExternalFix || opts.Outcome == OutcomeNoChange {
		return nil
	}
	if e.Store != nil && e.State != nil {
		return e.Store.ReadTx(ctx, func(srd *store.Reader) error {
			return validateStoreSettleItem(srd, a, id, opts)
		})
	}
	return validateStoreSettleItem(rd, a, id, opts)
}

func validateStoreSettleItem(rd StateQuerier, a episodeAction, id string, opts SettleOptions) error {
	if opts.Outcome == OutcomeExternalFix || opts.Outcome == OutcomeNoChange {
		return nil
	}
	if strings.TrimSpace(opts.ItemID) == "" && isGlobalUnlinkedEpisode(rd, a, id) {
		return nil
	}
	itemID := opts.ItemID
	srd := storeReaderOf(rd)
	if srd == nil {
		// A standalone state file has no items table: any non-empty external
		// reference settles (D-AW10).
		return nil
	}
	ir := currentItemTableReader()
	if ir == nil {
		return nil
	}
	hasItems, err := ir.HasItemsTable(rd)
	if err != nil {
		return err
	}
	if !hasItems {
		// Standalone watch store without an items table accepts any non-empty reference (D-AW10).
		return nil
	}
	rec, err := definition.ForReader(srd)
	if err != nil {
		return fmt.Errorf("%w: %w", a.refuse(id), err)
	}
	return validateStoreSettleItemWithItems(rd, a, id, itemID, rec.Parsed)
}

func closedSettleItemError(a episodeAction, id, itemID, state string) error {
	return fmt.Errorf("%w: item %s is %s; cannot settle fix-rule or fix-fault with a closed item — file a new item, or if closing %s ended the condition run: tillr watch settle %s --by <actor> --outcome external-fix --ref %s --reason <text>", a.refuse(id), itemID, state, itemID, id, itemID)
}

// staleSettleItemError refuses a finished item that ended before the alert opened.
// It names the external-fix alternative, because the item may be finished
// elsewhere (for example resolved-elsewhere) while the condition still needs a settlement.
func staleSettleItemError(a episodeAction, id, itemID, state string, itemSeq int64) error {
	return fmt.Errorf("%w: item %s is %s before alert opened (seq %d <= opened seq %d); file a new item, or if the fix landed outside this store run: tillr watch settle %s --by <actor> --outcome external-fix --ref %s --reason <text>", a.refuse(id), itemID, state, itemSeq, a.openedSeq, id, itemID)
}

func validateStoreSettleItemWithItems(rd StateQuerier, a episodeAction, id, itemID string, d definition.Definition) error {
	ir := currentItemTableReader()
	if ir == nil {
		return nil
	}
	row, exists, err := ir.GetItem(rd, itemID)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("%w: item %s not found", a.refuse(id), itemID)
	}
	st := row.State
	kind := row.Kind
	itemSeq := row.EventSeq
	closedState := d.Closed
	isFinished := slices.Contains(d.AllFinished(), st.String)
	if lc, ok := d.LifecycleFor(kind.String); ok {
		closedState = lc.Closed
		isFinished = lc.IsFinished(st.String)
	}
	if st.String == closedState {
		return closedSettleItemError(a, id, itemID, st.String)
	}
	if isFinished {
		if itemSeq == 0 {
			hasEvents, err := tableExists(rd, "events")
			if err != nil {
				return err
			}
			if hasEvents {
				if err := rd.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE object_type = 'item' AND object_id = ?`, itemID).Scan(&itemSeq); err != nil {
					return err
				}
			}
		}
		linkedResolvedElsewhere := st.String == "resolved-elsewhere" && a.trackingItemID.Valid && a.trackingItemID.String == itemID
		// Telemetry-backed alerts store opened_seq with telemetrySeqOffset (1<<60), which is
		// disjoint from state.db item event_seq values and must not be compared numerically.
		if a.openedSeq < telemetrySeqOffset && itemSeq <= a.openedSeq && !linkedResolvedElsewhere {
			return staleSettleItemError(a, id, itemID, st.String, itemSeq)
		}
	}
	return nil
}

func ensureAckColumns(tx StateWriter, a episodeAction) error {
	if !a.hasLagPairCol {
		if _, err := tx.Exec(`ALTER TABLE alert_episodes ADD COLUMN tracked_lag_pair TEXT`); err != nil {
			return err
		}
	}
	if !a.hasAckCols {
		for _, col := range []struct{ name, decl string }{
			{"acked_seq", "INTEGER"},
			{"acked_fingerprint", "TEXT"},
			{"acked_lag_pair", "TEXT"},
		} {
			exists, err := alertEpisodesHasColumn(tx, col.name)
			if err != nil {
				return err
			}
			if !exists {
				if _, err := tx.Exec(fmt.Sprintf("ALTER TABLE alert_episodes ADD COLUMN %s %s", col.name, col.decl)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// NeedsAckMigration validates an ack operation read-only and reports whether
// alert_episodes exists without the single-instance ack or settlement columns so a
// CLI caller can upgrade via store.OpenMigrated only after all refusals pass.
func (e Evaluator) NeedsAckMigration(ctx context.Context, id, by string) (bool, error) {
	if e.Store == nil {
		return false, nil
	}
	var need bool
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		a, err := readEpisodeAction(rd, id)
		if err != nil {
			return err
		}
		if by == "" {
			return fmt.Errorf("%w: --by is required and must not be empty", a.refuse(id))
		}
		if _, err := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventAcknowledge, AcknowledgeInput{
			AlertID:           id,
			By:                by,
			HasSettlementCols: a.hasSettlementCols,
			SettlementState:   a.settlementState,
		}, episodeHandlers{}); err != nil {
			return a.refuse(id)
		}
		need = !a.hasAckCols || !a.hasLagPairCol || !a.hasSettlementCols
		return nil
	})
	return need, err
}

func isGlobalUnlinkedEpisode(rd StateQuerier, a episodeAction, id string) bool {
	subj, _ := a.payload["subject_key"].(string)
	if subj != "global" {
		return false
	}
	hasLinks, err := tableExists(rd, "alert_item_links")
	if err != nil || !hasLinks {
		return true
	}
	var count int
	if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE alert_id = ?`, id).Scan(&count); err != nil {
		return false
	}
	return count == 0
}

func validateInvestigationFields(a episodeAction, id, by, cause, evidence string) error {
	var probs []string
	if strings.TrimSpace(by) == "" {
		probs = append(probs, "--by is required and must not be empty")
	}
	trimmedCause := strings.TrimSpace(cause)
	if trimmedCause == "" {
		probs = append(probs, "--cause is required and must not be empty")
	} else if strings.EqualFold(trimmedCause, "unknown") {
		probs = append(probs, fmt.Sprintf("--cause must not be %q", "unknown"))
	}
	if strings.TrimSpace(evidence) == "" {
		probs = append(probs, "--evidence is required and must not be empty")
	}
	if len(probs) > 0 {
		return fmt.Errorf("%w: %s", a.refuse(id), strings.Join(probs, "; "))
	}
	return nil
}

// NeedsInvestigateMigration validates an investigate operation read-only and reports
// whether alert_episodes lacks the settlement columns.
func (e Evaluator) NeedsInvestigateMigration(ctx context.Context, id, by, cause, evidence string) (bool, error) {
	if e.Store == nil {
		return false, nil
	}
	var need bool
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		a, err := readEpisodeAction(rd, id)
		if err != nil {
			return err
		}
		if err := validateInvestigationFields(a, id, by, cause, evidence); err != nil {
			return err
		}
		if _, err := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventInvestigate, InvestigateInput{
			AlertID:         id,
			By:              by,
			Cause:           cause,
			Evidence:        evidence,
			SettlementState: a.settlementState,
		}, episodeHandlers{}); err != nil {
			if a.settlementState == "settled" {
				return fmt.Errorf("alert %s is already settled", id)
			}
			return a.refuse(id)
		}
		need = !a.hasSettlementCols
		return nil
	})
	return need, err
}

// NeedsSettleMigration validates a settle operation read-only and reports
// whether alert_episodes lacks the settlement or tracking columns.
func (e Evaluator) NeedsSettleMigration(ctx context.Context, id string, opts SettleOptions) (bool, error) {
	if e.Store == nil {
		return false, nil
	}
	var need bool
	err := e.watchState().ReadState(ctx, func(rd StateReader) error {
		a, err := readEpisodeAction(rd, id)
		if err != nil {
			return err
		}
		if err := validateSettleOptions(a, id, opts); err != nil {
			return err
		}
		if a.settlementState == "settled" {
			if err := checkSettleConflict(a, id, opts); err != nil {
				return err
			}
			need = !a.hasSettlementCols || !a.hasTrackingCol || !a.hasLagPairCol || (opts.Outcome == OutcomeExternalFix && !a.hasExternalCols)
			return nil
		}
		inline := opts.Cause != "" || opts.Evidence != ""
		if inline {
			if err := validateInvestigationFields(a, id, opts.By, opts.Cause, opts.Evidence); err != nil {
				return err
			}
		}
		if _, err := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventSettle, SettleInput{
			AlertID:           id,
			By:                opts.By,
			Outcome:           opts.Outcome,
			ItemID:            opts.ItemID,
			SettlementState:   a.settlementState,
			InlineInvestigate: inline,
		}, episodeHandlers{}); err != nil {
			return fmt.Errorf("%w: %s", ErrInvestigationRequired, a.refuse(id))
		}
		if err := e.validateSettleItem(ctx, rd, a, id, opts); err != nil {
			return err
		}
		need = !a.hasSettlementCols || !a.hasTrackingCol || !a.hasLagPairCol || (opts.Outcome == OutcomeExternalFix && !a.hasExternalCols)
		return nil
	})
	return need, err
}

func validateSettleOptions(a episodeAction, id string, opts SettleOptions) error {
	var probs []string
	if strings.TrimSpace(opts.By) == "" {
		probs = append(probs, "--by is required and must not be empty")
	}
	validOutcome := opts.Outcome == "fix-rule" || opts.Outcome == "fix-fault" || opts.Outcome == OutcomeExternalFix || opts.Outcome == OutcomeNoChange
	if !validOutcome {
		probs = append(probs, "--outcome must be fix-rule, fix-fault, external-fix, or no-change")
	}
	if len(probs) > 0 {
		return fmt.Errorf("%w: %s", a.refuse(id), strings.Join(probs, "; "))
	}
	if opts.Outcome == OutcomeExternalFix {
		return validateExternalSettleOptions(a, id, opts)
	}
	if opts.Outcome == OutcomeNoChange {
		if opts.ItemID != "" || opts.LinkKind != "" {
			return fmt.Errorf("%w: --item and --link-kind are not accepted with --outcome no-change", a.refuse(id))
		}
		if opts.Repo != "" || opts.Commit != "" || opts.Ref != "" || opts.Reason != "" {
			return fmt.Errorf("%w: --repo, --commit, --ref and --reason are only accepted with --outcome external-fix", a.refuse(id))
		}
		return validateInvestigationFields(a, id, opts.By, opts.Cause, opts.Evidence)
	}
	if opts.Repo != "" || opts.Commit != "" || opts.Ref != "" || opts.Reason != "" {
		return fmt.Errorf("%w: --repo, --commit, --ref and --reason are only accepted with --outcome external-fix", a.refuse(id))
	}
	subj, _ := a.payload["subject_key"].(string)
	if strings.TrimSpace(opts.ItemID) == "" && subj != "global" {
		probs = append(probs, "--item is required and must not be empty")
	}
	if opts.LinkKind != "" && opts.LinkKind != "filed" && opts.LinkKind != "linked" {
		probs = append(probs, "--link-kind must be filed or linked")
	}
	if len(probs) > 0 {
		return fmt.Errorf("%w: %s", a.refuse(id), strings.Join(probs, "; "))
	}
	return nil
}

func validateExternalSettleOptions(a episodeAction, id string, opts SettleOptions) error {
	var probs []string
	if opts.ItemID != "" || opts.LinkKind != "" {
		probs = append(probs, "--item and --link-kind are not accepted with --outcome external-fix")
	}
	reason := strings.TrimSpace(opts.Reason)
	if reason == "" {
		probs = append(probs, "--reason is required and must not be empty")
	} else if strings.EqualFold(reason, "unknown") {
		probs = append(probs, fmt.Sprintf("--reason must not be %q", "unknown"))
	}
	repo, commit, ref := strings.TrimSpace(opts.Repo), strings.TrimSpace(opts.Commit), strings.TrimSpace(opts.Ref)
	switch {
	case ref != "" && (repo != "" || commit != ""):
		probs = append(probs, "--ref cannot be combined with --repo or --commit")
	case ref != "":
	case repo == "" && commit == "":
		probs = append(probs, "--outcome external-fix requires --repo and --commit, or --ref")
	case repo == "" || commit == "":
		probs = append(probs, "--repo and --commit must be given together")
	}
	if len(probs) > 0 {
		return fmt.Errorf("%w: %s", a.refuse(id), strings.Join(probs, "; "))
	}
	return nil
}

func checkSettleConflict(a episodeAction, id string, opts SettleOptions) error {
	if opts.Outcome == OutcomeExternalFix {
		if a.settledBy.String == opts.By && a.outcome.String == opts.Outcome &&
			a.settledRepo.String == opts.Repo && a.settledCommit.String == opts.Commit &&
			a.settledRef.String == opts.Ref && a.settledReason.String == opts.Reason {
			return nil
		}
		return fmt.Errorf("alert %s is already settled by %s (outcome=%s)", id, a.settledBy.String, a.outcome.String)
	}
	if opts.Outcome == OutcomeNoChange {
		if a.settledBy.String == opts.By && a.outcome.String == opts.Outcome &&
			a.investigationCause.String == opts.Cause && a.investigationEvidence.String == opts.Evidence {
			return nil
		}
		return fmt.Errorf("alert %s is already settled by %s (outcome=%s)", id, a.settledBy.String, a.outcome.String)
	}
	if a.settledBy.String == opts.By && a.outcome.String == opts.Outcome && a.trackingItemID.String == opts.ItemID {
		return nil
	}
	return fmt.Errorf("alert %s is already settled by %s (outcome=%s, item=%s)", id, a.settledBy.String, a.outcome.String, a.trackingItemID.String)
}

// Ack records an actor's single-instance claim on an open episode (recording
// acked_seq, acked_fingerprint, and acked_lag_pair) and moves settlement_state
// from uninvestigated to investigating. It does not evaluate rules.
func (e Evaluator) Ack(ctx context.Context, id, by string, note *string) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		now := e.now()
		return e.mem.act(id, acknowledgedKind, now, func(ep *memEpisode, a episodeAction) error {
			if by == "" {
				return fmt.Errorf("%w: --by is required and must not be empty", a.refuse(id))
			}
			res, stepErr := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventAcknowledge, AcknowledgeInput{
				AlertID:           id,
				By:                by,
				HasSettlementCols: true,
				SettlementState:   ep.settlementState,
			}, episodeHandlers{})
			if stepErr != nil {
				return a.refuse(id)
			}
			out := res.Output.(AcknowledgeOutput)
			a.payload["by"], a.payload["note"] = by, note
			ep.state = out.EpisodeState
			if out.NextSettlementState != "" {
				ep.settlementState = out.NextSettlementState
			}
			ep.ackedBy = sql.NullString{String: by, Valid: true}
			if note != nil {
				ep.ackedNote = sql.NullString{String: *note, Valid: true}
			} else {
				ep.ackedNote = sql.NullString{}
			}
			ep.ackedAt = sql.NullInt64{Int64: now.UnixMilli(), Valid: true}
			ackedSeq := ep.lastObservedSeq
			if ep.trackedLagPair.Valid && ep.trackedLagPair.String != "" {
				ackedSeq = max(ackedSeq, e.mem.lastSourceSeq)
			}
			ep.ackedSeq = sql.NullInt64{Int64: ackedSeq, Valid: true}
			ep.ackedFingerprint = sql.NullString{String: ep.conditionFingerprint, Valid: true}
			ep.ackedLagPair = ep.trackedLagPair
			return nil
		})
	}
	return e.act(ctx, id, acknowledgedKind, func(tx StateWriter, a episodeAction, now time.Time) error {
		if by == "" {
			return fmt.Errorf("%w: --by is required and must not be empty", a.refuse(id))
		}
		res, stepErr := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventAcknowledge, AcknowledgeInput{
			AlertID:           id,
			By:                by,
			HasSettlementCols: a.hasSettlementCols,
			SettlementState:   a.settlementState,
		}, episodeHandlers{})
		if stepErr != nil {
			return a.refuse(id)
		}
		out := res.Output.(AcknowledgeOutput)
		if err := ensureAckColumns(tx, a); err != nil {
			return err
		}
		ackedSeq := a.lastObservedSeq
		if a.trackedLagPair.Valid && a.trackedLagPair.String != "" {
			headSeq, err := stateHeadSeq(tx)
			if err != nil {
				return err
			}
			ackedSeq = max(ackedSeq, headSeq)
		}
		a.payload["by"], a.payload["note"] = by, note
		if a.hasSettlementCols {
			_, err := tx.Exec(`UPDATE alert_episodes SET state=?,acked_by=?,acked_note=?,acked_at=?,acked_seq=?,acked_fingerprint=condition_fingerprint,acked_lag_pair=tracked_lag_pair,settlement_state=? WHERE alert_id=?`,
				out.EpisodeState, by, note, now.UnixMilli(), ackedSeq, out.NextSettlementState, id)
			return err
		}
		_, err := tx.Exec(`UPDATE alert_episodes SET state=?,acked_by=?,acked_note=?,acked_at=?,acked_seq=?,acked_fingerprint=condition_fingerprint,acked_lag_pair=tracked_lag_pair WHERE alert_id=?`,
			out.EpisodeState, by, note, now.UnixMilli(), ackedSeq, id)
		return err
	})
}

// SettlementState returns the episode's current settlement_state
// (uninvestigated when the store predates settlement columns).
func (e Evaluator) SettlementState(ctx context.Context, id string) (string, error) {
	ws := e.watchState()
	if ws == nil {
		if e.mem == nil {
			return "", fmt.Errorf("alert %s %w", id, ErrAlertNotFound)
		}
		e.mem.mu.Lock()
		defer e.mem.mu.Unlock()
		_, a, err := e.mem.readEpisodeActionLocked(id)
		if err != nil {
			return "", err
		}
		return a.settlementState, nil
	}
	var settlement string
	err := ws.ReadState(ctx, func(rd StateReader) error {
		a, err := readEpisodeAction(rd, id)
		if err != nil {
			return err
		}
		if a.settlementState == "" {
			settlement = "uninvestigated"
		} else {
			settlement = a.settlementState
		}
		return nil
	})
	return settlement, err
}

// Investigate records the established cause and evidence on an episode in any
// state (including resolved), moving settlement_state to investigated.
func (e Evaluator) Investigate(ctx context.Context, id, by, cause, evidence string) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		now := e.now()
		return e.mem.act(id, investigatedKind, now, func(ep *memEpisode, a episodeAction) error {
			if err := validateInvestigationFields(a, id, by, cause, evidence); err != nil {
				return err
			}
			res, stepErr := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventInvestigate, InvestigateInput{
				AlertID:         id,
				By:              by,
				Cause:           cause,
				Evidence:        evidence,
				SettlementState: a.settlementState,
			}, episodeHandlers{})
			if stepErr != nil {
				if a.settlementState == "settled" {
					return fmt.Errorf("alert %s is already settled", id)
				}
				return a.refuse(id)
			}
			out := res.Output.(InvestigateOutput)
			a.payload["by"] = by
			a.payload["cause"] = cause
			a.payload["evidence"] = evidence
			ep.settlementState = out.SettlementState
			ep.investigatedBy = sql.NullString{String: by, Valid: true}
			ep.investigatedAt = sql.NullInt64{Int64: now.UnixMilli(), Valid: true}
			ep.investigationCause = sql.NullString{String: cause, Valid: true}
			ep.investigationEvidence = sql.NullString{String: evidence, Valid: true}
			return nil
		})
	}
	return e.act(ctx, id, investigatedKind, func(tx StateWriter, a episodeAction, now time.Time) error {
		if err := validateInvestigationFields(a, id, by, cause, evidence); err != nil {
			return err
		}
		res, stepErr := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventInvestigate, InvestigateInput{
			AlertID:         id,
			By:              by,
			Cause:           cause,
			Evidence:        evidence,
			SettlementState: a.settlementState,
		}, episodeHandlers{})
		if stepErr != nil {
			if a.settlementState == "settled" {
				return fmt.Errorf("alert %s is already settled", id)
			}
			return a.refuse(id)
		}
		if !a.hasSettlementCols {
			return fmt.Errorf("alert %s: settlement columns missing; migrate store first", id)
		}
		out := res.Output.(InvestigateOutput)
		a.payload["by"] = by
		a.payload["cause"] = cause
		a.payload["evidence"] = evidence
		_, err := tx.Exec(`UPDATE alert_episodes SET settlement_state=?,investigated_by=?,investigated_at=?,investigation_cause=?,investigation_evidence=? WHERE alert_id=?`,
			out.SettlementState, by, now.UnixMilli(), cause, evidence, id)
		return err
	})
}

// Settle records an episode's settlement outcome (fix-rule or fix-fault) and
// verified queue item, plus single-instance settled watermarks.
func (e Evaluator) Settle(ctx context.Context, id string, opts SettleOptions) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		now := e.now()
		return e.mem.settle(id, now, func(ep *memEpisode, a episodeAction) (bool, error) {
			if err := validateSettleOptions(a, id, opts); err != nil {
				return false, err
			}
			if a.settlementState == "settled" {
				return false, checkSettleConflict(a, id, opts)
			}
			inline := opts.Cause != "" || opts.Evidence != ""
			if inline {
				if err := validateInvestigationFields(a, id, opts.By, opts.Cause, opts.Evidence); err != nil {
					return false, err
				}
			}
			settleRes, stepErr := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventSettle, SettleInput{
				AlertID:           id,
				By:                opts.By,
				Outcome:           opts.Outcome,
				ItemID:            opts.ItemID,
				SettlementState:   a.settlementState,
				InlineInvestigate: inline,
			}, episodeHandlers{})
			if stepErr != nil {
				return false, fmt.Errorf("%w: %s", ErrInvestigationRequired, a.refuse(id))
			}
			settleOut := settleRes.Output.(SettleOutput)
			if opts.Outcome != OutcomeExternalFix && opts.Outcome != OutcomeNoChange {
				if err := validateSourceSettleItem(ctx, e.Source, a, id, opts.ItemID); err != nil {
					return false, err
				}
			}
			if inline {
				ep.investigatedBy = sql.NullString{String: opts.By, Valid: true}
				ep.investigatedAt = sql.NullInt64{Int64: now.UnixMilli(), Valid: true}
				ep.investigationCause = sql.NullString{String: opts.Cause, Valid: true}
				ep.investigationEvidence = sql.NullString{String: opts.Evidence, Valid: true}
			}
			settledSeq := ep.lastObservedSeq
			if ep.trackedLagPair.Valid && ep.trackedLagPair.String != "" {
				settledSeq = max(settledSeq, e.mem.lastSourceSeq)
			}
			ep.settlementState = settleOut.SettlementState
			ep.outcome = sql.NullString{String: opts.Outcome, Valid: true}
			ep.trackingItemID = sql.NullString{String: opts.ItemID, Valid: true}
			if opts.LinkKind != "" {
				ep.itemLinkKind = sql.NullString{String: opts.LinkKind, Valid: true}
			} else {
				ep.itemLinkKind = sql.NullString{}
			}
			ep.settledBy = sql.NullString{String: opts.By, Valid: true}
			ep.settledAt = sql.NullInt64{Int64: now.UnixMilli(), Valid: true}
			ep.settledSeq = sql.NullInt64{Int64: settledSeq, Valid: true}
			ep.settledFingerprint = sql.NullString{String: ep.conditionFingerprint, Valid: true}
			ep.settledLagPair = ep.trackedLagPair
			if opts.Outcome == OutcomeExternalFix {
				ep.trackingItemID = sql.NullString{}
				ep.settledRepo = nullStringIfEmpty(opts.Repo)
				ep.settledCommit = nullStringIfEmpty(opts.Commit)
				ep.settledRef = nullStringIfEmpty(opts.Ref)
				ep.settledReason = nullStringIfEmpty(opts.Reason)
			} else if opts.Outcome == OutcomeNoChange {
				ep.trackingItemID = sql.NullString{}
			}
			return inline, nil
		}, opts)
	}
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		a, err := readEpisodeAction(tx, id)
		if err != nil {
			return err
		}
		if err := validateSettleOptions(a, id, opts); err != nil {
			return err
		}
		if a.settlementState == "settled" {
			return checkSettleConflict(a, id, opts)
		}
		inline := opts.Cause != "" || opts.Evidence != ""
		if inline {
			if err := validateInvestigationFields(a, id, opts.By, opts.Cause, opts.Evidence); err != nil {
				return err
			}
		}
		settleRes, stepErr := Step(ctx, episodeStateFor(a.state, a.settlementState, false), EventSettle, SettleInput{
			AlertID:           id,
			By:                opts.By,
			Outcome:           opts.Outcome,
			ItemID:            opts.ItemID,
			SettlementState:   a.settlementState,
			InlineInvestigate: inline,
		}, episodeHandlers{})
		if stepErr != nil {
			return fmt.Errorf("%w: %s", ErrInvestigationRequired, a.refuse(id))
		}
		settleOut := settleRes.Output.(SettleOutput)
		if err := e.validateSettleItem(ctx, tx, a, id, opts); err != nil {
			return err
		}
		external := opts.Outcome == OutcomeExternalFix
		noChange := opts.Outcome == OutcomeNoChange
		if !a.hasSettlementCols || !a.hasTrackingCol || !a.hasLagPairCol || (external && !a.hasExternalCols) {
			return fmt.Errorf("alert %s: settlement columns missing; migrate store first", id)
		}
		now := e.now()
		settledSeq := a.lastObservedSeq
		if a.trackedLagPair.Valid && a.trackedLagPair.String != "" {
			headSeq, err := stateHeadSeq(tx)
			if err != nil {
				return err
			}
			settledSeq = max(settledSeq, headSeq)
		}
		var linkKind sql.NullString
		if opts.LinkKind != "" {
			linkKind = sql.NullString{String: opts.LinkKind, Valid: true}
		}
		var itemArg any = nullStringIfEmpty(opts.ItemID)
		extSet, extArgs := "", []any{}
		if external {
			itemArg = nil
			extSet = ",settled_repo=?,settled_commit=?,settled_ref=?,settled_reason=?"
			extArgs = []any{nullStringIfEmpty(opts.Repo), nullStringIfEmpty(opts.Commit), nullStringIfEmpty(opts.Ref), opts.Reason}
		} else if noChange {
			itemArg = nil
		}
		if inline {
			if _, err := tx.Exec(`UPDATE alert_episodes SET settlement_state=?,investigated_by=?,investigated_at=?,investigation_cause=?,investigation_evidence=?,outcome=?,tracking_item_id=?,item_link_kind=?,settled_by=?,settled_at=?,settled_seq=?,settled_fingerprint=condition_fingerprint,settled_lag_pair=tracked_lag_pair`+extSet+` WHERE alert_id=?`,
				append(append([]any{settleOut.SettlementState, opts.By, now.UnixMilli(), opts.Cause, opts.Evidence, opts.Outcome, itemArg, linkKind, opts.By, now.UnixMilli(), settledSeq}, extArgs...), id)...); err != nil {
				return err
			}
			invPayload := map[string]any{
				"alert_id":    id,
				"rule_id":     a.payload["rule_id"],
				"subject_key": a.payload["subject_key"],
				"severity":    a.payload["severity"],
				"by":          opts.By,
				"cause":       opts.Cause,
				"evidence":    opts.Evidence,
			}
			if err := appendAlert(tx, id, investigatedKind, now, invPayload); err != nil {
				return err
			}
		} else {
			if _, err := tx.Exec(`UPDATE alert_episodes SET settlement_state=?,outcome=?,tracking_item_id=?,item_link_kind=?,settled_by=?,settled_at=?,settled_seq=?,settled_fingerprint=condition_fingerprint,settled_lag_pair=tracked_lag_pair`+extSet+` WHERE alert_id=?`,
				append(append([]any{settleOut.SettlementState, opts.Outcome, itemArg, linkKind, opts.By, now.UnixMilli(), settledSeq}, extArgs...), id)...); err != nil {
				return err
			}
		}
		settlePayload := map[string]any{
			"alert_id":    id,
			"rule_id":     a.payload["rule_id"],
			"subject_key": a.payload["subject_key"],
			"severity":    a.payload["severity"],
			"by":          opts.By,
			"outcome":     opts.Outcome,
			"settled_seq": settledSeq,
		}
		if external {
			settlePayload["reason"] = opts.Reason
			if opts.Ref != "" {
				settlePayload["ref"] = opts.Ref
			} else {
				settlePayload["repo"] = opts.Repo
				settlePayload["commit"] = opts.Commit
			}
		} else if !noChange {
			settlePayload["item_id"] = opts.ItemID
		}
		if opts.LinkKind != "" {
			settlePayload["link_kind"] = opts.LinkKind
		}
		seq, err := appendAlertSeq(tx, id, settledKind, now, settlePayload)
		if err != nil {
			return err
		}
		if external || noChange {
			return nil
		}
		return upsertAlertItemLink(tx, id, opts.ItemID, opts.Outcome, opts.By, "", now.UnixMilli(), seq)
	})
}

func nullStringIfEmpty(v string) sql.NullString {
	return sql.NullString{String: v, Valid: v != ""}
}

func silenceTime(input string, now time.Time) (time.Time, error) {
	var expires time.Time
	if d := parseWindow(input); d > 0 {
		expires = now.Add(d)
	} else {
		var err error
		expires, err = time.Parse(time.RFC3339, input)
		if err != nil {
			return time.Time{}, fmt.Errorf("--until requires a positive whole-number duration in s, m or h, or an RFC 3339 time")
		}
	}
	if !expires.After(now) {
		return time.Time{}, fmt.Errorf("--until must be later than the current time")
	}
	return expires, nil
}

// RefuseEpisode reports an invalid command option alongside the episode state
// without editing the store.
func (e Evaluator) RefuseEpisode(ctx context.Context, id string, reason error) error {
	if e.watchState() == nil {
		if e.Source == nil {
			return fmt.Errorf("watch: Evaluator requires Store or Source")
		}
		return e.mem.refuseEpisode(id, reason)
	}
	return e.watchState().ReadState(ctx, func(rd StateReader) error {
		a, err := readEpisodeAction(rd, id)
		if err != nil {
			return err
		}
		return fmt.Errorf("%s: %w", a.refuse(id), reason)
	})
}

func readEpisodeAction(rd StateQuerier, id string) (episodeAction, error) {
	var a episodeAction
	hasAlerts, err := tableExists(rd, "alert_episodes")
	if err != nil {
		return a, err
	}
	if !hasAlerts {
		return a, fmt.Errorf("alert %s %w", id, ErrAlertNotFound)
	}
	hasTracking, err := alertEpisodesHasColumn(rd, "tracking_item_id")
	if err != nil {
		return a, err
	}
	hasLagPair, err := alertEpisodesHasColumn(rd, "tracked_lag_pair")
	if err != nil {
		return a, err
	}
	hasAckedSeq, err := alertEpisodesHasColumn(rd, "acked_seq")
	if err != nil {
		return a, err
	}
	hasAckedFP, err := alertEpisodesHasColumn(rd, "acked_fingerprint")
	if err != nil {
		return a, err
	}
	hasAckedLag, err := alertEpisodesHasColumn(rd, "acked_lag_pair")
	if err != nil {
		return a, err
	}
	hasSettlementCols, err := hasSettlementColumns(rd)
	if err != nil {
		return a, err
	}
	a.hasTrackingCol = hasTracking
	a.hasLagPairCol = hasLagPair
	a.hasAckCols = hasAckedSeq && hasAckedFP && hasAckedLag
	a.hasSettlementCols = hasSettlementCols
	hasExternal, err := hasExternalSettleColumns(rd)
	if err != nil {
		return a, err
	}
	a.hasExternalCols = hasExternal
	var rule, subject, severity string
	cols := "state,condition_fingerprint,opened_seq,last_observed_seq,acked_by,acked_note"
	dest := []any{&a.state, &a.fingerprint, &a.openedSeq, &a.lastObservedSeq, &a.ackedBy, &a.ackedNote}
	if hasTracking {
		cols += ",tracking_item_id"
		dest = append(dest, &a.trackingItemID)
	}
	if hasLagPair {
		cols += ",tracked_lag_pair"
		dest = append(dest, &a.trackedLagPair)
	}
	if hasSettlementCols {
		cols += ",settlement_state,outcome,settled_by,investigation_cause,investigation_evidence"
		dest = append(dest, &a.settlementState, &a.outcome, &a.settledBy, &a.investigationCause, &a.investigationEvidence)
	}
	if hasSettlementCols && hasExternal {
		cols += ",settled_repo,settled_commit,settled_ref,settled_reason"
		dest = append(dest, &a.settledRepo, &a.settledCommit, &a.settledRef, &a.settledReason)
	}
	cols += ",rule_id,subject_key,severity"
	dest = append(dest, &rule, &subject, &severity)
	err = rd.QueryRow("SELECT "+cols+" FROM alert_episodes WHERE alert_id=?", id).Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return a, fmt.Errorf("alert %s %w", id, ErrAlertNotFound)
	}
	if err != nil {
		return a, err
	}
	a.payload = map[string]any{"alert_id": id, "rule_id": rule, "subject_key": subject, "severity": severity}
	return a, nil
}

func (e Evaluator) act(ctx context.Context, id, kind string, change func(StateWriter, episodeAction, time.Time) error) error {
	return e.watchState().WriteState(ctx, func(tx StateWriter) error {
		a, err := readEpisodeAction(tx, id)
		if err != nil {
			return err
		}
		now := e.now()
		if err := change(tx, a, now); err != nil {
			return err
		}
		return appendAlert(tx, id, kind, now, a.payload)
	})
}

func appendAlert(tx StateWriter, id, kind string, now time.Time, body map[string]any) error {
	_, err := appendAlertSeq(tx, id, kind, now, body)
	return err
}

func appendAlertSeq(tx StateWriter, id, kind string, now time.Time, body map[string]any) (int64, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	return tx.AppendNotice(StateEvent{Kind: kind, At: now, ObjectType: "alert", ObjectID: id, Payload: payload})
}

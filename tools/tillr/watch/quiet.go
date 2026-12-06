package watch

import (
	"database/sql"
	"errors"
	"time"
)

const (
	// DefaultFixStallAfter is the idle duration after which an in-queue
	// linked fix item with no active run lease wakes the alert.
	DefaultFixStallAfter = 2 * time.Hour

	// DefaultUnqueuedGrace is the grace period after a linked fix item is
	// created/updated in not-started before waking the alert.
	DefaultUnqueuedGrace = 10 * time.Minute

	// QuietReasonActiveFixItem is the quiet_reason recorded when an alert is
	// paused behind an actively progressing linked fix item.
	QuietReasonActiveFixItem = "active-fix-item"
)

// QuietConfig configures item-linked quiet-period thresholds.
type QuietConfig struct {
	FixStallAfter time.Duration
	UnqueuedGrace time.Duration
}

func (c QuietConfig) effective() QuietConfig {
	if c.FixStallAfter <= 0 {
		c.FixStallAfter = DefaultFixStallAfter
	}
	if c.UnqueuedGrace <= 0 {
		c.UnqueuedGrace = DefaultUnqueuedGrace
	}
	return c
}

// AlertQuietActive reports whether an episode is paused behind an actively
// progressing governing fix item (D-TW-AF2). trackingItemID is the episode's
// tracking_item_id. A store without an items table, an episode with no
// governing item, or a missing item is never quiet.
func AlertQuietActive(rd StateQuerier, ep QuietEpisode, trackingItemID string, now time.Time, cfg QuietConfig) (bool, error) {
	hasItems, err := tableExists(rd, "items")
	if err != nil || !hasItems {
		return false, err
	}
	govItemID, err := governingFixItemID(rd, ep.AlertID, trackingItemID)
	if err != nil || govItemID == "" {
		return false, err
	}
	qItem, activeLease, lastActivityAt, err := loadQuietItemInfo(rd, govItemID, now)
	if err != nil || qItem.ItemID == "" {
		return false, err
	}
	return evaluateItemQuietState(qItem, activeLease, lastActivityAt, ep, now, cfg.effective()).QuietActive, nil
}

func (e Evaluator) quietConfig() QuietConfig {
	return QuietConfig{
		FixStallAfter: e.FixStallAfter,
		UnqueuedGrace: e.UnqueuedGrace,
	}.effective()
}

// QuietItem is the snapshot of a governing linked fix item read from the store.
type QuietItem struct {
	ItemID    string
	Exists    bool
	State     string
	WaitingOn string
	UpdatedAt time.Time
	EventSeq  int64
}

// QuietEpisode is the episode context passed to evaluateItemQuietState.
type QuietEpisode struct {
	AlertID               string
	State                 string
	SettlementState       string
	Outcome               string
	QuietWakeCause        string
	ConditionFiring       bool
	PostLandingRecurrence bool
}

// QuietDecision is the pure classification of an episode's item-linked quiet state.
type QuietDecision struct {
	QuietActive    bool
	QuietReason    string
	WakeCause      string
	NextWakeCause  string
	ShouldEmitWake bool
	ItemID         string
	ItemState      string
	WaitingOn      string
	IdleDuration   time.Duration
}

// evaluateItemQuietState classifies an episode's governing fix item against all
// six stored item states plus missing items.
//
// No wall-clock ceiling applies while the governing fix item remains actively
// in-queue (OQ-TWAF1).
func evaluateItemQuietState(item QuietItem, activeLease bool, lastActivityAt time.Time, ep QuietEpisode, now time.Time, cfg QuietConfig) QuietDecision {
	cfg = cfg.effective()
	if item.ItemID == "" {
		return QuietDecision{}
	}
	dec := QuietDecision{
		ItemID:    item.ItemID,
		ItemState: item.State,
		WaitingOn: item.WaitingOn,
	}
	if !item.Exists {
		dec.ItemState = "missing"
		dec.WakeCause = "linked-item-missing"
		dec.NextWakeCause = dec.WakeCause
		dec.ShouldEmitWake = ep.QuietWakeCause == ""
		return dec
	}

	switch item.State {
	case "in-queue":
		recentActivity := !lastActivityAt.IsZero() && now.Sub(lastActivityAt) < cfg.FixStallAfter
		if activeLease || recentActivity {
			dec.QuietActive = true
			dec.QuietReason = QuietReasonActiveFixItem
			dec.WakeCause = ""
			dec.NextWakeCause = ""
			dec.ShouldEmitWake = false
			return dec
		}
		if !lastActivityAt.IsZero() {
			dec.IdleDuration = now.Sub(lastActivityAt)
		}
		dec.WakeCause = "linked-item-stalled"
		dec.NextWakeCause = dec.WakeCause
		dec.ShouldEmitWake = ep.QuietWakeCause == ""
		return dec

	case "blocked":
		dec.WakeCause = "linked-item-blocked"
		dec.NextWakeCause = dec.WakeCause
		dec.ShouldEmitWake = ep.QuietWakeCause == ""
		return dec

	case "not-started":
		if !item.UpdatedAt.IsZero() && now.Sub(item.UpdatedAt) < cfg.UnqueuedGrace {
			dec.NextWakeCause = ep.QuietWakeCause
			return dec
		}
		dec.WakeCause = "linked-item-not-started"
		dec.NextWakeCause = dec.WakeCause
		dec.ShouldEmitWake = ep.QuietWakeCause == ""
		return dec

	case "closed":
		dec.WakeCause = "linked-item-closed"
		dec.NextWakeCause = dec.WakeCause
		// A terminal transition replaces an earlier non-terminal cause (such as
		// linked-item-stalled); any cause already recording this closed state
		// stays one-shot.
		switch ep.QuietWakeCause {
		case dec.WakeCause, "recurred-after-item-closed", "silence-item-closed":
			dec.NextWakeCause = ep.QuietWakeCause
			dec.ShouldEmitWake = false
		default:
			dec.ShouldEmitWake = true
		}
		return dec

	case "landed", "resolved-elsewhere":
		if ep.ConditionFiring && ep.PostLandingRecurrence {
			dec.WakeCause = "recurred-after-item-" + item.State
			dec.NextWakeCause = dec.WakeCause
			dec.ShouldEmitWake = ep.QuietWakeCause != dec.WakeCause &&
				ep.QuietWakeCause != "silence-item-"+item.State
			return dec
		}
		dec.NextWakeCause = ""
		return dec

	default:
		return dec
	}
}

// governingFixItemID returns trackingItemID if non-empty, otherwise the newest
// alert_item_links row for alertID with relation IN ('filed', 'fix-fault', 'fix-rule', 'silence').
func governingFixItemID(rd StateQuerier, alertID, trackingItemID string) (string, error) {
	if trackingItemID != "" {
		return trackingItemID, nil
	}
	hasLinks, err := tableExists(rd, "alert_item_links")
	if err != nil || !hasLinks {
		return "", err
	}
	var itemID string
	err = rd.QueryRow(`SELECT item_id FROM alert_item_links
		WHERE alert_id = ? AND relation IN ('filed', 'fix-fault', 'fix-rule', 'silence')
		ORDER BY linked_at DESC, event_seq DESC
		LIMIT 1`, alertID).Scan(&itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return itemID, nil
}

func tableHasColumn(rd StateQuerier, table, col string) (bool, error) {
	if sp, ok := rd.(schemaCacheProvider); ok {
		return sp.schemaCache().tableHasColumn(rd, table, col)
	}
	var exists bool
	err := rd.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('`+table+`') WHERE name = ?)`, col).Scan(&exists)
	return exists, err
}

func loadQuietItemInfo(rd StateQuerier, itemID string, now time.Time) (QuietItem, bool, time.Time, error) {
	if itemID == "" {
		return QuietItem{}, false, time.Time{}, nil
	}
	hasItems, err := tableExists(rd, "items")
	if err != nil || !hasItems {
		return QuietItem{}, false, time.Time{}, err
	}
	hasUpdatedAt, err := tableHasColumn(rd, "items", "updated_at")
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	hasWaitingOn, err := tableHasColumn(rd, "items", "waiting_on")
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	hasEventSeq, err := tableHasColumn(rd, "items", "event_seq")
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}

	updatedExpr := "0"
	if hasUpdatedAt {
		updatedExpr = "COALESCE(updated_at, 0)"
	}
	waitingExpr := "''"
	if hasWaitingOn {
		waitingExpr = "COALESCE(waiting_on, '')"
	}
	seqExpr := "0"
	if hasEventSeq {
		seqExpr = "COALESCE(event_seq, 0)"
	}

	var state, waitingOn string
	var updatedMS, eventSeq int64
	err = rd.QueryRow(`SELECT COALESCE(state, ''), `+waitingExpr+`, `+updatedExpr+`, `+seqExpr+` FROM items WHERE item_id = ?`, itemID).
		Scan(&state, &waitingOn, &updatedMS, &eventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return QuietItem{ItemID: itemID, Exists: false}, false, time.Time{}, nil
	}
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	var updatedAt time.Time
	if updatedMS > 0 {
		updatedAt = time.UnixMilli(updatedMS)
	}
	item := QuietItem{
		ItemID:    itemID,
		Exists:    true,
		State:     state,
		WaitingOn: waitingOn,
		UpdatedAt: updatedAt,
		EventSeq:  eventSeq,
	}

	lastActivityAt := updatedAt
	hasEvents, err := tableExists(rd, "events")
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	if hasEvents {
		var maxTS int64
		if err := rd.QueryRow(`SELECT COALESCE(MAX(ts), 0) FROM events WHERE object_id = ?`, itemID).Scan(&maxTS); err != nil {
			return QuietItem{}, false, time.Time{}, err
		}
		if maxTS > 0 {
			evTime := time.UnixMilli(maxTS)
			if lastActivityAt.IsZero() || evTime.After(lastActivityAt) {
				lastActivityAt = evTime
			}
		}
	}

	var activeLease bool
	hasLanes, err := tableExists(rd, "lanes")
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	hasRuns, err := tableExists(rd, "runs")
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	if hasLanes && hasRuns {
		if err := rd.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM lanes l
			JOIN runs r ON r.run_id = l.run_id
			WHERE r.item_id = ? AND l.state = 'leased' AND (l.leased_until IS NULL OR l.leased_until > ?)
		)`, itemID, now.UnixMilli()).Scan(&activeLease); err != nil {
			return QuietItem{}, false, time.Time{}, err
		}
	}
	return item, activeLease, lastActivityAt, nil
}

package watch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/mschulkind-oss/tillr/store"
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
	withItemRD    func(fallback StateQuerier, fn func(StateQuerier) error) error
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
	return AlertQuietActiveAcross(rd, rd, ep, trackingItemID, now, cfg)
}

// AlertQuietActiveAcross is AlertQuietActive when alert_item_links lives in
// watchRD and items/runs live in itemRD (sidecar watch.db + read-only state.db).
func AlertQuietActiveAcross(watchRD, itemRD StateQuerier, ep QuietEpisode, trackingItemID string, now time.Time, cfg QuietConfig) (bool, error) {
	if itemRD == nil {
		itemRD = watchRD
	}
	hasItems, err := tableExists(itemRD, "items")
	if err != nil || !hasItems {
		return false, err
	}
	govItemID, err := governingFixItemID(watchRD, ep.AlertID, trackingItemID)
	if err != nil || govItemID == "" {
		return false, err
	}
	qItem, activeLease, lastActivityAt, err := loadQuietItemInfo(itemRD, govItemID, now)
	if err != nil || qItem.ItemID == "" {
		return false, err
	}
	return evaluateItemQuietState(qItem, activeLease, lastActivityAt, ep, now, cfg.effective()).QuietActive, nil
}

func (c QuietConfig) hasItemsTable(fallback StateQuerier) (bool, error) {
	if c.withItemRD == nil {
		return tableExists(fallback, "items")
	}
	var has bool
	err := c.withItemRD(fallback, func(itemRD StateQuerier) error {
		var tErr error
		has, tErr = tableExists(itemRD, "items")
		return tErr
	})
	return has, err
}

func (c QuietConfig) readItemInfo(fallback StateQuerier, itemID string, now time.Time) (QuietItem, bool, time.Time, error) {
	if c.withItemRD == nil {
		return loadQuietItemInfo(fallback, itemID, now)
	}
	var (
		qItem          QuietItem
		activeLease    bool
		lastActivityAt time.Time
	)
	err := c.withItemRD(fallback, func(itemRD StateQuerier) error {
		var qErr error
		qItem, activeLease, lastActivityAt, qErr = loadQuietItemInfo(itemRD, itemID, now)
		return qErr
	})
	return qItem, activeLease, lastActivityAt, err
}

func (e Evaluator) quietConfig() QuietConfig {
	cfg := QuietConfig{
		FixStallAfter: e.FixStallAfter,
		UnqueuedGrace: e.UnqueuedGrace,
	}.effective()
	if e.Store != nil && e.State != nil {
		st := e.Store
		cfg.withItemRD = func(_ StateQuerier, fn func(StateQuerier) error) error {
			return st.ReadTx(context.Background(), func(rd *store.Reader) error {
				return fn(rd)
			})
		}
	}
	return cfg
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
		if waitsOnDesignSeat(item.WaitingOn) {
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
		}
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

// waitsOnDesignSeat reports whether a blocked item's waiting_on JSON names the
// automated design seat as its waiter. Empty or non-JSON values name no seat.
func waitsOnDesignSeat(waitingOn string) bool {
	var w struct {
		Waiter string `json:"waiter"`
	}
	if err := json.Unmarshal([]byte(waitingOn), &w); err != nil {
		return false
	}
	return w.Waiter == "design"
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
	ir := currentItemTableReader()
	if ir == nil {
		return QuietItem{}, false, time.Time{}, nil
	}
	hasItems, err := ir.HasItemsTable(rd)
	if err != nil || !hasItems {
		return QuietItem{}, false, time.Time{}, err
	}
	row, exists, err := ir.GetItem(rd, itemID)
	if err != nil {
		return QuietItem{}, false, time.Time{}, err
	}
	if !exists {
		return QuietItem{ItemID: itemID, Exists: false}, false, time.Time{}, nil
	}
	state, waitingOn := row.State.String, row.WaitingOn.String
	updatedMS, eventSeq := row.UpdatedAt, row.EventSeq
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

package alarms

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

const UnsettledWatchAlerts = "unsettled-watch-alerts"

// unsettledWatchCandidate is one live (not resolved) unsettled episode. Whether
// a linked fix item has paused it depends on the clock, so that is decided in
// alarm, not when the store is read.
type unsettledWatchCandidate struct {
	id           string
	since        int64
	tracking     string
	state        string
	settlement   string
	quietWakeCau string
}

type unsettledWatchSummary struct {
	candidates []unsettledWatchCandidate
}

func readUnsettledWatchAlerts(r *store.Reader) (unsettledWatchSummary, error) {
	var out unsettledWatchSummary
	err := watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(q watch.StateQuerier) error {
		var err error
		out, err = readUnsettledWatchAlertsFrom(q)
		return err
	})
	return out, err
}

func readUnsettledWatchAlertsFrom(r watch.StateQuerier) (unsettledWatchSummary, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='alert_episodes')`).Scan(&hasTable); err != nil {
		return unsettledWatchSummary{}, err
	}
	if !hasTable {
		return unsettledWatchSummary{}, nil
	}
	hasCol := func(name string) (bool, error) {
		var ok bool
		err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('alert_episodes') WHERE name = ?)`, name).Scan(&ok)
		return ok, err
	}
	hasSettlement, err := hasCol("settlement_state")
	if err != nil || !hasSettlement {
		return unsettledWatchSummary{}, err
	}
	hasTriage, err := hasCol("active_triage_run_id")
	if err != nil {
		return unsettledWatchSummary{}, err
	}
	hasEscalated, err := hasCol("escalated_to")
	if err != nil {
		return unsettledWatchSummary{}, err
	}
	hasUnsettledAt, err := hasCol("unsettled_at")
	if err != nil {
		return unsettledWatchSummary{}, err
	}

	hasTracking, err := hasCol("tracking_item_id")
	if err != nil {
		return unsettledWatchSummary{}, err
	}
	hasQuietWake, err := hasCol("quiet_wake_cause")
	if err != nil {
		return unsettledWatchSummary{}, err
	}

	sinceExpr := "opened_at"
	if hasUnsettledAt {
		sinceExpr = "COALESCE(unsettled_at, opened_at)"
	}
	trackingExpr, quietExpr := "''", "''"
	if hasTracking {
		trackingExpr = "COALESCE(tracking_item_id, '')"
	}
	if hasQuietWake {
		quietExpr = "COALESCE(quiet_wake_cause, '')"
	}
	// A resolved episode is history, not a live alert: it never raises the alarm.
	query := `SELECT alert_id, ` + sinceExpr + `, ` + trackingExpr + `, state,
		COALESCE(NULLIF(settlement_state, ''), 'uninvestigated'), ` + quietExpr + ` FROM alert_episodes
		WHERE COALESCE(NULLIF(settlement_state, ''), 'uninvestigated') <> 'settled'
		AND state <> 'resolved'`
	if hasTriage {
		query += ` AND COALESCE(active_triage_run_id, '') = ''`
	}
	if hasEscalated {
		query += ` AND COALESCE(escalated_to, '') <> 'owner'`
	}
	query += ` ORDER BY ` + sinceExpr + `, alert_id`

	rows, err := r.Query(query)
	if err != nil {
		return unsettledWatchSummary{}, err
	}
	defer rows.Close()
	var out unsettledWatchSummary
	for rows.Next() {
		var c unsettledWatchCandidate
		if err := rows.Scan(&c.id, &c.since, &c.tracking, &c.state, &c.settlement, &c.quietWakeCau); err != nil {
			return unsettledWatchSummary{}, err
		}
		out.candidates = append(out.candidates, c)
	}
	return out, rows.Err()
}

// alarm raises the alarm for the live unsettled episodes that are not paused
// behind an actively progressing linked fix item (D-TW-AF2).
func (u unsettledWatchSummary) alarm(r *store.Reader, now time.Time) (*Alarm, error) {
	var ids []string
	var oldestAt int64
	err := watch.ReadSidecarOrStore(context.Background(), r.StorePath(), r, func(q watch.StateQuerier) error {
		for _, c := range u.candidates {
			quiet, err := watch.AlertQuietActiveAcross(q, r, watch.QuietEpisode{
				AlertID:         c.id,
				State:           c.state,
				SettlementState: c.settlement,
				QuietWakeCause:  c.quietWakeCau,
				ConditionFiring: c.state == "open",
			}, c.tracking, now, watch.QuietConfig{})
			if err != nil {
				return err
			}
			if quiet {
				continue
			}
			if len(ids) == 0 || c.since < oldestAt {
				oldestAt = c.since
			}
			ids = append(ids, c.id)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	oldest := time.UnixMilli(oldestAt)
	age := now.Sub(oldest)
	return &Alarm{
		Kind:    UnsettledWatchAlerts,
		Backend: "watch",
		Since:   easternTime(oldest),
		Cause:   fmt.Sprintf("%d unsettled watch alert(s), oldest %s [%s]", len(ids), formatWatchAge(age), strings.Join(ids, ", ")),
		Clears:  "every live unsettled watch alert is investigated and settled",
		Command: "run tillr watch status --unsettled and investigate/settle or silence each alert",
	}, nil
}

func formatWatchAge(d time.Duration) string {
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

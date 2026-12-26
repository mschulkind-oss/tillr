package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/telemetry"
	"github.com/mschulkind-oss/tillr/watch"
)

func populateLoopFromStore(r *store.Reader, storePath string, now time.Time, loop *briefLoop, cap *briefCapacity) error {
	hasSessions, err := briefTableExists(r, "drain_sessions")
	if err != nil || !hasSessions {
		return err
	}
	hasOwner, err := briefTableHasColumn(r, "drain_sessions", "loop_owner")
	if err != nil {
		return err
	}
	hasStop, err := briefTableHasColumn(r, "drain_sessions", "stop_requested")
	if err != nil {
		return err
	}
	hasLanes, err := briefTableHasColumn(r, "drain_sessions", "lanes")
	if err != nil {
		return err
	}

	ownerExpr := "''"
	if hasOwner {
		ownerExpr = "COALESCE(loop_owner, '')"
	}
	stopExpr := "0"
	if hasStop {
		stopExpr = "COALESCE(stop_requested, 0)"
	}
	lanesExpr := "''"
	if hasLanes {
		lanesExpr = "COALESCE(lanes, '')"
	}

	query := fmt.Sprintf(`SELECT session_id, started_at, refreshed_at, %s, %s, %s FROM drain_sessions WHERE ended_at IS NULL ORDER BY started_at DESC, rowid DESC LIMIT 1`,
		ownerExpr, stopExpr, lanesExpr)
	var sessionID string
	var startedAt, refreshedAt int64
	var ownerRaw, lanesRaw string
	var stopFlag int
	err = r.QueryRow(query).Scan(&sessionID, &startedAt, &refreshedAt, &ownerRaw, &stopFlag, &lanesRaw)
	if err != nil {
		return nil
	}

	alive := false
	pid := 0
	if ownerRaw != "" {
		var owner presence.Owner
		if json.Unmarshal([]byte(ownerRaw), &owner) == nil && owner.PID > 0 {
			pid = owner.PID
			if here, hereErr := presence.CurrentOwner(); hereErr == nil {
				if owner.Domain == here.Domain && owner.UID == here.UID {
					if dead, dErr := presence.OwnerDead(&owner, here); dErr == nil && !dead {
						alive = true
					}
				}
			}
		}
	}
	loop.Running = alive
	if alive {
		loop.PID = pid
	}
	loop.RestartPending = stopFlag > 0
	if refreshedAt > 0 {
		refTime := time.UnixMilli(refreshedAt).UTC()
		loop.LastPassAt = refTime.Format(time.RFC3339)
		lag := int64(now.Sub(refTime).Seconds())
		if lag < 0 {
			lag = 0
		}
		loop.PassLagSeconds = lag
	}
	if lanesRaw != "" {
		var lanes []string
		if json.Unmarshal([]byte(lanesRaw), &lanes) == nil {
			cap.OrdinaryLimit = len(lanes)
		}
	}
	_ = storePath
	return nil
}

func populateWorkersAndCapacity(r *store.Reader, storePath string, now time.Time, brief *operatorBrief) error {
	hasLanes, err := briefTableExists(r, "lanes")
	if err != nil {
		return err
	}
	hasRuns, err := briefTableExists(r, "runs")
	if err != nil {
		return err
	}
	if !hasLanes || !hasRuns {
		return nil
	}

	loopDir := filepath.Join(filepath.Dir(storePath), "loop")
	workers, err := drain.Workers(r, storePath, loopDir)
	if err != nil {
		return nil
	}

	// Look up item seats, express flags, and run start times only for active workers.
	hasItems, err := briefTableExists(r, "items")
	if err != nil {
		return err
	}
	itemSeat := map[string]string{}
	itemExpress := map[string]bool{}
	if hasItems && len(workers) > 0 {
		hasSeat, _ := briefTableHasColumn(r, "items", "seat")
		hasExpress, _ := briefTableHasColumn(r, "items", "express")
		seatCol := "''"
		if hasSeat {
			seatCol = "COALESCE(seat, '')"
		}
		expCol := "0"
		if hasExpress {
			expCol = "COALESCE(express, 0)"
		}
		q := fmt.Sprintf(`SELECT %s, %s FROM items WHERE item_id = ?`, seatCol, expCol)
		for _, w := range workers {
			if w.Item == "" {
				continue
			}
			if _, seen := itemSeat[w.Item]; seen {
				continue
			}
			var seat string
			var exp int
			if r.QueryRow(q, w.Item).Scan(&seat, &exp) == nil {
				itemSeat[w.Item] = seat
				itemExpress[w.Item] = exp != 0
			}
		}
	}

	runStart := map[string]int64{}
	if len(workers) > 0 {
		if hasStartedAt, err := briefTableHasColumn(r, "runs", "started_at"); err == nil && hasStartedAt {
			for _, w := range workers {
				if w.Run == "" {
					continue
				}
				if _, seen := runStart[w.Run]; seen {
					continue
				}
				var st int64
				if r.QueryRow(`SELECT COALESCE(started_at, 0) FROM runs WHERE run_id = ?`, w.Run).Scan(&st) == nil {
					runStart[w.Run] = st
				}
			}
		}
	}

	for _, w := range workers {
		var elapsed int64
		if st := runStart[w.Run]; st > 0 {
			elapsed = int64(now.Sub(time.UnixMilli(st)).Seconds())
			if elapsed < 0 {
				elapsed = 0
			}
		}
		brief.Workers = append(brief.Workers, briefWorker{
			Lane:           w.Lane,
			ItemID:         w.Item,
			RunID:          w.Run,
			Seat:           itemSeat[w.Item],
			PID:            w.PID,
			Alive:          w.Alive,
			ElapsedSeconds: elapsed,
		})
		if w.Alive {
			if itemExpress[w.Item] || strings.HasPrefix(w.Item, "fixer-main-") {
				brief.Capacity.ExpressRunning++
			} else {
				brief.Capacity.OrdinaryRunning++
			}
		}
	}

	rows, err := r.Query(`SELECT lane_id FROM lanes WHERE state = 'draining' ORDER BY lane_id ASC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		brief.Capacity.DrainingLanes = append(brief.Capacity.DrainingLanes, id)
	}
	return rows.Err()
}

func populateFixersAndQueue(r *store.Reader, now time.Time, brief *operatorBrief) error {
	hasItems, err := briefTableExists(r, "items")
	if err != nil || !hasItems {
		return err
	}

	hasSeat, _ := briefTableHasColumn(r, "items", "seat")
	hasWaitingOn, _ := briefTableHasColumn(r, "items", "waiting_on")
	seatCol := "''"
	if hasSeat {
		seatCol = "COALESCE(seat, '')"
	}
	waitCol := "''"
	if hasWaitingOn {
		waitCol = "COALESCE(waiting_on, '')"
	}

	hasRuns, _ := briefTableExists(r, "runs")

	liveWorkerItems := map[string]bool{}
	for _, w := range brief.Workers {
		if w.Alive && w.ItemID != "" {
			liveWorkerItems[w.ItemID] = true
		}
	}

	rows, err := r.Query(fmt.Sprintf(`SELECT item_id, state, updated_at, %s, %s FROM items ORDER BY updated_at ASC, item_id ASC`, seatCol, waitCol))
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var itemID, state, seat, waitingOn string
		var updatedAt int64
		if err := rows.Scan(&itemID, &state, &updatedAt, &seat, &waitingOn); err != nil {
			return err
		}
		switch state {
		case "not-started":
			brief.Queue.Counts.NotStarted++
		case "in-queue":
			brief.Queue.Counts.InQueue++
		case "running":
			brief.Queue.Counts.Running++
		case "blocked":
			brief.Queue.Counts.Blocked++
		case "landed":
			brief.Queue.Counts.Landed++
		case "closed":
			brief.Queue.Counts.Closed++
		}

		if strings.HasPrefix(itemID, "fixer-main-") && state != "landed" && state != "closed" && state != "resolved-elsewhere" {
			var ageSec int64
			var lastAct string
			if updatedAt > 0 {
				ut := time.UnixMilli(updatedAt).UTC()
				lastAct = ut.Format(time.RFC3339)
				ageSec = int64(now.Sub(ut).Seconds())
				if ageSec < 0 {
					ageSec = 0
				}
			}
			var runID, laneID string
			if hasRuns {
				if err := r.QueryRow(`SELECT run_id, COALESCE(lane_id, '') FROM runs WHERE item_id = ? ORDER BY rowid DESC LIMIT 1`, itemID).Scan(&runID, &laneID); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			stalled := state == "blocked" || (!liveWorkerItems[itemID] && updatedAt > 0 && now.Sub(time.UnixMilli(updatedAt)) > briefFixerStallAge)
			brief.Trunk.ActiveFixers = append(brief.Trunk.ActiveFixers, briefActiveFixer{
				ItemID:         itemID,
				State:          state,
				Lane:           laneID,
				RunID:          runID,
				AgeSeconds:     ageSec,
				LastActivityAt: lastAct,
				Stalled:        stalled,
			})
		}

		if state == "blocked" || (state == "in-queue" && waitingOn != "") {
			reason, mover := parseWaitingOn(waitingOn)
			var waited int64
			if updatedAt > 0 {
				waited = int64(now.Sub(time.UnixMilli(updatedAt)).Seconds())
				if waited < 0 {
					waited = 0
				}
			}
			brief.Queue.Bottlenecks = append(brief.Queue.Bottlenecks, briefBottleneck{
				ItemID:        itemID,
				State:         state,
				Seat:          seat,
				Reason:        reason,
				Mover:         mover,
				WaitedSeconds: waited,
			})
		}
	}
	return rows.Err()
}

func parseWaitingOn(raw string) (reason, mover string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "blocked", "drain"
	}
	if strings.HasPrefix(trimmed, "{") {
		var w struct {
			Waiter string `json:"waiter"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal([]byte(trimmed), &w) == nil {
			reason = strings.TrimSpace(w.Reason)
			waiter := strings.TrimSpace(w.Waiter)
			if reason == "" {
				if waiter != "" {
					reason = waiter
				} else {
					reason = "blocked"
				}
			}
			if waiter != "" {
				mover = waiter
			} else {
				rule := holdrules.For(reason)
				if rule.Mover != "" && rule.Mover != holdrules.Unknown.Mover {
					mover = rule.Mover
				} else {
					mover = "drain"
				}
			}
			return reason, mover
		}
	}
	reason = trimmed
	rule := holdrules.For(reason)
	mover = rule.Mover
	if mover == "" {
		mover = "drain"
	}
	return reason, mover
}

func populateAuthorityQueue(r *store.Reader, now time.Time, aq *briefAuthorityQueue) error {
	// D-OD13 / OBSTACLE: owner holds, scoped to currently blocked/held items via events_by_object.
	if hasItems, err := briefTableExists(r, "items"); err == nil && hasItems {
		var blockedIDs []string
		rows, err := r.Query(`SELECT item_id FROM items WHERE state IN ('blocked', 'held')`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if id != "" {
				blockedIDs = append(blockedIDs, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(blockedIDs) > 0 {
			if holds, _, err := obstacles.ReadForItems(r, blockedIDs, nil); err == nil {
				itemIDs := make([]string, 0, len(holds))
				for id, h := range holds {
					if h.Mover == "owner" || h.Kind == "access" || h.Kind == "owner" {
						itemIDs = append(itemIDs, id)
					}
				}
				sort.Strings(itemIDs)
				for _, id := range itemIDs {
					h := holds[id]
					since := ""
					if h.AtMS > 0 {
						since = time.UnixMilli(h.AtMS).UTC().Format(time.RFC3339)
					}
					aq.OwnerWaits = append(aq.OwnerWaits, briefOwnerWait{
						Kind:   h.Kind,
						ID:     h.ItemID,
						Reason: h.Reason,
						Since:  since,
					})
				}
			}
		}
	}

	// D-OD8 invariant remedies from active alarms.
	if activeAlarms, err := alarms.Read(r, now, nil); err == nil {
		rank := 1
		for _, a := range activeAlarms {
			if a.Command == "" {
				continue
			}
			aq.WhaleActions = append(aq.WhaleActions, briefWhaleAction{
				Kind:             "invariant-remedy",
				PriorityRank:     rank,
				ID:               a.Key(),
				Summary:          a.Cause,
				SuggestedCommand: a.Command,
			})
			rank++
		}
	}
	return nil
}

func populateWastedWork1H(r *store.Reader, storePath string, now time.Time, ww *briefWastedWork1H) error {
	cutoffMS := now.Add(-1 * time.Hour).UnixMilli()

	var totalGateMS int64
	var landings int

	// Scan each event kind in descending seq order using events_by_kind(kind, seq)
	// and stop as soon as ts < cutoffMS.
	if err := scanRecentEventsByKind(r, "gate.verdict", cutoffMS, func(_ int64, payload []byte) {
		var v struct {
			Result     string `json:"result"`
			DurationMS int64  `json:"duration_ms"`
		}
		if json.Unmarshal(payload, &v) == nil {
			totalGateMS += v.DurationMS
			if v.Result != "pass" {
				ww.RegateCount++
			}
		}
	}); err != nil {
		return err
	}

	if err := scanRecentEventsByKind(r, "land.landing", cutoffMS, func(_ int64, payload []byte) {
		var l struct {
			Result string `json:"result"`
		}
		if json.Unmarshal(payload, &l) == nil {
			switch l.Result {
			case "landed":
				landings++
			case "squash-conflict":
				ww.SquashConflicts++
			}
		}
	}); err != nil {
		return err
	}

	type heavyEvt struct {
		ts      int64
		outcome string
	}
	var heavyDesc []heavyEvt
	if err := scanRecentEventsByKind(r, "drain.heavy-progress", cutoffMS, func(ts int64, payload []byte) {
		var h struct {
			Phase   string `json:"phase"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(payload, &h) == nil {
			heavyDesc = append(heavyDesc, heavyEvt{ts: ts, outcome: h.Outcome})
		}
	}); err != nil {
		return err
	}

	var redStartMS int64
	var redTotalMS int64
	for i := len(heavyDesc) - 1; i >= 0; i-- {
		switch heavyDesc[i].outcome {
		case "red":
			if redStartMS == 0 {
				redStartMS = heavyDesc[i].ts
			}
		case "green":
			if redStartMS > 0 {
				redTotalMS += heavyDesc[i].ts - redStartMS
				redStartMS = 0
			}
		}
	}
	if redStartMS > 0 {
		redTotalMS += now.UnixMilli() - redStartMS
	}
	if landings > 0 {
		ww.GateMinutesPerLanding = float64(totalGateMS) / 60000.0 / float64(landings)
	}
	if redTotalMS > 0 {
		ww.TrunkRedMinutes = float64(redTotalMS) / 60000.0
	}

	var idleStartMS int64
	var idleTotalMS int64
	telemetrySamples, err := telemetry.ReadTelemetryWindow(context.Background(), filepath.Join(filepath.Dir(storePath), "telemetry.db"), time.UnixMilli(0), now.Add(time.Millisecond), "drain.slot-idle", "drain.slot-idle-cleared")
	if err != nil {
		return err
	}
	if len(telemetrySamples) > 0 {
		for _, sample := range telemetrySamples {
			if sample.TSMillis < cutoffMS {
				if sample.Kind == "drain.slot-idle" {
					idleStartMS = cutoffMS
				} else {
					idleStartMS = 0
				}
				continue
			}
			switch sample.Kind {
			case "drain.slot-idle":
				if idleStartMS == 0 {
					idleStartMS = sample.TSMillis
				}
			case "drain.slot-idle-cleared":
				if idleStartMS > 0 {
					idleTotalMS += sample.TSMillis - idleStartMS
					idleStartMS = 0
				}
			}
		}
	} else if priorRows, err := r.Query(`SELECT kind FROM events WHERE kind IN ('drain.slot-idle', 'drain.slot-idle-cleared') AND ts < ? ORDER BY seq DESC LIMIT 1`, cutoffMS); err != nil {
		return err
	} else {
		if priorRows.Next() {
			var kind string
			if err := priorRows.Scan(&kind); err != nil {
				priorRows.Close()
				return err
			}
			if kind == "drain.slot-idle" {
				idleStartMS = cutoffMS
			}
		}
		if err := priorRows.Err(); err != nil {
			priorRows.Close()
			return err
		}
		priorRows.Close()
	}

	type idleEvt struct {
		ts   int64
		kind string
	}
	var idleAsc []idleEvt
	if len(telemetrySamples) == 0 {
		if rows, err := r.Query(`SELECT ts, kind FROM events WHERE kind IN ('drain.slot-idle', 'drain.slot-idle-cleared') AND ts >= ? ORDER BY seq ASC`, cutoffMS); err != nil {
			return err
		} else {
			for rows.Next() {
				var evt idleEvt
				if err := rows.Scan(&evt.ts, &evt.kind); err != nil {
					rows.Close()
					return err
				}
				idleAsc = append(idleAsc, evt)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
	}
	for _, evt := range idleAsc {
		switch evt.kind {
		case "drain.slot-idle":
			if idleStartMS == 0 {
				idleStartMS = evt.ts
			}
		case "drain.slot-idle-cleared":
			if idleStartMS > 0 {
				idleTotalMS += evt.ts - idleStartMS
				idleStartMS = 0
			}
		}
	}
	if idleStartMS > 0 {
		idleTotalMS += now.UnixMilli() - idleStartMS
	}
	if idleTotalMS > 0 {
		ww.IdleWithReadyMinutes = float64(idleTotalMS) / 60000.0
	}
	return nil
}

func scanRecentEventsByKind(r *store.Reader, kind string, cutoffMS int64, fn func(ts int64, payload []byte)) error {
	rows, err := r.Query(`SELECT ts, payload FROM events WHERE kind = ? ORDER BY seq DESC`, kind)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var ts int64
		var payload []byte
		if err := rows.Scan(&ts, &payload); err != nil {
			return err
		}
		if ts < cutoffMS {
			break
		}
		fn(ts, payload)
	}
	return rows.Err()
}

func populateAlerts(ctx context.Context, s *store.Store, root, rulesDir string, brief *operatorBrief) error {
	var fileRules []watch.Rule
	if info, err := os.Stat(rulesDir); err == nil && info.IsDir() {
		if loaded, err := watch.LoadRules(rulesDir); err == nil {
			fileRules = loaded
		}
	}
	ruleByID := make(map[string]watch.Rule, len(fileRules))
	for _, r := range fileRules {
		ruleByID[r.ID] = r
	}

	eval := watch.Evaluator{
		Store: s,
		Rules: fileRules,
		Root:  root,
	}
	st, err := eval.ReadStatusWithOptions(ctx, func(string) (bool, error) { return false, nil }, watch.StatusOptions{OnlyUnsettled: true})
	if err != nil {
		return err
	}

	brief.Alerts.LiveUnsettledCount = st.Summary.LiveUnsettled
	brief.Alerts.HistoricalUnsettledCount = st.Summary.HistoricalUnsettled

	// Look up updated_at only for auto-item alerts that have a linked item.
	itemUpdated := map[string]int64{}
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		hasItems, err := briefTableExists(r, "items")
		if err != nil || !hasItems {
			return err
		}
		for _, a := range st.Alerts {
			id := a.LinkedItemID
			if id == "" && a.ItemID != nil {
				id = *a.ItemID
			}
			if id == "" {
				continue
			}
			if _, seen := itemUpdated[id]; seen {
				continue
			}
			var upd int64
			if r.QueryRow(`SELECT COALESCE(updated_at, 0) FROM items WHERE item_id = ?`, id).Scan(&upd) == nil {
				itemUpdated[id] = upd
			}
		}
		return nil
	})

	for _, a := range st.Alerts {
		itemID := a.LinkedItemID
		if itemID == "" && a.ItemID != nil {
			itemID = *a.ItemID
		}
		rule, hasRule := ruleByID[a.RuleID]
		isAutoItem := (hasRule && rule.Delivery.Remediation == watch.RemediationAutoItem) || itemID != ""
		if isAutoItem {
			lastAct := ""
			if upd := itemUpdated[itemID]; upd > 0 {
				lastAct = time.UnixMilli(upd).UTC().Format(time.RFC3339)
			}
			brief.Alerts.AutoItems = append(brief.Alerts.AutoItems, briefAutoItemAlert{
				AlertID:        a.ID,
				RuleID:         a.RuleID,
				Subject:        a.Subject,
				ItemID:         itemID,
				ItemState:      a.LinkedItemState,
				Quiet:          a.QuietActive,
				QuietWakeCause: a.QuietWakeCause,
				LastActivityAt: lastAct,
			})
			continue
		}

		rung := a.EscalationRung
		if rung == 0 {
			rung = 2
			if a.EscalatedTo == "owner" {
				rung = 3
			} else if strings.HasPrefix(a.Subject, "fixer-main-") || a.RuleID == "drain-trunk-fixer-filed" {
				rung = 1
			}
		}
		brief.Alerts.Escalated = append(brief.Alerts.Escalated, briefEscalatedAlert{
			AlertID:         a.ID,
			RuleID:          a.RuleID,
			Subject:         a.Subject,
			Rung:            rung,
			EscalatedTo:     a.EscalatedTo,
			OpenedAt:        a.Opened,
			OccurrenceCount: a.OccurrenceCount,
			RemedyCommand:   "",
		})
	}
	return nil
}

package main

import (
	"context"
	"encoding/json"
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

	// Look up item seats, express flags, and run start times.
	hasItems, err := briefTableExists(r, "items")
	if err != nil {
		return err
	}
	itemSeat := map[string]string{}
	itemExpress := map[string]bool{}
	if hasItems {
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
		if rows, err := r.Query(fmt.Sprintf(`SELECT item_id, %s, %s FROM items`, seatCol, expCol)); err == nil {
			for rows.Next() {
				var id, seat string
				var exp int
				if rows.Scan(&id, &seat, &exp) == nil {
					itemSeat[id] = seat
					itemExpress[id] = exp != 0
				}
			}
			rows.Close()
		}
	}

	runStart := map[string]int64{}
	if hasStartedAt, err := briefTableHasColumn(r, "runs", "started_at"); err == nil && hasStartedAt {
		if rows, err := r.Query(`SELECT run_id, COALESCE(started_at, 0) FROM runs`); err == nil {
			for rows.Next() {
				var id string
				var st int64
				if rows.Scan(&id, &st) == nil {
					runStart[id] = st
				}
			}
			rows.Close()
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

	if rows, err := r.Query(`SELECT lane_id FROM lanes WHERE state = 'draining' ORDER BY lane_id ASC`); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				brief.Capacity.DrainingLanes = append(brief.Capacity.DrainingLanes, id)
			}
		}
		rows.Close()
	}

	return nil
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

	// Build latest run per item if runs table exists.
	latestRun := map[string]struct {
		runID string
		lane  string
	}{}
	if hasRuns, err := briefTableExists(r, "runs"); err == nil && hasRuns {
		if rows, err := r.Query(`SELECT item_id, run_id, COALESCE(lane_id, '') FROM runs ORDER BY rowid ASC`); err == nil {
			for rows.Next() {
				var itemID, runID, laneID string
				if rows.Scan(&itemID, &runID, &laneID) == nil {
					latestRun[itemID] = struct {
						runID string
						lane  string
					}{runID: runID, lane: laneID}
				}
			}
			rows.Close()
		}
	}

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
			lr := latestRun[itemID]
			stalled := state == "blocked" || (!liveWorkerItems[itemID] && updatedAt > 0 && now.Sub(time.UnixMilli(updatedAt)) > briefFixerStallAge)
			brief.Trunk.ActiveFixers = append(brief.Trunk.ActiveFixers, briefActiveFixer{
				ItemID:         itemID,
				State:          state,
				Lane:           lr.lane,
				RunID:          lr.runID,
				AgeSeconds:     ageSec,
				LastActivityAt: lastAct,
				Stalled:        stalled,
			})
		}

		if state == "blocked" || (state == "in-queue" && waitingOn != "") {
			reason := waitingOn
			if reason == "" {
				reason = "blocked"
			}
			rule := holdrules.For(reason)
			mover := rule.Mover
			if mover == "" {
				mover = "drain"
			}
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

func populateAuthorityQueue(r *store.Reader, now time.Time, aq *briefAuthorityQueue) error {
	// D-OD13 / OBSTACLE: owner holds.
	if hasItems, err := briefTableExists(r, "items"); err == nil && hasItems {
		if holds, _, err := obstacles.Read(r); err == nil {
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

func populateWastedWork1H(r *store.Reader, now time.Time, ww *briefWastedWork1H) error {
	cutoffMS := now.Add(-1 * time.Hour).UnixMilli()
	rows, err := r.Query(`SELECT kind, ts, payload FROM events WHERE ts >= ? AND kind IN ('gate.verdict', 'land.landing', 'drain.heavy-progress') ORDER BY seq ASC`, cutoffMS)
	if err != nil {
		return err
	}
	defer rows.Close()

	var totalGateMS int64
	var gateVerdicts int
	var landings int
	var redStartMS int64
	var redTotalMS int64

	for rows.Next() {
		var kind string
		var ts int64
		var payload []byte
		if err := rows.Scan(&kind, &ts, &payload); err != nil {
			return err
		}
		switch kind {
		case "gate.verdict":
			gateVerdicts++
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
		case "land.landing":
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
		case "drain.heavy-progress":
			var h struct {
				Phase   string `json:"phase"`
				Outcome string `json:"outcome"`
			}
			if json.Unmarshal(payload, &h) == nil {
				switch h.Outcome {
				case "red":
					if redStartMS == 0 {
						redStartMS = ts
					}
				case "green":
					if redStartMS > 0 {
						redTotalMS += ts - redStartMS
						redStartMS = 0
					}
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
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
	_ = gateVerdicts
	return nil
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

	// Look up item states for any linked items.
	itemStates := map[string]struct {
		state     string
		updatedAt int64
	}{}
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		if hasItems, err := briefTableExists(r, "items"); err == nil && hasItems {
			if rows, err := r.Query(`SELECT item_id, state, updated_at FROM items`); err == nil {
				for rows.Next() {
					var id, state string
					var upd int64
					if rows.Scan(&id, &state, &upd) == nil {
						itemStates[id] = struct {
							state     string
							updatedAt int64
						}{state: state, updatedAt: upd}
					}
				}
				rows.Close()
			}
		}
		return nil
	})

	for _, a := range st.Alerts {
		if a.State == "resolved" {
			brief.Alerts.HistoricalUnsettledCount++
		}

		rule, hasRule := ruleByID[a.RuleID]
		isAutoItem := (hasRule && rule.Delivery.Remediation == watch.RemediationAutoItem) || (a.ItemID != nil && *a.ItemID != "")
		if isAutoItem {
			itemID := ""
			if a.ItemID != nil {
				itemID = *a.ItemID
			}
			it := itemStates[itemID]
			quiet := it.state == "in-queue" || it.state == "running"
			wakeCause := ""
			if it.state == "blocked" {
				wakeCause = "linked-item-blocked"
			} else if it.state == "closed" {
				wakeCause = "linked-item-closed"
			}
			lastAct := ""
			if it.updatedAt > 0 {
				lastAct = time.UnixMilli(it.updatedAt).UTC().Format(time.RFC3339)
			}
			if a.State != "resolved" && !quiet {
				brief.Alerts.LiveUnsettledCount++
			} else if quiet && a.State != "resolved" {
				brief.Alerts.HistoricalUnsettledCount++
			}
			brief.Alerts.AutoItems = append(brief.Alerts.AutoItems, briefAutoItemAlert{
				AlertID:        a.ID,
				RuleID:         a.RuleID,
				Subject:        a.Subject,
				ItemID:         itemID,
				ItemState:      it.state,
				Quiet:          quiet,
				QuietWakeCause: wakeCause,
				LastActivityAt: lastAct,
			})
			continue
		}

		if a.State != "resolved" {
			brief.Alerts.LiveUnsettledCount++
		}
		rung := 2
		if a.EscalatedTo == "owner" {
			rung = 3
		} else if strings.HasPrefix(a.Subject, "fixer-main-") || a.RuleID == "drain-trunk-fixer-filed" {
			rung = 1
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

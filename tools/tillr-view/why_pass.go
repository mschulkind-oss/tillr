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
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// /why shows the loop's last recorded pass instead of planning again. The planner folds the
// store's whole event log (10 to 50 seconds on the live store), and the loop writes every few
// seconds, so a recomputed answer was nearly never cached. The loop already records each
// decision it makes in `dispatches` (decision_id, action, reason, lane, run, seat, pass_id),
// and each pass in `drain_passes`; this reads both with indexed or single-scan queries.
//
// A recorded pass applies the decisions it acted on, not one per item, so an item's row is
// its newest recorded decision, and the pass named in the answer is the newest pass: the
// answer is "what the loop last said", with the pass's age beside it. Queued items with no
// recorded decision because every lane they can use is busy say they are waiting for a lane;
// an item the loop has not looked at yet says so.

// whyPassDecision is the `decision` object of a row read from the record.
type whyPassDecision struct {
	DecisionID string `json:"decision_id"`
	Action     string `json:"action"`
	Reason     string `json:"reason"`
	Position   string `json:"position"`
	Seat       string `json:"seat,omitempty"`
	PassID     string `json:"pass_id,omitempty"`
	LaneID     string `json:"lane_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
}

type whyPassRow struct {
	waitingRow
	State     string           `json:"state"`
	Reason    string           `json:"reason"`
	WaitingOn []string         `json:"waiting_on"`
	Decision  *whyPassDecision `json:"decision,omitempty"`
}

// whySource says where the answer came from, so a reader can tell a recorded pass from a
// fresh plan and why the plan was used.
type whySource struct {
	Kind     string `json:"kind"` // "pass" or "planner"
	PassID   string `json:"pass_id,omitempty"`
	PassAtMS int64  `json:"pass_at_ms,omitempty"`
	AgeS     int64  `json:"age_s"`
	Fallback string `json:"fallback,omitempty"`
	Text     string `json:"text"`
}

// passFallback is why the recorded pass was not used.
type passFallback struct{ reason string }

func (f passFallback) Error() string { return f.reason }

// whyFromPass builds the /why answer from the last recorded pass. A passFallback error means
// the caller should plan instead.
func (s *server) whyFromPass(ctx context.Context, now time.Time) (json.RawMessage, int64, error) {
	scope, err := designRoadmapScope(s.root)
	if err != nil {
		return nil, 0, err
	}
	var doc map[string]any
	var head int64
	var passAt int64
	var passID string
	var declaredName string
	err = s.store.ReadTx(ctx, func(r *store.Reader) error {
		step := time.Now()
		mark := func(name string) { phase(ctx, name, map[string]any{"ms": msSince(time.Now, step)}); step = time.Now() }
		session, live, note, err := readLoopSession(r, now)
		mark("pass_session")
		if err != nil {
			return err
		}
		if !live {
			return passFallback{"no loop is running (" + note + ")"}
		}
		err = r.QueryRow(`SELECT tick_id, started_at FROM drain_passes ORDER BY started_at DESC LIMIT 1`).Scan(&passID, &passAt)
		if errors.Is(err, sql.ErrNoRows) || isMissingTable(err) {
			return passFallback{"no pass is recorded"}
		}
		if err != nil {
			return err
		}
		if head, err = r.EventHeadSeq(); err != nil {
			return err
		}
		storeLanes, knownLane, busy, err := passLanes(r, now)
		if err != nil {
			return err
		}
		refused, err := readLaneConditions(r)
		if err != nil {
			return err
		}
		lanes := session.Lanes
		lanesSource := "live loop"
		if lanes == nil {
			lanes = storeLanes
			if lanes == nil {
				lanes = []string{}
			}
			lanesSource = "store"
		}
		items, err := readItemsBase(r)
		if err != nil {
			return err
		}
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		mark("pass_items")
		var open []storeItem
		for _, it := range items {
			if !waitingTerminalFor(&declared.Parsed, it.Kind, it.State) {
				open = append(open, it)
			}
		}
		express, err := passExpressItems(r, open)
		if err != nil {
			return err
		}
		places := itemPlaces(open)
		started := time.Now()
		latest, err := readiness.ReadLatestDecisions(r)
		if err != nil {
			return err
		}
		phase(ctx, "pass_decisions", map[string]any{"ms": msSince(time.Now, started), "items": len(open)})
		for _, it := range open {
			d := latest[it.ItemID]
			if d.DecisionID == "" {
				continue
			}
			row := whyPassRecordedRow(it, places[it.ItemID], d)
			if row.Class == "moving" && row.LaneID != "" && !knownLane[row.LaneID] {
				busy[row.LaneID] = true
			}
		}
		refusedSet := map[string]bool{}
		for lane := range refused {
			refusedSet[lane] = true
		}
		laneCtx := passLaneContext{
			offered:      lanes,
			busy:         busy,
			refused:      refusedSet,
			express:      express,
			lastLookedAt: max(passAt, session.RefreshedAtMS),
			passAt:       passAt,
		}
		rows := make([]whyPassRow, 0, len(open))
		for _, it := range open {
			rows = append(rows, whyPassItemRow(it, places[it.ItemID], latest[it.ItemID], laneCtx))
		}
		sortPassRows(rows)
		if err := decorateWhyPassSplits(r, rows); err != nil {
			return err
		}
		active, err := readAlarms(r, s.root, s.policyRef, now)
		if err != nil {
			return err
		}
		mark("pass_alarms")
		designs, err := waitingDesignWithoutItems(r, scope)
		if err != nil {
			return err
		}
		declaredName = declared.Name
		summary := passSummary(rows, lanes, busy, active)
		doc = map[string]any{
			"alarms": active, "definition": declared.Name, "event_head_seq": head,
			"lanes": lanes, "lanes_source": lanesSource, "rows": rows,
			"summary": summary, "designs_waiting": nonNil(designs),
		}
		if nowStatus := passNoOrderedWork(summary, rows); nowStatus != nil {
			doc["no_ordered_work"] = nowStatus
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	// Read trunk proof after ReadTx closes so git and secondary store reads never pin WAL.
	trunkStarted := time.Now()
	trunk, line := whyTrunkStatus(ctx, s.root, s.storePath, declaredName, now)
	phase(ctx, "pass_trunk", map[string]any{"ms": msSince(time.Now, trunkStarted)})
	if trunk != nil {
		doc["trunk"], doc["trunk_line"] = trunk, line
	}
	age := now.UnixMilli() - passAt
	if age < 0 {
		age = 0
	}
	doc["source"] = whySource{Kind: "pass", PassID: passID, PassAtMS: passAt, AgeS: age / 1000,
		Text: fmt.Sprintf("as of pass %s, %d s ago", passID, age/1000)}
	raw, err := json.Marshal(doc)
	return raw, head, err
}

func nonNil(rows []waitingRow) []waitingRow {
	if rows == nil {
		return []waitingRow{}
	}
	return rows
}

type passLaneContext struct {
	offered      []string
	busy         map[string]bool
	refused      map[string]bool
	express      map[string]bool
	lastLookedAt int64
	passAt       int64
}

func passLanes(r *store.Reader, now time.Time) ([]string, map[string]bool, map[string]bool, error) {
	known := map[string]bool{}
	busy := map[string]bool{}
	hasLifecycle, err := lanestate.LifecycleColumn(r)
	if err != nil {
		return nil, nil, nil, err
	}
	rows, err := r.Query(`SELECT lane_id, state, leased_until FROM lanes WHERE ` + lanestate.LifecycleExpr(hasLifecycle) + ` <> 'retired' ORDER BY lane_id`)
	if isMissingTable(err) {
		return nil, known, busy, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	var ids []string
	nowMS := now.UnixMilli()
	for rows.Next() {
		var id, state string
		var until sql.NullInt64
		if err := rows.Scan(&id, &state, &until); err != nil {
			return nil, nil, nil, err
		}
		ids = append(ids, id)
		known[id] = true
		if state == "leased" && (!until.Valid || until.Int64 > nowMS) {
			busy[id] = true
		}
	}
	return ids, known, busy, rows.Err()
}

func passExpressItems(r *store.Reader, open []storeItem) (map[string]bool, error) {
	stored := map[string]bool{}
	var hasExpress bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('items') WHERE name='express')`).Scan(&hasExpress); err != nil {
		return nil, err
	}
	if hasExpress {
		rows, err := r.Query(`SELECT item_id FROM items WHERE COALESCE(express, 0) <> 0 AND state NOT IN (?, ?, ?)`, itemmeta.StateLanded, itemmeta.StateClosed, itemmeta.StateResolvedElsewhere)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			stored[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	ideas, err := ideaIDs(r)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, it := range open {
		if !docshare.IsCommentItem(it.ItemID) && (stored[it.ItemID] || ideas[it.ItemID] || strings.HasPrefix(it.ItemID, "item-idea-") || strings.HasPrefix(it.ItemID, "sync-remote-")) {
			out[it.ItemID] = true
		}
	}
	return out, nil
}

func whyPassItemRow(it storeItem, place int, d readiness.ItemDecision, lanes passLaneContext) whyPassRow {
	if d.DecisionID != "" {
		return whyPassRecordedRow(it, place, d)
	}
	row := whyPassRow{State: it.State, WaitingOn: []string{}}
	row.Place, row.ItemID, row.Kind, row.ClassSource = place, it.ItemID, it.Kind, "rule"
	if hold, held := readiness.CheckNoLaneHold(place, it.State, it.UpdatedAtMS, docshare.IsCommentItem(it.ItemID), lanes.express[it.ItemID], lanes.lastLookedAt, lanes.passAt, lanes.offered, lanes.refused, lanes.busy); held {
		row.Position = hold.Position
		row.Class, row.Where, row.Reason = hold.Class, hold.Where, hold.Reason
		row.Why, row.Mover = hold.Why, hold.Mover
		row.HumanPhrase = holdrules.For(hold.Reason).HumanPhrase
		row.Since = time.UnixMilli(hold.SinceMS).UTC().Format(time.RFC3339Nano)
		row.WaitingOn = append(row.WaitingOn, hold.WaitingOn...)
		return row
	}
	row.Class, row.Where, row.Why, row.Mover, row.Since = "waits on the loop", "queue", "not yet planned", "the next pass", "no pass yet"
	row.Reason = row.Why
	return row
}

func whyPassRecordedRow(it storeItem, place int, d readiness.ItemDecision) whyPassRow {
	hold := readiness.ResolvePassHold(d)
	row := whyPassRow{State: it.State, WaitingOn: append([]string{}, hold.WaitingOn...)}
	row.Place, row.ItemID, row.Kind, row.ClassSource = place, it.ItemID, it.Kind, "pass"
	row.Class, row.Where, row.Mover = hold.Class, hold.Where, hold.Mover
	row.Position, row.Reason, row.Why = hold.Position, hold.Reason, hold.Why
	reason := hold.Reason
	if reason == "" {
		reason = d.Reason
	}
	row.HumanPhrase = holdrules.For(reason).HumanPhrase
	switch {
	case reason == "report-missing" || strings.HasPrefix(reason, "report-missing:"):
		row.HumanPhrase = holdrules.For("report-missing").HumanPhrase
		row.Why = "worker exited without writing its summary report"
		if _, rest, ok := strings.Cut(reason, ":"); ok && strings.TrimSpace(rest) != "" {
			row.Why += ": " + strings.TrimSpace(rest)
		}
		if d.RunID != "" {
			row.Mover = fmt.Sprintf("drain; authorize a retry: tillr drain retry --item %s --run %s", it.ItemID, d.RunID)
		} else {
			row.Mover = fmt.Sprintf("drain; authorize a retry: tillr drain retry --item %s --run <its latest finished run>", it.ItemID)
		}
	case reason == "classify-no-decision" || strings.HasPrefix(reason, "classify-no-decision:"):
		row.Class = "waits on work"
		row.Where = "queue"
		row.HumanPhrase = "Classification declined to decide; retrying with expanded context"
		row.Why = "classification declined to decide; retrying with expanded context"
		if _, rest, ok := strings.Cut(reason, ":"); ok && strings.TrimSpace(rest) != "" {
			row.Why += ": " + strings.TrimSpace(rest)
		}
		row.Mover = "drain; retry classification with expanded context"
	}
	row.LaneID, row.RunID = d.LaneID, d.RunID
	row.Since = time.UnixMilli(hold.SinceMS).UTC().Format(time.RFC3339Nano)
	row.Decision = &whyPassDecision{DecisionID: d.DecisionID, Action: d.Action, Reason: d.Reason, Position: hold.Position,
		Seat: d.Seat, PassID: d.PassID, LaneID: d.LaneID, RunID: d.RunID}
	return row
}

func sortPassRows(rows []whyPassRow) {
	less := func(a, b whyPassRow) bool {
		if (a.Place == 0) != (b.Place == 0) {
			return a.Place != 0
		}
		if a.Place != b.Place {
			return a.Place < b.Place
		}
		return a.ItemID < b.ItemID
	}
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && less(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

// passSummary tallies the rows the way the planner's summary partitions them.
func passSummary(rows []whyPassRow, offered []string, busyLanes map[string]bool, active []alarms.Alarm) map[string]any {
	held := map[string]int{}
	running, ready, owner, drainNext, design := 0, 0, 0, 0, 0
	movingBusy := map[string]bool{}
	for _, row := range rows {
		switch {
		case row.Class == "moving":
			running++
			if row.LaneID != "" {
				movingBusy[row.LaneID] = true
			}
			continue
		case row.Class == "ready":
			ready++
			continue
		}
		held[row.Reason]++
		switch {
		case strings.HasPrefix(row.Mover, "owner"):
			owner++
		case strings.Contains(row.Mover, "design seat"):
			design++
		default:
			drainNext++
		}
	}
	offeredCount, busyCount := 0, 0
	seen := map[string]bool{}
	for _, lane := range offered {
		if lane == "" || seen[lane] {
			continue
		}
		seen[lane] = true
		offeredCount++
		if busyLanes[lane] {
			busyCount++
		}
	}
	if offeredCount == 0 {
		busyCount = len(movingBusy)
	}
	return map[string]any{"alarms": active, "running": running, "could_run": ready, "held": held,
		"owner_waiting": owner, "drain_next": drainNext, "design_next": design,
		"lanes_offered": offeredCount, "lanes_busy": busyCount}
}

func passNoOrderedWork(summary map[string]any, rows []whyPassRow) *noOrderedWorkStatus {
	intVal := func(k string) int {
		v, _ := summary[k].(int)
		return v
	}
	if intVal("lanes_busy") > 0 || intVal("running") > 0 || intVal("could_run") > 0 ||
		intVal("drain_next") > 0 || intVal("design_next") > 0 {
		return nil
	}
	blockingItems := map[string]bool{}
	linkSet := map[string]bool{}
	var blockers []noOrderedWorkBlocker
	for _, row := range rows {
		if len(row.QuestionRefs) > 0 {
			blockingItems[row.ItemID] = true
			for _, q := range row.QuestionRefs {
				if q.Ref != "" {
					linkSet[q.Ref] = true
				}
				blockers = append(blockers, noOrderedWorkBlocker{
					ItemID: row.ItemID,
					Kind:   "open-question",
					Ref:    q.Ref,
					Title:  q.Title,
					Reason: q.Reason,
					Mover:  row.Mover,
				})
			}
			continue
		}
		if strings.HasPrefix(row.Mover, "owner") {
			blockingItems[row.ItemID] = true
			blockers = append(blockers, noOrderedWorkBlocker{
				ItemID: row.ItemID,
				Kind:   "owner-hold",
				Reason: row.Why,
				Mover:  row.Mover,
			})
		}
	}
	links := make([]string, 0, len(linkSet))
	for ref := range linkSet {
		links = append(links, ref)
	}
	sort.Strings(links)
	sort.Slice(blockers, func(i, j int) bool {
		if blockers[i].ItemID != blockers[j].ItemID {
			return blockers[i].ItemID < blockers[j].ItemID
		}
		if blockers[i].Kind != blockers[j].Kind {
			return blockers[i].Kind < blockers[j].Kind
		}
		return blockers[i].Ref < blockers[j].Ref
	})
	n := len(blockingItems)
	msg := "no ordered work remains: queue is idle"
	if n == 1 {
		msg = "no ordered work: 1 entry waits on your rulings"
	} else if n > 1 {
		msg = fmt.Sprintf("no ordered work: %d entries wait on your rulings", n)
	}
	return &noOrderedWorkStatus{
		Idle:              true,
		Summary:           msg,
		BlockingEntries:   n,
		OpenQuestionLinks: links,
		Blockers:          blockers,
	}
}

// whyTrunkStatus answers the trunk's proof when the trunk is unproved, as the planner face does.
func whyTrunkStatus(ctx context.Context, root, storePath, def string, now time.Time) (*heavy.HeavyStatus, string) {
	if def != definition.GitLeanName {
		return nil, ""
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return nil, ""
	}
	status, err := heavy.ReadStatus(ctx, root, storePath)
	if err != nil || status.GreenCommit == "" && status.Result == "unjudged" {
		return nil, ""
	}
	line := heavy.UnprovedLine(status, now)
	if line == "" {
		return nil, ""
	}
	return &status, line
}

// withWhySource adds the source note to a planner answer and reshapes it to the slim form:
// closed work is dropped and design documents move to `designs_waiting`.
func withWhySource(raw json.RawMessage, fallback string) (json.RawMessage, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(document["rows"], &rows); err != nil {
		return nil, err
	}
	kept, designs := []json.RawMessage{}, []json.RawMessage{}
	for _, row := range rows {
		var probe struct {
			Class    string `json:"class"`
			Document string `json:"document"`
		}
		if err := json.Unmarshal(row, &probe); err != nil {
			return nil, err
		}
		switch {
		case probe.Document != "":
			designs = append(designs, row)
		case probe.Class != "done":
			kept = append(kept, row)
		}
	}
	document["rows"], _ = json.Marshal(kept)
	document["designs_waiting"], _ = json.Marshal(designs)
	source, _ := json.Marshal(whySource{Kind: "planner", Fallback: fallback,
		Text: "planned just now: " + fallback})
	document["source"] = source
	return json.Marshal(document)
}

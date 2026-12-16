package readiness

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// ItemDecision is the drain's recorded decision for one item, read from `dispatches` with
// audit-only identity/grant holds filtered out.
type ItemDecision struct {
	DecisionID   string
	Action       string
	Reason       string
	DispatchedMS int64
	SinceMS      int64
	LaneID       string
	RunID        string
	Seat         string
	PassID       string
	DeferredBy   string
}

// HoldCause is a post-run hold's recorded cause statement (stage and normalized error).
type HoldCause struct {
	Stage string `json:"stage"`
	Error string `json:"error"`
	RunID string `json:"run_id,omitempty"`
}

// HoldView is the drain's resolved presentation of a held or recorded-decision item.
type HoldView struct {
	Reason        string
	Class         string
	Where         string
	Mover         string
	Why           string
	RuleWhere     string
	SinceMS       int64
	Cause         *HoldCause
	CauseNote     string
	CyclePath     []string
	MissingTarget string
}

// PassHold is the drain's resolved hold/state for one item in a recorded pass (`why --pass`).
type PassHold struct {
	Position  string
	Class     string
	Where     string
	Mover     string
	Reason    string
	Why       string
	SinceMS   int64
	WaitingOn []string
}

var postRunHoldReasons = map[string]bool{
	"boundary-scope-escape": true, "candidate-no-op": true, "conflict-exhausted": true,
	"gate-failed": true, "report-missing": true, "run-unjudged": true, "run-link-missing": true,
}

func isMissingColumn(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such column")
}

// ReadStoppedRun answers whether a run has been orphaned/stopped without a subsequent resume,
// and when that stop occurred.
func ReadStoppedRun(r *store.Reader, runID string) (int64, bool, error) {
	var kind string
	var at int64
	err := r.QueryRow(`SELECT kind, ts FROM events WHERE object_type = 'run' AND object_id = ?
  AND kind IN ('drain.orphaned', 'run.resume') ORDER BY seq DESC LIMIT 1`, runID).Scan(&kind, &at)
	if IsMissingTable(err) || errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil || kind != "drain.orphaned" {
		return 0, false, err
	}
	return at, true, nil
}

// ReadItemDecision returns the newest non-audit decision for itemID and the start timestamp
// of the contiguous streak of that same (action, reason), excluding dispatch/retry launches
// tied with or recorded after stoppedRun's stop.
func ReadItemDecision(r *store.Reader, itemID, stoppedRun string, stoppedAt int64) (ItemDecision, bool, error) {
	var last ItemDecision
	// Old stores retain audit history for identity holds. Skip them for both the
	// current decision and its streak, without discarding an earlier valid hold.
	where := ` WHERE item_id = ? AND reason <> 'judge-grant-absent'
		AND NOT (action = 'hold' AND (reason = 'trunk-foreign-identity' OR reason GLOB 'trunk-foreign-identity: *'))`
	args := []any{itemID}
	if stoppedRun != "" {
		where += ` AND NOT (COALESCE(run_id, '') = ? AND action IN ('dispatch', 'retry') AND dispatched_at >= ?)`
		args = append(args, stoppedRun, stoppedAt)
	}
	selectLatest := func(column string) error {
		return r.QueryRow(`SELECT decision_id, action, reason, dispatched_at, `+column+`
   FROM dispatches`+where+` ORDER BY dispatched_at DESC, decision_id DESC LIMIT 1`, args...).
			Scan(&last.DecisionID, &last.Action, &last.Reason, &last.DispatchedMS, &last.DeferredBy)
	}
	err := selectLatest(`COALESCE(deferred_by, '')`)
	if isMissingColumn(err) {
		err = selectLatest(`''`)
	}
	if IsMissingTable(err) || errors.Is(err, sql.ErrNoRows) {
		return last, false, nil
	}
	if err != nil {
		return last, false, err
	}
	var brokenAt int64
	var brokenID string
	err = r.QueryRow(`SELECT dispatched_at, decision_id FROM dispatches`+where+`
  AND (action != ? OR reason != ?)
  ORDER BY dispatched_at DESC, decision_id DESC LIMIT 1`, append(args, last.Action, last.Reason)...).Scan(&brokenAt, &brokenID)
	var since int64
	if errors.Is(err, sql.ErrNoRows) {
		err = r.QueryRow(`SELECT dispatched_at FROM dispatches`+where+`
   ORDER BY dispatched_at, decision_id LIMIT 1`, args...).Scan(&since)
	} else if err == nil {
		err = r.QueryRow(`SELECT dispatched_at FROM dispatches`+where+`
   AND (dispatched_at, decision_id) > (?, ?)
   ORDER BY dispatched_at, decision_id LIMIT 1`, append(args, brokenAt, brokenID)...).Scan(&since)
	}
	last.SinceMS = since
	return last, true, err
}

// ReadLatestDecisions returns each open item's newest recorded non-audit decision in one scan
// of `dispatches`.
func ReadLatestDecisions(r *store.Reader) (map[string]ItemDecision, error) {
	have := map[string]bool{}
	info, err := r.Query(`SELECT name FROM pragma_table_info('dispatches')`)
	if err != nil {
		return nil, err
	}
	for info.Next() {
		var name string
		if err := info.Scan(&name); err != nil {
			info.Close()
			return nil, err
		}
		have[name] = true
	}
	info.Close()
	if len(have) == 0 {
		return nil, nil
	}
	column := func(name string) string {
		if have[name] {
			return "COALESCE(" + name + ",'')"
		}
		return "''"
	}
	rows, err := r.Query(`SELECT item_id, decision_id, action, reason, dispatched_at, `+column("lane_id")+`, `+column("run_id")+`,
 `+column("seat")+`, `+column("pass_id")+`, `+column("deferred_by")+` FROM (
  SELECT d.*, ROW_NUMBER() OVER (PARTITION BY d.item_id ORDER BY d.dispatched_at DESC, d.decision_id DESC) AS n
  FROM dispatches d WHERE d.item_id IN (SELECT item_id FROM items WHERE state NOT IN (?, ?, ?))
   AND d.reason <> 'judge-grant-absent'
   AND NOT (d.action = 'hold' AND (d.reason = 'trunk-foreign-identity' OR d.reason GLOB 'trunk-foreign-identity: *'))
 ) WHERE n = 1`, itemmeta.StateLanded, itemmeta.StateClosed, itemmeta.StateResolvedElsewhere)
	if IsMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ItemDecision{}
	for rows.Next() {
		var id string
		var d ItemDecision
		if err := rows.Scan(&id, &d.DecisionID, &d.Action, &d.Reason, &d.DispatchedMS, &d.LaneID, &d.RunID, &d.Seat, &d.PassID, &d.DeferredBy); err != nil {
			return nil, err
		}
		d.SinceMS = d.DispatchedMS
		out[id] = d
	}
	return out, rows.Err()
}

// ResolveHold applies the drain's hold rules and recorded drain-event details to a recorded
// item decision. Returns ok=false when a verdict has already lifted an `owner-only-owed` hold.
func ResolveHold(r *store.Reader, itemID string, d ItemDecision, ownerOwed bool) (HoldView, bool, error) {
	if d.Reason == "owner-only-owed" && !ownerOwed {
		return HoldView{}, false, nil
	}
	rule := holdrules.For(d.Reason)
	hv := HoldView{
		Reason:    d.Reason,
		Class:     rule.Class,
		Where:     rule.Where,
		RuleWhere: rule.Where,
		Mover:     rule.Mover,
		Why:       d.Reason,
		SinceMS:   d.SinceMS,
	}
	if strings.TrimSpace(hv.Why) == "" {
		hv.Why = "reason not recorded"
	}
	if err := readHoldCause(r, itemID, d, &hv); err != nil {
		return HoldView{}, false, err
	}
	if d.DeferredBy != "" {
		hv.Mover = d.DeferredBy
		if d.Reason == alarms.Window {
			hv.Mover = "operator; " + d.DeferredBy + ": " + strings.TrimPrefix(rule.Mover, "operator; ")
		}
		if d.Reason == alarms.Closed {
			hv.Mover = "drain; " + d.DeferredBy + ": the loop's probe of the closed backend"
		}
	}
	if d.Reason == "unrelated-failure-stop" {
		hv.Why, hv.Mover = readDispatchStopLine(r, d.DeferredBy, hv.Mover)
	}
	if d.Reason == "question-blocked" || d.Reason == "question-blocked-external" || d.Reason == "dependency-cycle" || d.Reason == "dependency-target-missing" {
		if d.DeferredBy != "" {
			hv.Why += ": " + d.DeferredBy
			switch d.Reason {
			case "dependency-cycle":
				for _, part := range strings.Split(d.DeferredBy, " -> ") {
					if p := strings.TrimSpace(part); p != "" {
						hv.CyclePath = append(hv.CyclePath, p)
					}
				}
			case "dependency-target-missing":
				if _, target, ok := strings.Cut(d.DeferredBy, " -> "); ok {
					hv.MissingTarget = strings.TrimSpace(target)
				} else {
					hv.MissingTarget = d.DeferredBy
				}
			}
		}
	}
	if (d.Reason == "diagnosis-ticket-held" || d.Reason == "diagnosis-fleet-suspended") && d.DeferredBy != "" {
		hv.Why = d.Reason + ": blocked by diagnosis ticket " + d.DeferredBy
		hv.Mover = "diagnosis ticket " + d.DeferredBy
	}
	if d.Reason == "shared-path-held" {
		var paths string
		err := r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.contended_paths'), '[]') FROM events
 WHERE kind='drain.decision' AND object_type='item' AND object_id=? AND json_valid(payload)
 ORDER BY seq DESC LIMIT 1`, itemID).Scan(&paths)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !IsMissingTable(err) {
			return HoldView{}, false, err
		}
		var files []string
		if json.Unmarshal([]byte(paths), &files) == nil && len(files) > 0 {
			hv.Why += ": " + strings.Join(files, ", ")
		}
	}
	if d.Reason == "eval-failed" || d.Reason == "judge-unreadable" || d.Reason == "words-missing" || d.Reason == "words-altered" || d.Reason == "idea-no-outcome" {
		var detail string
		err := r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events
 WHERE kind='drain.refusal' AND json_valid(payload) AND json_extract(payload,'$.item_id')=?
 AND json_extract(payload,'$.step')=? ORDER BY seq DESC LIMIT 1`, itemID, d.Reason).Scan(&detail)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !IsMissingTable(err) {
			return HoldView{}, false, err
		}
		if detail != "" {
			hv.Why += ": " + detail
		}
	}
	if d.Reason == "gate-stall-rerun" {
		detail, err := readGateStall(r, itemID)
		if err != nil {
			return HoldView{}, false, err
		}
		if detail != "" {
			hv.Why += ": " + detail
		}
	}
	return hv, true, nil
}

func readHoldCause(r *store.Reader, itemID string, d ItemDecision, hv *HoldView) error {
	reason, _, _ := strings.Cut(d.Reason, ":")
	if d.Action != "hold" || !postRunHoldReasons[reason] {
		return nil
	}
	var payload string
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = 'drain.hold-cause' AND object_id = ?
  AND json_extract(CASE WHEN json_valid(payload) THEN payload ELSE '{}' END, '$.decision_id') = ?
  ORDER BY seq DESC LIMIT 1`, itemID, d.DecisionID).Scan(&payload)
	var cause HoldCause
	switch {
	case IsMissingTable(err) || errors.Is(err, sql.ErrNoRows):
		hv.CauseNote = "no cause statement"
		return nil
	case err != nil:
		return err
	}
	if json.Unmarshal([]byte(payload), &cause) != nil || cause.Stage == "" {
		hv.CauseNote = "no cause statement"
		return nil
	}
	hv.Cause = &cause
	return nil
}

func readDispatchStopLine(r *store.Reader, defect, mover string) (string, string) {
	var payload string
	query := `SELECT payload FROM events WHERE kind = 'drain.dispatch-stop' AND object_id = ? ORDER BY seq DESC LIMIT 1`
	args := []any{defect}
	if defect == "" {
		query = `SELECT payload FROM events WHERE kind = 'drain.dispatch-stop' ORDER BY seq DESC LIMIT 1`
		args = nil
	}
	line := "unrelated-failure-stop: dispatch stopped; defect item " + defect + " releases it"
	if err := r.QueryRow(query, args...).Scan(&payload); err != nil {
		return line, mover
	}
	var stop struct {
		Stage      string   `json:"stage"`
		Error      string   `json:"error"`
		Items      []string `json:"items"`
		DefectItem string   `json:"defect_item"`
	}
	if json.Unmarshal([]byte(payload), &stop) != nil || stop.Stage == "" || len(stop.Items) < 2 || stop.DefectItem == "" {
		return line, mover
	}
	return fmt.Sprintf("dispatch stopped: %s failure %q holds %s and %s; defect item %s releases it", stop.Stage, stop.Error, stop.Items[0], stop.Items[1], stop.DefectItem), stop.DefectItem
}

func readGateStall(r *store.Reader, itemID string) (string, error) {
	var raw string
	err := r.QueryRow(`SELECT payload FROM events WHERE kind='drain.gate-stall' AND json_extract(payload,'$.candidate.item_id')=? ORDER BY seq DESC LIMIT 1`, itemID).Scan(&raw)
	if err == sql.ErrNoRows || IsMissingTable(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var hold struct {
		GatesInFlight int             `json:"gates_in_flight"`
		Observations  json.RawMessage `json:"observations"`
	}
	if err := json.Unmarshal([]byte(raw), &hold); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s; %d gates in flight at stall", hold.Observations, hold.GatesInFlight), nil
}

// ResolvePassHold maps a recorded pass decision to its PassHold presentation using the
// drain's holdrules table.
func ResolvePassHold(d ItemDecision) PassHold {
	out := PassHold{
		Position:  "held",
		Reason:    d.Reason,
		Why:       d.Reason,
		SinceMS:   d.DispatchedMS,
		WaitingOn: []string{},
	}
	if d.Action == "hold" {
		rule := holdrules.For(d.Reason)
		out.Class, out.Where, out.Mover = rule.Class, rule.Where, rule.Mover
		if d.DeferredBy != "" {
			out.Mover = d.DeferredBy
			out.WaitingOn = append(out.WaitingOn, d.DeferredBy)
		}
		if out.Class == "moving" {
			out.Position = "running"
		}
		return out
	}
	out.Position = "running"
	out.Class, out.Where, out.Mover = "ready", "queue", "the next pass"
	if d.RunID != "" {
		out.Class, out.Where, out.Mover = "moving", "lane", d.RunID
	}
	return out
}

// UsableLanes filters the loop's offered lanes to those an ordinary or express item can use.
func UsableLanes(offered []string, refused map[string]bool, isExpress bool) (lanes []string, plural string, singular string) {
	seen := map[string]bool{}
	var ordinary, all []string
	for _, lane := range offered {
		if lane == "" || seen[lane] || strings.HasPrefix(lane, "desk-") {
			continue
		}
		if refused[lane] {
			continue
		}
		seen[lane] = true
		all = append(all, lane)
		if !strings.HasPrefix(lane, "express-") {
			ordinary = append(ordinary, lane)
		}
	}
	if !isExpress {
		if len(ordinary) == 1 {
			return ordinary, "ordinary lane", "ordinary lane"
		}
		return ordinary, "ordinary lanes", "ordinary lane"
	}
	if len(ordinary) == 0 {
		if len(all) == 1 {
			return all, "express lane", "express lane"
		}
		return all, "express lanes", "express lane"
	}
	if len(all) == 1 {
		return all, "ordinary or express lane", "ordinary or express lane"
	}
	return all, "ordinary or express lanes", "ordinary or express lane"
}

// CheckNoLaneHold derives the `no-lane` hold for an in-queue item with no recorded decision
// when the loop has already looked past the item's update time and every usable lane is busy.
func CheckNoLaneHold(place int, state string, updatedAtMS int64, isComment, isExpress bool, lastLookedAt, passAt int64, offered []string, refused, busy map[string]bool) (PassHold, bool) {
	if state != "in-queue" || isComment || updatedAtMS > lastLookedAt {
		return PassHold{}, false
	}
	usable, poolPlural, poolSingular := UsableLanes(offered, refused, isExpress)
	if len(usable) == 0 {
		return PassHold{}, false
	}
	for _, lane := range usable {
		if !busy[lane] {
			return PassHold{}, false
		}
	}
	ahead := max(0, place-1)
	aheadText := fmt.Sprintf("%d items ahead", ahead)
	if ahead == 1 {
		aheadText = "1 item ahead"
	}
	laneList := strings.Join(usable, ", ")
	sinceMS := updatedAtMS
	if sinceMS <= 0 {
		sinceMS = passAt
	}
	return PassHold{
		Position:  "held",
		Class:     "waits on work",
		Where:     "queue",
		Reason:    "no-lane",
		Why:       fmt.Sprintf("waiting for a lane: queue place %d, %s; can use %s (%s)", place, aheadText, poolPlural, laneList),
		Mover:     fmt.Sprintf("a free %s (%s)", poolSingular, laneList),
		SinceMS:   sinceMS,
		WaitingOn: append([]string{}, usable...),
	}, true
}

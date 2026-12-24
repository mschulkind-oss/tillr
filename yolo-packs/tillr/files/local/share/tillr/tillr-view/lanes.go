package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// laneRow describes only recorded states. A completed command is not evidence that
// the next command is in progress; LastStep is deliberately the last finished step.
type laneRow struct {
	Progress      []progressClaim         `json:"progress"`
	ChildSessions map[string]childrenView `json:"child_sessions"`
	RunningNodes  int                     `json:"running_nodes,omitempty"`
	Nodes         []laneNode              `json:"nodes"`
	Pipeline      []pipelineStep          `json:"pipeline"`
	PipelineNote  string                  `json:"pipeline_note,omitempty"`
	History       []laneHistoryRun        `json:"history"`
	Usage         usageSum                `json:"usage"`
	LaneID        string                  `json:"lane_id"`
	Group         string                  `json:"group,omitempty"`
	GroupNote     string                  `json:"group_note,omitempty"`
	HeldItemID    string                  `json:"held_item_id,omitempty"`
	HeldRunID     string                  `json:"held_run_id,omitempty"`
	HeldReason    string                  `json:"held_reason,omitempty"`
	State         string                  `json:"state"`
	StateSinceMS  *int64                  `json:"state_since_ms"`
	RunID         string                  `json:"run_id"`
	ItemID        string                  `json:"item_id"`
	Seat          string                  `json:"seat"`
	// SeatSource says where Seat was read: "dispatch" (the seat the planner recorded on the
	// decision that started this run), "item" (the item's current seat, for a run whose
	// decision predates the dispatch column), or "none" — the item asked for no seat, and
	// the policy's default backend ran it. "none" is a recorded fact, not a missing record.
	SeatSource string `json:"seat_source"`
	Backend    string `json:"backend"`
	Attempt    int    `json:"attempt"`
	// Work is the item's work beside Attempt, which numbers allocations and so is not
	// a count of work done (item_progress.go).
	Work          itemProgress   `json:"work"`
	Outcome       string         `json:"outcome"`
	LastStep      string         `json:"last_step"`
	LastStepAtMS  *int64         `json:"last_step_at_ms"`
	LatestAction  laneAction     `json:"latest_action"`
	LogGrewAtMS   *int64         `json:"log_grew_at_ms"`
	ProgressClock *progressClock `json:"progress_clock,omitempty"`
	ProgressCell  string         `json:"progress_cell,omitempty"`
	Note          string         `json:"note,omitempty"`
	// Condition is the lane's standing staging refusal, when the drain took it out of
	// rotation (drain.lane-refused with no later drain.lane-restored). It is omitted for a
	// lane in rotation.
	Condition *laneCondition `json:"condition,omitempty"`
	// Hold is the standing refusal an adapter made of this lane's run before any model ran
	// (an item fault with reason adapter-refused, naming this run). Detail is the adapter's
	// own words; Mover is the operator's act. It is omitted for a run nothing refused.
	Hold *laneHold `json:"hold,omitempty"`
}

type laneHold struct {
	Reason string `json:"reason"`
	Detail string `json:"detail"`
	Mover  string `json:"mover"`
	AtMS   int64  `json:"at_ms"`
}

type laneAction struct {
	Kind  string `json:"kind"` // action, liveness, or unrecorded
	Text  string `json:"text"`
	AtMS  *int64 `json:"at_ms"`
	Clock string `json:"clock"` // observed, derived_clock, or no_clock
}

func defaultLaneRoot(storeDir string) string {
	legacy := filepath.Join(storeDir, "lanes")
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	return filepath.Join(storeDir, "items")
}

func lanesFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("lanes")
	path := fs.String("store", "", "the store to read (required)")
	loop := fs.String("loop-dir", "", "finished step directory (default: <store dir>/loop)")
	lanes := fs.String("lane-root", "", "lane stream directory (default: <store dir>/items, or <store dir>/lanes if it exists)")
	asJSON := fs.Bool("json", false, "print lane rows as JSON instead of a table")
	if code := parseStoreFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("lanes needs --store <path>")
	}
	if *loop == "" {
		*loop = filepath.Join(filepath.Dir(*path), "loop")
	}
	if *lanes == "" {
		*lanes = defaultLaneRoot(filepath.Dir(*path))
	}
	rows, err := readLaneRows(context.Background(), *path, *loop, *lanes, time.Now())
	if err != nil {
		var mismatch schemaMismatch
		if errors.As(err, &mismatch) {
			fmt.Fprintln(os.Stderr, err)
			return record.Envelope{}, record.ExitIncompatible
		}
		return record.Envelope{}, exitFor(err)
	}
	if *asJSON {
		err = json.NewEncoder(os.Stdout).Encode(rows)
	} else {
		err = printLanes(os.Stdout, rows)
	}
	if err != nil {
		return record.Envelope{}, exitFor(err)
	}
	return record.Envelope{}, record.ExitOK
}

const (
	laneGroupConfigured = "configured"
	laneGroupDraining   = "draining"
	laneGroupIdle       = "idle"
	laneGroupDesk       = "desk"
	drainingLaneNote    = "finishing old work, gets no new work"
)

func isDocumentDeskLane(laneID string) bool {
	return strings.HasPrefix(laneID, "desk-") && laneID != "desk-trunk-fixer"
}

func classifyLaneGroup(laneID, workState string, configuredSet map[string]bool, held map[string]lanestate.HeldLane) (string, string) {
	if len(configuredSet) == 0 {
		return "", ""
	}
	_, hasHeld := held[laneID]
	busy := hasHeld || workState != "idle"
	if configuredSet[laneID] {
		return laneGroupConfigured, ""
	}
	if isDocumentDeskLane(laneID) {
		if busy {
			return laneGroupDesk, ""
		}
		return laneGroupIdle, ""
	}
	if busy {
		return laneGroupDraining, drainingLaneNote
	}
	return laneGroupIdle, ""
}

func naturalLaneLess(a, b string) bool {
	pa, na, oka := splitNumericLane(a)
	pb, nb, okb := splitNumericLane(b)
	if oka && okb && pa == pb {
		return na < nb
	}
	return a < b
}

func splitNumericLane(id string) (string, int, bool) {
	i := strings.LastIndexByte(id, '-')
	if i < 0 || i == len(id)-1 {
		return "", 0, false
	}
	n, err := strconv.Atoi(id[i+1:])
	if err != nil {
		return "", 0, false
	}
	return id[:i+1], n, true
}

func ensureConfiguredStoreLanes(lanes []storeLane, configured []string, held map[string]lanestate.HeldLane) []storeLane {
	if len(configured) == 0 {
		return lanes
	}
	seen := make(map[string]bool, len(lanes))
	out := make([]storeLane, 0, len(lanes)+len(configured))
	for _, l := range lanes {
		seen[l.LaneID] = true
		out = append(out, l)
	}
	for _, id := range configured {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, storeLane{LaneID: id, State: "idle"})
		}
	}
	for id := range held {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, storeLane{LaneID: id, State: "idle"})
		}
	}
	return out
}

func laneGroupOrder(group string) int {
	switch group {
	case laneGroupConfigured:
		return 0
	case laneGroupDraining:
		return 1
	case laneGroupDesk:
		return 2
	case laneGroupIdle:
		return 3
	default:
		return 4
	}
}

// laneCapacityLine states configured versus busy lanes when the session records
// configured lanes, and otherwise counts ordinary and express lanes independently.
func laneCapacityLine(rows []laneRow) string {
	hasGroup := false
	for _, row := range rows {
		if row.Group != "" {
			hasGroup = true
			break
		}
	}
	if hasGroup {
		confTotal, confOrdinary, confExpress, confBusy := 0, 0, 0, 0
		draining, idle := 0, 0
		for _, row := range rows {
			switch row.Group {
			case laneGroupConfigured:
				confTotal++
				if strings.HasPrefix(row.LaneID, "express-") {
					confExpress++
				} else if !strings.HasPrefix(row.LaneID, "desk-") {
					confOrdinary++
				}
				if row.State != "idle" || row.HeldItemID != "" {
					confBusy++
				}
			case laneGroupDraining:
				draining++
			case laneGroupIdle:
				idle++
			}
		}
		confLabel := fmt.Sprintf("%d configured", confTotal)
		if confOrdinary > 0 && confExpress > 0 {
			confLabel = fmt.Sprintf("%d configured (%d ordinary, %d express)", confTotal, confOrdinary, confExpress)
		}
		busyTotal := confBusy + draining
		busyLabel := fmt.Sprintf("%d busy (%d of %d configured, 0 draining)", busyTotal, confBusy, confTotal)
		if draining > 0 {
			busyLabel = fmt.Sprintf("%d busy (%d of %d configured + %d draining old work)", busyTotal, confBusy, confTotal, draining)
		}
		return fmt.Sprintf("%s, %s · %d idle holding nothing", confLabel, busyLabel, idle)
	}

	ordinary, running, express, expressRunning := 0, 0, 0, 0
	for _, row := range rows {
		if strings.HasPrefix(row.LaneID, "desk-") {
			continue
		}
		if strings.HasPrefix(row.LaneID, "express-") {
			express++
			if row.State == "running" {
				expressRunning++
			}
		} else {
			ordinary++
			if row.State == "running" {
				running++
			}
		}
	}
	return fmt.Sprintf("%d of %d running, %d of %d express", running, ordinary, expressRunning, express)
}

// laneWorkState distinguishes active work from a terminal run whose lease is held
// while it settles. Parallel readers remain active even if their representative ended.
const pausedRunState = "paused"

func laneWorkState(lane storeLane, run storeRun) string {
	if lane.State != laneStateLeased {
		return "idle"
	}
	if len(lane.ActiveNodes) == 0 && (run.State == pausedRunState || (run.State == "interrupted" && run.EndCause == "restart")) {
		// A restart pauses a run's row; its continuation keeps that row until it finishes,
		// and claims the lane with a run.resume event newer than the row.
		if lane.ResumedSeq > run.EventSeq {
			return "running"
		}
		return "paused"
	}
	if len(lane.ActiveNodes) == 0 && run.State != "" && !isLiveRunState(run.State) {
		return "settling"
	}
	return "running"
}

func printLaneRow(w io.Writer, row laneRow) error {
	since := "—"
	if row.StateSinceMS != nil {
		since = time.UnixMilli(*row.StateSinceMS).UTC().Format(time.RFC3339Nano)
	}
	action := row.LatestAction.Text
	at := "—"
	if row.LatestAction.AtMS != nil {
		at = time.UnixMilli(*row.LatestAction.AtMS).UTC().Format(time.RFC3339Nano)
	}
	step := "—"
	if row.LastStepAtMS != nil {
		step = row.LastStep + " @ " + time.UnixMilli(*row.LastStepAtMS).UTC().Format(time.RFC3339Nano)
	}
	progress := ""
	if row.ProgressCell != "" {
		progress = " · " + row.ProgressCell
	}
	if _, err := fmt.Fprintf(w, "%s · %s since %s%s · %s · %s · %s · attempt %d · %s · %s · last finished %s · %s (%s, %s) @ %s\n", row.LaneID, row.State, since, progress, row.ItemID, row.Seat, row.Backend, row.Attempt, row.RunID, row.Outcome, step, action, row.LatestAction.Kind, row.LatestAction.Clock, at); err != nil {
		return err
	}
	if row.GroupNote != "" {
		if _, err := fmt.Fprintf(w, "  %s\n", row.GroupNote); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "  %s\n", row.Work.Text()); err != nil {
		return err
	}
	if h := row.Hold; h != nil {
		if _, err := fmt.Fprintf(w, "  held since %s: %s: %s. Mover: %s\n", time.UnixMilli(h.AtMS).UTC().Format(time.RFC3339), h.Reason, h.Detail, h.Mover); err != nil {
			return err
		}
	}
	if c := row.Condition; c != nil {
		if _, err := fmt.Fprintf(w, "  out of rotation since %s: %s: %s. Remedy: %s\n", time.UnixMilli(c.AtMS).UTC().Format(time.RFC3339), c.Reason, c.Detail, c.Remedy); err != nil {
			return err
		}
	}
	return nil
}

func printLanes(w io.Writer, rows []laneRow) error {
	if _, err := fmt.Fprintln(w, laneCapacityLine(rows)); err != nil {
		return err
	}
	hasGroup := false
	for _, row := range rows {
		if row.Group != "" {
			hasGroup = true
			break
		}
	}
	if !hasGroup {
		for _, row := range rows {
			if err := printLaneRow(w, row); err != nil {
				return err
			}
		}
		return nil
	}
	var configured, draining, desks []laneRow
	idleCount := 0
	for _, row := range rows {
		switch row.Group {
		case laneGroupConfigured:
			configured = append(configured, row)
		case laneGroupDraining:
			draining = append(draining, row)
		case laneGroupDesk:
			desks = append(desks, row)
		default:
			idleCount++
		}
	}
	if _, err := fmt.Fprintf(w, "Configured lanes (%d):\n", len(configured)); err != nil {
		return err
	}
	for _, row := range configured {
		if err := printLaneRow(w, row); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "Draining lanes (%d) — %s:\n", len(draining), drainingLaneNote); err != nil {
		return err
	}
	for _, row := range draining {
		if err := printLaneRow(w, row); err != nil {
			return err
		}
	}
	for _, row := range desks {
		if err := printLaneRow(w, row); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "Idle lanes holding nothing: %d folded\n", idleCount)
	return err
}

func readLaneRows(ctx context.Context, path, loop, lanes string, now time.Time) ([]laneRow, error) {
	db, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var rows []laneRow
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		version, err := r.SchemaVersion()
		if err != nil {
			return err
		}
		if !schemaSupported(version) {
			return schemaMismatch{version: version}
		}
		rows, err = assembleLanesCounted(r, path, loop, lanes, now, nil)
		return err
	})
	return rows, err
}

type lanesShared struct {
	rows  []laneRow
	clean []json.RawMessage
}

// lanesPayload answers the lane strip and the lane page. Store-derived rows are built once
// per store change in lanesStoreShare; lanesShare overlays the memoized lane log and pipeline
// files and pre-cleans each row's JSON, and the clock-derived "log grew N ago" sentence is
// refreshed per request only for rows whose action is liveness.
func (s *server) lanesPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	named := req.URL.Query().Get("history")
	perfNow := time.Now
	if s.perf != nil {
		perfNow = s.perf.now
	}
	_, sessionLanesKey := readConfiguredSessionLanes(r)
	shareKey := "history=" + named
	storeKey := "store"
	if sessionLanesKey != "" {
		shareKey += "\x00" + sessionLanesKey
		storeKey += "\x00" + sessionLanesKey
	}
	answer, fail := s.lanesShare.get(req.Context(), r, shareKey, nil, func() shareBuild {
		base, fail := s.lanesStoreShare.get(req.Context(), r, storeKey, nil, func() shareBuild {
			rows, fail := s.lanesStoreBuild(r)
			if fail != nil {
				return shareBuild{failure: fail}
			}
			return shareBuild{value: rows}
		})
		if fail != nil {
			return shareBuild{failure: fail}
		}
		stats := &laneReadStats{}
		start := perfNow()
		built, fail := s.lanesBuild(base.([]laneRow), named, stats)
		phase(req.Context(), "lane_logs", map[string]any{"ms": msSince(perfNow, start), "files": stats.files, "bytes": stats.bytes})
		if fail != nil {
			return shareBuild{failure: fail}
		}
		return shareBuild{value: built, deps: stats.deps}
	})
	if fail != nil {
		return nil, fail
	}
	shared := answer.(*lanesShared)
	now := s.clock()
	clean := shared.clean
	copied := false
	for i := range shared.rows {
		updated := withLogAge(shared.rows[i].LatestAction, shared.rows[i].RunID, shared.rows[i].LogGrewAtMS, now)
		if updated != shared.rows[i].LatestAction {
			if !copied {
				clean = append([]json.RawMessage(nil), shared.clean...)
				copied = true
			}
			row := shared.rows[i]
			row.LatestAction = updated
			raw, err := marshalClean(row)
			if err != nil {
				return nil, failure(codeStoreUnreadable, "encoding lane %s: %v", row.LaneID, err)
			}
			clean[i] = raw
		}
	}
	return precleaned{clean}, nil
}

// withLogAge is the age sentence buildLaneRowsCounted writes for a lane whose stream log is
// the only action it has, spelled for the clock now.
func withLogAge(action laneAction, runID string, grew *int64, now time.Time) laneAction {
	if runID != "" && action.Kind == "liveness" && grew != nil {
		action.Text = "log grew " + laneAge(now.UnixMilli()-*grew) + " ago"
	}
	return action
}

func (s *server) lanesStoreBuild(r *store.Reader) ([]laneRow, *apiFailure) {
	rows, err := assembleLanesStore(r, s.storePath, s.obs.loopDir)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "lanes could not read the store: %v", err)
	}
	runs, err := readUsageRuns(r)
	if err != nil {
		return nil, unreadable(err)
	}
	for i := range rows {
		selected := []storeRun{}
		for _, run := range runs {
			if run.LaneID == rows[i].LaneID {
				selected = append(selected, run)
			}
		}
		rows[i].Usage, err = sumUsage(r, selected)
		if err != nil {
			return nil, unreadable(err)
		}
	}
	return rows, nil
}

func (s *server) lanesBuild(base []laneRow, named string, stats *laneReadStats) (*lanesShared, *apiFailure) {
	rows := make([]laneRow, len(base))
	copy(rows, base)
	// Run history is the lane page's table, so only the lane that page names carries it;
	// the home strip's list would pay for every lane's.
	for i := range rows {
		if rows[i].LaneID != named {
			rows[i].History = nil
		}
	}
	applyLaneFiles(rows, s.obs.loopDir, s.obs.laneRoot, s.clock(), stats)
	clean := make([]json.RawMessage, len(rows))
	for i := range rows {
		raw, err := marshalClean(rows[i])
		if err != nil {
			return nil, failure(codeStoreUnreadable, "encoding lane %s: %v", rows[i].LaneID, err)
		}
		clean[i] = raw
	}
	return &lanesShared{rows: rows, clean: clean}, nil
}

// laneReadStats is what one lanes answer read from the lane directories: the performance
// log's `lane_logs` phase. A nil one counts nothing.
type laneReadStats struct {
	files int
	bytes int64
	// deps is every file the answer was read from, as it was when it was read (shared.go):
	// the lanes answer is reused only while each is unchanged.
	deps []fileDep
}

func (s *laneReadStats) dep(d fileDep) {
	if s != nil {
		s.deps = append(s.deps, d)
	}
}

func (s *laneReadStats) add(n int) {
	if s != nil {
		s.files++
		s.bytes += int64(n)
	}
}

func assembleLanesCounted(r *store.Reader, storePath, loop, lanes string, now time.Time, stats *laneReadStats) ([]laneRow, error) {
	rows, err := assembleLanesStore(r, storePath, loop)
	if err != nil {
		return nil, err
	}
	applyLaneFiles(rows, loop, lanes, now, stats)
	return rows, nil
}

func assembleLanesStore(r *store.Reader, storePath, loop string) ([]laneRow, error) {
	d, err := readActiveStoreDomainIn(r, loop)
	if err != nil {
		return nil, err
	}
	configured, _ := readConfiguredSessionLanes(r)
	heldByLane, err := readHeldByLane(r)
	if err != nil {
		return nil, err
	}
	d.lanes = ensureConfiguredStoreLanes(d.lanes, configured, heldByLane)
	runIDs := make([]string, 0, len(d.runs)+len(d.allocations))
	seenRunIDs := map[string]bool{}
	for _, run := range d.runs {
		if !seenRunIDs[run.RunID] {
			seenRunIDs[run.RunID] = true
			runIDs = append(runIDs, run.RunID)
		}
	}
	for runID := range d.allocations {
		if !seenRunIDs[runID] {
			seenRunIDs[runID] = true
			runIDs = append(runIDs, runID)
		}
	}
	verdicts, err := readGateVerdictsFor(r, runIDs)
	if err != nil {
		return nil, err
	}
	seats := map[string]string{}
	itemArgs := make([]any, len(d.items))
	itemMarks := make([]string, len(d.items))
	for i := range d.items {
		itemArgs[i] = d.items[i].ItemID
		itemMarks[i] = "?"
	}
	seatSQL := `SELECT item_id, seat FROM items WHERE 0`
	if len(itemMarks) > 0 {
		seatSQL = `SELECT item_id, seat FROM items WHERE item_id IN (` + strings.Join(itemMarks, ",") + `)`
	}
	rs, err := r.Query(seatSQL, itemArgs...)
	if err != nil && !isMissingColumn(err) && !isMissingTable(err) {
		return nil, err
	}
	if err == nil {
		defer rs.Close()
		for rs.Next() {
			var id, seat string
			if err := rs.Scan(&id, &seat); err != nil {
				return nil, err
			}
			seats[id] = seat
		}
		if err := rs.Err(); err != nil {
			return nil, err
		}
	}
	rows := buildLaneStoreRows(d, verdicts, seats)
	applyLaneGroups(rows, configured, heldByLane)
	progress, err := readItemProgress(r)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Work = progress[rows[i].ItemID]
	}
	if err := enrichLaneNodeRows(r, rows, d.deadRuns); err != nil {
		return nil, err
	}
	if err := enrichWorkerStoreRecords(r, rows); err != nil {
		return nil, err
	}
	// The seat a run was dispatched for is on its decision row (tillr-drain's
	// dispatches.seat), and it outranks the item's seat: an item's seat can change after the
	// run started, and the lane is describing the run. A run's own recorded seat (runs.seat
	// / run.allocate) outranks both.
	dispatched, err := dispatchSeatsFor(r, runIDs)
	if err != nil {
		return nil, err
	}
	runSeats := map[string]string{}
	for runID, seat := range dispatched {
		runSeats[runID] = seat
	}
	for id, a := range d.allocations {
		if a.Seat != "" {
			runSeats[id] = a.Seat
		}
	}
	for _, run := range d.runs {
		if run.Seat != "" {
			runSeats[run.RunID] = run.Seat
		}
	}
	for i := range rows {
		if rows[i].SeatSource != "run" {
			if seat, ok := dispatched[rows[i].RunID]; ok && seat != "" {
				rows[i].Seat, rows[i].SeatSource = seat, "dispatch"
			}
		}
		for j := range rows[i].History {
			if rows[i].History[j].Seat == "" {
				rows[i].History[j].Seat = runSeats[rows[i].History[j].RunID]
			}
		}
		for j := range rows[i].Nodes {
			if rows[i].Nodes[j].Seat == "" {
				rows[i].Nodes[j].Seat = runSeats[rows[i].Nodes[j].RunID]
			}
		}
	}
	conditions, err := readLaneConditions(r)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if c, ok := conditions[rows[i].LaneID]; ok {
			rows[i].Condition = &c
		}
	}
	itemFaults, err := faults.Read(r)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		f, ok := itemFaults[rows[i].ItemID]
		if ok && f.Reason == "adapter-refused" && f.RunID == rows[i].RunID {
			rows[i].Hold = &laneHold{Reason: f.Reason, Detail: f.Detail, Mover: f.CompleteMover(holdrules.For(f.Reason).Mover, storePath), AtMS: f.AtMS}
		}
	}
	return rows, nil
}

func applyLaneGroups(rows []laneRow, configured []string, held map[string]lanestate.HeldLane) {
	configuredOrder := make(map[string]int, len(configured))
	configuredSet := make(map[string]bool, len(configured))
	for idx, id := range configured {
		if id == "" || configuredSet[id] {
			continue
		}
		configuredSet[id] = true
		configuredOrder[id] = idx
	}
	for i := range rows {
		row := &rows[i]
		if h, ok := held[row.LaneID]; ok {
			row.HeldItemID = h.ItemID
			row.HeldRunID = h.RunID
			row.HeldReason = h.Reason
			if row.ItemID == "" {
				row.ItemID = h.ItemID
			}
			if row.RunID == "" {
				row.RunID = h.RunID
			}
		}
		row.Group, row.GroupNote = classifyLaneGroup(row.LaneID, row.State, configuredSet, held)
	}
	if len(configuredSet) == 0 {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		gi, gj := laneGroupOrder(rows[i].Group), laneGroupOrder(rows[j].Group)
		if gi != gj {
			return gi < gj
		}
		if rows[i].Group == laneGroupConfigured {
			return configuredOrder[rows[i].LaneID] < configuredOrder[rows[j].LaneID]
		}
		return naturalLaneLess(rows[i].LaneID, rows[j].LaneID)
	})
}

// dispatchSeats answers the seat each run's dispatch recorded. A store whose dispatches
// table predates the seat column answers none, which leaves the item's seat in place.
func dispatchSeats(r *store.Reader) (map[string]string, error) {
	out := map[string]string{}
	rs, err := r.Query(`SELECT run_id, COALESCE(seat, '') FROM dispatches WHERE run_id IS NOT NULL AND run_id != ''`)
	if err != nil {
		if isMissingColumn(err) || isMissingTable(err) {
			return out, nil
		}
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var run, seat string
		if err := rs.Scan(&run, &seat); err != nil {
			return nil, err
		}
		if seat != "" {
			out[run] = seat
		}
	}
	return out, rs.Err()
}

func buildLaneRows(d *storeDomain, verdicts map[string]gateVerdict, seats map[string]string, loop, lanes string, now time.Time) []laneRow {
	return buildLaneRowsCounted(d, verdicts, seats, loop, lanes, now, nil)
}

func buildLaneRowsCounted(d *storeDomain, verdicts map[string]gateVerdict, seats map[string]string, loop, lanes string, now time.Time, stats *laneReadStats) []laneRow {
	rows := buildLaneStoreRows(d, verdicts, seats)
	applyLaneRowFiles(rows, loop, lanes, now, stats)
	return rows
}

func buildLaneStoreRows(d *storeDomain, verdicts map[string]gateVerdict, seats map[string]string) []laneRow {
	rows := []laneRow{}
	runs := map[string]storeRun{}
	for id, a := range d.allocations {
		runs[id] = storeRun{RunID: id, ItemID: a.ItemID, LaneID: a.LaneID, Backend: a.Backend, Seat: a.Seat, Workflow: a.Workflow, Node: a.Node, State: liveRunState, StartedAtMS: a.StartedAtMS}
	}
	for _, r := range d.runs {
		if r.Seat == "" {
			if a, ok := d.allocations[r.RunID]; ok {
				r.Seat = a.Seat
			}
		}
		runs[r.RunID] = r
	}
	ordered := make([]storeRun, 0, len(runs))
	for _, r := range runs {
		ordered = append(ordered, r)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].StartedAtMS != ordered[j].StartedAtMS {
			return ordered[i].StartedAtMS < ordered[j].StartedAtMS
		}
		return ordered[i].RunID < ordered[j].RunID
	})
	attempts := map[string]int{}
	numbers := map[string]int{}
	last := map[string]storeRun{}
	for _, r := range ordered {
		attempts[r.ItemID]++
		numbers[r.RunID] = attempts[r.ItemID]
		last[r.LaneID] = r
	}
	candidates := map[string]storeCandidate{}
	for _, c := range d.candidates {
		candidates[c.CandidateID] = c
	}
	landed := map[string]storeAttempt{}
	for _, as := range d.attempts {
		for _, a := range as {
			if a.Result == "landed" {
				landed[a.VerdictID] = a
			}
		}
	}
	for _, lane := range d.lanes {
		row := laneRow{LaneID: lane.LaneID, State: "idle", LatestAction: laneAction{Kind: "unrecorded", Clock: stateNoneClock}}
		row.RunningNodes = len(lane.ActiveNodes)
		run := last[lane.LaneID]
		if lane.State == laneStateLeased {
			run = runs[lane.RunID]
			if row.RunningNodes > 0 {
				run = runs[lane.ActiveNodes[0]]
			}
		}
		row.State = laneWorkState(lane, run)
		for i := len(ordered) - 1; i >= 0; i-- {
			r := ordered[i]
			if r.LaneID == lane.LaneID {
				row.History = append(row.History, laneHistoryRun{RunID: r.RunID, ItemID: r.ItemID, LaneID: r.LaneID, Seat: r.Seat, State: r.State, StartedAtMS: r.StartedAtMS, FinishedAtMS: r.FinishedAtMS})
			}
		}
		row.RunID = run.RunID
		if lane.State == laneStateLeased && row.RunID == "" {
			row.RunID = lane.RunID
			row.Note = "run allocation not recorded"
		}
		row.ItemID = run.ItemID
		row.Backend = run.Backend
		row.Seat = run.Seat
		row.SeatSource = "none"
		if row.Seat != "" {
			row.SeatSource = "run"
		} else if seat := seats[run.ItemID]; seat != "" {
			row.Seat = seat
			row.SeatSource = "item"
		}
		row.Attempt = numbers[run.RunID]
		since := run.StartedAtMS
		if row.State != "running" {
			since = run.FinishedAtMS
			if run.RunID != "" {
				row.Outcome, _ = runOutcome(run, verdicts, landed, candidates)
				if lane.DeadRunID != "" && run.RunID == lane.DeadRunID && (isLiveRunState(run.State) || lane.DeadResumedSeq > run.EventSeq) {
					row.Outcome = "interrupted"
				}
			}
		}
		row.StateSinceMS = clockPointer(since, since > 0)
		rows = append(rows, row)
	}
	return rows
}

func applyLaneFiles(rows []laneRow, loop, lanes string, now time.Time, stats *laneReadStats) {
	applyLaneRowFiles(rows, loop, lanes, now, stats)
	applyLaneNodePipelines(rows, loop, stats)
	applyChildTranscriptFiles(rows, stats)
}

func applyLaneRowFiles(rows []laneRow, loop, lanes string, now time.Time, stats *laneReadStats) {
	for i := range rows {
		row := &rows[i]
		if row.RunID == "" {
			continue
		}
		row.Pipeline, row.PipelineNote = readLanePipeline(filepath.Join(loop, row.RunID, "pipeline.jsonl"), stats)
		logPath := runLogPath(lanes, row.LaneID, row.RunID)
		row.ProgressClock, row.ProgressCell = projectProgressClock(logPath, now)
		var note string
		row.LatestAction, note, row.LogGrewAtMS = readLaneActionCounted(logPath, row.Backend, stats)
		if note != "" {
			if row.Note != "" {
				row.Note += "; "
			}
			row.Note += note
		}
		if row.State == "settling" {
			row.LastStep, row.LastStepAtMS = lastFinishedLaneStepCounted(filepath.Join(loop, row.RunID, "steps.jsonl"), stats)
		}
		if row.LatestAction.Kind == "liveness" && row.LogGrewAtMS != nil {
			row.LatestAction.Text = "log grew " + laneAge(now.UnixMilli()-*row.LogGrewAtMS) + " ago"
		}
	}
}

func laneAge(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	if ms < 60000 {
		return fmt.Sprintf("%ds", ms/1000)
	}
	return fmt.Sprintf("%dm", ms/60000)
}

// Read only a bounded tail on each refresh, not an ever-growing transcript. Skip a
// partial first line and an unfinished last line; neither is an adapter record yet.
const laneTailBytes int64 = 256 * 1024

func laneTail(path string, stats *laneReadStats) ([]byte, *int64, error) {
	f, err := os.Open(path)
	if err != nil {
		stats.dep(fileDep{path: path})
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	stats.dep(depOf(path, info))
	start := info.Size() - laneTailBytes
	if start < 0 {
		start = 0
	}
	if _, err = f.Seek(start, io.SeekStart); err != nil {
		return nil, nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, laneTailBytes))
	if err != nil {
		return nil, nil, err
	}
	if start > 0 {
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			raw = raw[i+1:]
		} else {
			raw = nil
		}
	}
	if i := bytes.LastIndexByte(raw, '\n'); i >= 0 {
		raw = raw[:i+1]
	} else {
		raw = nil
	}
	at := info.ModTime().UnixMilli()
	return raw, &at, nil
}

func lastFinishedLaneStep(path string) (string, *int64) {
	return lastFinishedLaneStepCounted(path, nil)
}

type lastStepResult struct {
	step string
	at   *int64
}

func lastFinishedLaneStepCounted(path string, stats *laneReadStats) (string, *int64) {
	r := memoLaneFile("step", path, "", stats, func() lastStepResult {
		step, at := lastFinishedLaneStepRead(path, stats)
		return lastStepResult{step, at}
	})
	return r.step, r.at
}

func lastFinishedLaneStepRead(path string, stats *laneReadStats) (string, *int64) {
	raw, _, err := laneTail(path, stats)
	stats.add(len(raw))
	if err != nil {
		return "", nil
	}
	var last stepLine
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		var s stepLine
		if json.Unmarshal(line, &s) == nil && s.FinishedAtMS > 0 && s.FinishedAtMS >= last.FinishedAtMS {
			last = s
		}
	}
	return last.Step, clockPointer(last.FinishedAtMS, last.FinishedAtMS > 0)
}

func readLaneAction(path, backend string) (laneAction, string, *int64) {
	return readLaneActionCounted(path, backend, nil)
}

type laneActionResult struct {
	action laneAction
	note   string
	grew   *int64
}

func readLaneActionCounted(path, backend string, stats *laneReadStats) (laneAction, string, *int64) {
	if path == "" {
		return readLaneActionRead(path, backend, stats)
	}
	r := memoLaneFile("action", path, backend, stats, func() laneActionResult {
		a, n, g := readLaneActionRead(path, backend, stats)
		return laneActionResult{a, n, g}
	})
	return r.action, r.note, r.grew
}

func readLaneActionRead(path, backend string, stats *laneReadStats) (laneAction, string, *int64) {
	missing := laneAction{Kind: "unrecorded", Clock: stateNoneClock}
	if path == "" {
		return missing, "no lane root is configured, so this run's stream log has no path to read", nil
	}
	raw, mtime, err := laneTail(path, stats)
	stats.add(len(raw))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return missing, "no stream log at " + path + ": the run has written none there", nil
		}
		return missing, "the stream log " + path + " could not be read: " + err.Error(), nil
	}
	latest := laneAction{Kind: "liveness", AtMS: mtime, Clock: stateDerivedClock}
	// Backend names are policy aliases (for example pi-designer). Identify the
	// adapter by its recorded event shape, never by guessing from that alias.
	for _, line := range bytes.Split(raw, []byte{'\n'}) {
		if action, ok := parseLaneAction(line, backend); ok {
			if action.AtMS == nil {
				action.AtMS = mtime
				action.Clock = stateDerivedClock
			}
			latest = action
		}
	}
	if latest.Kind == "liveness" {
		return latest, "no readable live action in the stream tail", mtime
	}
	return latest, "", mtime
}

// Decode object tokens in wire order: ranging a Go map cannot identify the first
// argument the harness actually recorded.
func firstLaneArgument(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') || !dec.More() {
		return ""
	}
	if _, err = dec.Token(); err != nil {
		return ""
	}
	var value any
	if dec.Decode(&value) != nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	b, _ := json.Marshal(value)
	return string(b)
}
func laneSnippet(text string) string {
	r := []rune(text)
	if len(r) > 80 {
		r = r[:80]
	}
	return string(r)
}

func parseLaneAction(raw []byte, backend string) (laneAction, bool) {
	var e struct {
		Type      string          `json:"type"`
		Timestamp json.RawMessage `json:"timestamp"`
		ToolName  string          `json:"toolName"`
		Args      json.RawMessage `json:"args"`
		Message   *struct {
			Role      string `json:"role"`
			Timestamp int64  `json:"timestamp"`
			Content   []struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
				Input     json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return laneAction{}, false
	}
	switch e.Type {
	case "message_end", "message_start", "message_update", "tool_execution_start":
		backend = "pi"
	case "assistant":
		backend = "claude"
	default:
		return laneAction{}, false
	}
	at, ok := logClock(&logEvent{Timestamp: e.Timestamp})
	if e.Message != nil && e.Message.Timestamp > 0 {
		at = e.Message.Timestamp
		ok = true
	}
	a := laneAction{Kind: "action", AtMS: clockPointer(at, ok), Clock: stateObserved}
	if backend == "pi" && e.Type == "tool_execution_start" {
		a.Text = e.ToolName + ": " + firstLaneArgument(e.Args)
		return a, e.ToolName != ""
	}
	if e.Message == nil || e.Message.Role != "assistant" || !((backend == "pi" && (e.Type == "message_end" || e.Type == "message_start" || e.Type == "message_update")) || (backend == "claude" && e.Type == "assistant")) {
		return a, false
	}
	for _, b := range e.Message.Content {
		switch b.Type {
		case "text":
			if b.Text != "" {
				a.Text = laneSnippet(b.Text)
			}
		case "toolCall":
			if backend == "pi" {
				a.Text = b.Name + ": " + firstLaneArgument(b.Arguments)
			}
		case "tool_use":
			if backend == "claude" {
				a.Text = b.Name + ": " + firstLaneArgument(b.Input)
			}
		}
	}
	return a, a.Text != ""
}

package readiness

import (
	"encoding/json"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/store"
)

// Package readiness is the drain's store-only answer to "would the planner dispatch this
// item": the attempt-history half of the planner's rule, read from the store's rows with no
// policy, questions index or tick. It imports no `drain` package (D-GR47), so a read face
// can link it; contract/readiness/dispatchable.json pins its answers.

// Run is the part of a `runs` row the rule reads.
type Run struct {
	RunID    string
	ItemID   string
	State    string
	ExitCode *int
}

// Item is the part of an `items` row the rule reads.
type Item struct {
	ItemID string
	State  string
	// OwnerOwed is true when the item carries an unanswered owner-only criterion.
	OwnerOwed bool
	// HasFinding is true when the item closed with a verified no_change finding.
	HasFinding bool
}

// Edge is one scheduling dependency edge: Kind is "blocked_by" or "after".
type Edge struct {
	ItemID    string
	BlockedBy string
	Kind      string
}

// EdgeKindAfter is the legacy edge kind a terminal target satisfies, closed included.
const EdgeKindAfter = "after"

// IsMissingTable answers whether a read failed because a table is not in this store.
func IsMissingTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

var terminalStates = map[string]bool{
	itemmeta.StateLanded: true, itemmeta.StateClosed: true, itemmeta.StateResolvedElsewhere: true,
}

// EdgeSatisfied answers whether an edge's target state lets the dependent proceed. A
// blocked_by edge requires a deliverable outcome (landed, resolved-elsewhere, or closed with
// a verified no_change finding); an after edge is satisfied by any terminal state.
func EdgeSatisfied(edge Edge, targetState string, hasFinding bool) bool {
	if edge.Kind == EdgeKindAfter {
		return terminalStates[targetState]
	}
	if targetState == "closed" && hasFinding {
		return terminalStates[targetState]
	}
	return targetState != "closed" && terminalStates[targetState]
}

// UnmetBlocker answers whether an item waits on an unsatisfied scheduling dependency. An
// edge naming an item the store does not carry is unmet.
func UnmetBlocker(stateOf map[string]string, edges map[string][]Edge, itemID string, findings map[string]bool) bool {
	for _, edge := range edges[itemID] {
		if !EdgeSatisfied(edge, stateOf[edge.BlockedBy], findings[edge.BlockedBy]) {
			return true
		}
	}
	return false
}

// The store's spellings this file reads, spelled here for the same reason allocateKind is:
// this module reads the store, it does not write it. A value these disagree with is a
// disagreement the agreement case (TestEveryNonLandingOutcomeRecoversAndAgreesWithView)
// catches.
const (
	// retryAckKind is the event an operator's retry authorization carries when it
	// acknowledges the outcome the re-dispatch exists to recover from.
	retryAckKind = "drain.retry.ack"
	// retryAckGateFailed and retryAckUnjudged are the two outcomes an authorization may
	// acknowledge. An authorization that names one of them is what lets the planner
	// re-dispatch a run a judge or a wall already answered.
	retryAckGateFailed = "gate-failed"
	retryAckUnjudged   = "unjudged"
	// stateInProgress is the frozen legacy item state that is evidence the item has been
	// dispatched and run before. No transition writes it now.
	stateInProgress = "in-progress"
	// runStateTimedOut is the run state a wall leaves behind.
	runStateTimedOut = "timed-out"
	// adapterWallExit is the exit `timeout` gives a harness it killed at the wall, which is
	// the second shape of an unjudged run.
	adapterWallExit = 124
)

// History is the planner's read of the store's attempt history, kept here because
// the header's Dispatchable is the planner's own answer rather than a second arithmetic
// (design §5.6, D-JL4).
//
// It carries the half of drain's `decide` a read face can answer without a policy, a
// questions index or a tick: whether an item has run before, whether its history is in the
// log at all, and whether an operator has authorized a retry whose claim the store's own
// record supports. `dispatchable` documents the rules it deliberately leaves to the loop.
type History struct {
	// ran is every item with a run row in the runs table: the direct evidence that
	// dispatching it again is a retry rather than a first attempt.
	ran map[string]bool
	// known is every item the log carries a state event for, and inProgress the subset
	// that has ever been in progress. An item in neither is unknown rather than
	// never-run, which is the conservative direction the planner takes: a dispatch on an
	// unknown history could be a second attempt nobody asked for.
	known      map[string]bool
	inProgress map[string]bool
	// retries is each item's latest operator authorization, keyed by item. The rows are
	// read oldest first, so the last one for an item is the one that speaks -- which is how
	// an operator corrects an authorization that named an old run.
	retries map[string]retryAuthorization
	// judged is every run the gate answered a `gate.verdict` for. It is the record, not the
	// run's exit status: a candidate the fence refused exits 0 and was judged by nobody.
	judged map[string]bool
	// unjudged is every run a wall cut short, from the run's own record.
	unjudged map[string]bool
	// latest is each item's latest run id, which is the run an authorization must name for
	// the claim to still hold.
	latest map[string]string
	// refusals is each run's drain refusal step, from its `drain.refusal` event.
	refusals map[string]string
	// gateFailed is every run the gate answered `fail` for.
	gateFailed map[string]bool
	// gatePassed is every run the gate answered `pass` or `pass-inherited` for.
	gatePassed map[string]bool
	// obstacleHolds is each item's active obstacle hold, and releasedObstacles each item's
	// latest released obstacle-hold run id.
	obstacleHolds     map[string]obstacles.Hold
	releasedObstacles map[string]string
}

// KnownHistory is a History in which every named item is in the log and has never run: the
// answer a store of freshly queued items gives. It lets a caller without a store ask the
// rule about items it constructed.
func KnownHistory(itemIDs ...string) *History {
	h := &History{
		ran: map[string]bool{}, known: map[string]bool{}, inProgress: map[string]bool{},
		retries: map[string]retryAuthorization{}, judged: map[string]bool{}, unjudged: map[string]bool{},
		latest: map[string]string{}, refusals: map[string]string{}, gateFailed: map[string]bool{}, gatePassed: map[string]bool{},
	}
	for _, id := range itemIDs {
		h.known[id] = true
	}
	return h
}

// returnedSteps are the refusal steps whose ending the planner sends back to the item's
// worker with its evidence, uncounted (the owner's ruling of 2026-11-17): a gate refusal, a
// run with no commit, a fence escape and a refused landing.
var returnedSteps = map[string]bool{"gate": true, "no-op": true, "fence": true, "land": true}

// retryAuthorization is one operator's claim that a run may be re-dispatched, with the
// outcome they acknowledged when they made it.
type retryAuthorization struct {
	supersedes  string
	acknowledge string
}

// Read answers the planner's attempt history from the store's rows. runs is
// the store's `runs` table as the caller read it -- the table, never the run a lease
// projects, because a retry is a second attempt at finished work.
func Read(r *store.Reader, runs []Run) (*History, error) {
	h := &History{
		ran:        map[string]bool{},
		known:      map[string]bool{},
		inProgress: map[string]bool{},
		retries:    map[string]retryAuthorization{},
		judged:     map[string]bool{},
		unjudged:   map[string]bool{},
		latest:     map[string]string{},
		refusals:   map[string]string{},
		gateFailed: map[string]bool{},
		gatePassed: map[string]bool{},
	}
	// The runs are ordered by started_at, so the last row for an item is its newest run -- the
	// same answer readPriorRuns gives the planner.
	for _, run := range runs {
		if run.ItemID == "" {
			continue
		}
		h.ran[run.ItemID] = true
		h.latest[run.ItemID] = run.RunID
		if runUnjudged(run) {
			h.unjudged[run.RunID] = true
		}
	}
	if err := readItemHistory(r, h); err != nil {
		return nil, err
	}
	verdicts, err := readGateVerdicts(r)
	if err != nil {
		return nil, err
	}
	for runID, verdict := range verdicts {
		h.judged[runID] = true
		if verdict == "fail" {
			h.gateFailed[runID] = true
		}
		if verdict == "pass" || verdict == "pass-inherited" {
			h.gatePassed[runID] = true
		}
	}
	if err := readRetryAuthorizations(r, h); err != nil {
		return nil, err
	}
	if err := readRefusals(r, h); err != nil {
		return nil, err
	}
	obsHolds, relObs, err := obstacles.Read(r)
	if err != nil && !IsMissingTable(err) {
		return nil, err
	}
	h.obstacleHolds = obsHolds
	h.releasedObstacles = relObs
	return h, nil
}

// ReadForItems answers the planner's attempt history scoped to itemIDs and their runs,
// reading events via object_id indexes so cost scales O(active_items) instead of O(total_events).
func ReadForItems(r *store.Reader, runs []Run, itemIDs []string) (*History, error) {
	h := &History{
		ran:               map[string]bool{},
		known:             map[string]bool{},
		inProgress:        map[string]bool{},
		retries:           map[string]retryAuthorization{},
		judged:            map[string]bool{},
		unjudged:          map[string]bool{},
		latest:            map[string]string{},
		refusals:          map[string]string{},
		gateFailed:        map[string]bool{},
		gatePassed:        map[string]bool{},
		obstacleHolds:     map[string]obstacles.Hold{},
		releasedObstacles: map[string]string{},
	}
	if len(itemIDs) == 0 {
		return h, nil
	}
	itemSet := make(map[string]bool, len(itemIDs))
	uniqueItems := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		if id == "" || itemSet[id] {
			continue
		}
		itemSet[id] = true
		uniqueItems = append(uniqueItems, id)
	}
	if len(uniqueItems) == 0 {
		return h, nil
	}
	seenRuns := map[string]bool{}
	var runIDs []string
	for _, run := range runs {
		if run.ItemID == "" || !itemSet[run.ItemID] {
			continue
		}
		h.ran[run.ItemID] = true
		h.latest[run.ItemID] = run.RunID
		if runUnjudged(run) {
			h.unjudged[run.RunID] = true
		}
		if run.RunID != "" && !seenRuns[run.RunID] {
			seenRuns[run.RunID] = true
			runIDs = append(runIDs, run.RunID)
		}
	}
	if err := readItemHistoryForItems(r, h, uniqueItems); err != nil {
		return nil, err
	}
	verdicts, err := readGateVerdictsForRuns(r, runIDs)
	if err != nil {
		return nil, err
	}
	for runID, verdict := range verdicts {
		h.judged[runID] = true
		if verdict == "fail" {
			h.gateFailed[runID] = true
		}
		if verdict == "pass" || verdict == "pass-inherited" {
			h.gatePassed[runID] = true
		}
	}
	if err := readRetryAuthorizationsForItems(r, h, uniqueItems); err != nil {
		return nil, err
	}
	if err := readRefusalsForRuns(r, h, runIDs); err != nil {
		return nil, err
	}
	obsHolds, relObs, err := obstacles.ReadForItems(r, uniqueItems, runIDs)
	if err != nil && !IsMissingTable(err) {
		return nil, err
	}
	if obsHolds != nil {
		h.obstacleHolds = obsHolds
	}
	if relObs != nil {
		h.releasedObstacles = relObs
	}
	return h, nil
}

func readItemHistoryForItems(r *store.Reader, h *History, itemIDs []string) error {
	events, err := r.EventsForObjects(0, itemIDs)
	if err != nil {
		if IsMissingTable(err) {
			return nil
		}
		return err
	}
	for _, e := range events {
		if e.ObjectType != "item" || e.ObjectID == nil || *e.ObjectID == "" {
			continue
		}
		itemID := *e.ObjectID
		var body struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(e.Payload, &body); err != nil || body.State == "" {
			continue
		}
		h.known[itemID] = true
		if body.State == stateInProgress {
			h.inProgress[itemID] = true
		}
	}
	return nil
}

func readGateVerdictsForRuns(r *store.Reader, runIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(runIDs) == 0 {
		return out, nil
	}
	const chunk = 400
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(
			`SELECT seq, COALESCE(object_id, ''), payload FROM events WHERE object_id IN (`+placeholders+`) AND kind IN ('gate.verdict', 'drain.gate-verdict') AND object_type = 'run'`,
			args...,
		)
		if err != nil {
			if IsMissingTable(err) {
				return out, nil
			}
			return nil, err
		}
		type verdictRow struct {
			seq     int64
			runID   string
			payload string
		}
		var batchRows []verdictRow
		for rows.Next() {
			var vr verdictRow
			if err := rows.Scan(&vr.seq, &vr.runID, &vr.payload); err != nil {
				rows.Close()
				return nil, err
			}
			batchRows = append(batchRows, vr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		sort.Slice(batchRows, func(i, j int) bool { return batchRows[i].seq < batchRows[j].seq })
		for _, vr := range batchRows {
			var body struct {
				RunID  string `json:"run_id"`
				Result string `json:"result"`
			}
			if err := json.Unmarshal([]byte(vr.payload), &body); err != nil {
				continue
			}
			runID := vr.runID
			if runID == "" {
				runID = body.RunID
			}
			if runID == "" {
				continue
			}
			out[runID] = body.Result
		}
	}
	return out, nil
}

func readRefusalsForRuns(r *store.Reader, h *History, runIDs []string) error {
	if len(runIDs) == 0 {
		return nil
	}
	const chunk = 400
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(
			`SELECT seq, COALESCE(object_id, ''), COALESCE(json_extract(payload, '$.step'), '') FROM events WHERE object_id IN (`+placeholders+`) AND kind = 'drain.refusal' AND object_type = 'run'`,
			args...,
		)
		if err != nil {
			if IsMissingTable(err) {
				return nil
			}
			return err
		}
		type refusalRow struct {
			seq   int64
			runID string
			step  string
		}
		var batchRows []refusalRow
		for rows.Next() {
			var rr refusalRow
			if err := rows.Scan(&rr.seq, &rr.runID, &rr.step); err != nil {
				rows.Close()
				return err
			}
			batchRows = append(batchRows, rr)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		sort.Slice(batchRows, func(i, j int) bool { return batchRows[i].seq < batchRows[j].seq })
		for _, rr := range batchRows {
			if rr.runID != "" && rr.step != "" {
				h.refusals[rr.runID] = rr.step
			}
		}
	}
	return nil
}

func readRetryAuthorizationsForItems(r *store.Reader, h *History, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	type retryRow struct {
		retryID    string
		itemID     string
		supersedes string
	}
	var retries []retryRow
	var retryIDs []string
	seenRetry := map[string]bool{}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(
			`SELECT retry_id, item_id, supersedes_run_id, requested_at
			   FROM retries WHERE item_id IN (`+placeholders+`) ORDER BY requested_at, retry_id`,
			args...,
		)
		if err != nil {
			if IsMissingTable(err) {
				return nil
			}
			return err
		}
		for rows.Next() {
			var (
				retryID    string
				itemID     string
				supersedes string
				requested  int64
			)
			if err := rows.Scan(&retryID, &itemID, &supersedes, &requested); err != nil {
				rows.Close()
				return err
			}
			retries = append(retries, retryRow{retryID: retryID, itemID: itemID, supersedes: supersedes})
			if retryID != "" && !seenRetry[retryID] {
				seenRetry[retryID] = true
				retryIDs = append(retryIDs, retryID)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	if len(retries) == 0 {
		return nil
	}
	acks, err := readRetryAcksForIDs(r, retryIDs)
	if err != nil {
		return err
	}
	for _, row := range retries {
		h.retries[row.itemID] = retryAuthorization{supersedes: row.supersedes, acknowledge: acks[row.retryID]}
	}
	return nil
}

func readRetryAcksForIDs(r *store.Reader, retryIDs []string) (map[string]string, error) {
	acks := map[string]string{}
	if len(retryIDs) == 0 {
		return acks, nil
	}
	const chunk = 400
	for start := 0; start < len(retryIDs); start += chunk {
		end := start + chunk
		if end > len(retryIDs) {
			end = len(retryIDs)
		}
		batch := retryIDs[start:end]
		args := make([]any, 0, len(batch)+1)
		for _, id := range batch {
			args = append(args, id)
		}
		args = append(args, retryAckKind)
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(
			`SELECT seq, COALESCE(object_id, ''), payload FROM events WHERE object_id IN (`+placeholders+`) AND kind = ? AND object_type = 'retry'`,
			args...,
		)
		if err != nil {
			if IsMissingTable(err) {
				return acks, nil
			}
			return nil, err
		}
		type ackRow struct {
			seq     int64
			retryID string
			payload string
		}
		var batchRows []ackRow
		for rows.Next() {
			var ar ackRow
			if err := rows.Scan(&ar.seq, &ar.retryID, &ar.payload); err != nil {
				rows.Close()
				return nil, err
			}
			batchRows = append(batchRows, ar)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		sort.Slice(batchRows, func(i, j int) bool { return batchRows[i].seq < batchRows[j].seq })
		for _, ar := range batchRows {
			var body struct {
				Acknowledge string `json:"acknowledge"`
			}
			if err := json.Unmarshal([]byte(ar.payload), &body); err != nil || body.Acknowledge == "" || ar.retryID == "" {
				continue
			}
			acks[ar.retryID] = body.Acknowledge
		}
	}
	return acks, nil
}

// runUnjudged answers whether a wall cut the run short. It is the two shapes ClassifyAttempt
// calls AttemptUnjudged, read from the run's record rather than its log: a run whose state
// says it timed out, and a run whose adapter's own timeout exited 124.
func runUnjudged(run Run) bool {
	if run.State == runStateTimedOut {
		return true
	}
	return run.ExitCode != nil && *run.ExitCode == adapterWallExit
}

// readItemHistory answers which items the log carries a state for, and which have been in
// progress. The filter is the payload's own `state` rather than a kind name: an item state
// write is an event about an item that says what state the item is in, whatever kind item
// chose to append.
func readItemHistory(r *store.Reader, h *History) error {
	events, err := r.EventsSelected(0, store.EventSelection{ObjectTypes: []string{"item"}})
	if err != nil {
		if IsMissingTable(err) {
			return nil
		}
		return err
	}
	for _, e := range events {
		if e.ObjectID == nil || *e.ObjectID == "" {
			continue
		}
		itemID := *e.ObjectID
		var body struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal(e.Payload, &body); err != nil || body.State == "" {
			continue
		}
		h.known[itemID] = true
		if body.State == stateInProgress {
			h.inProgress[itemID] = true
		}
	}
	return nil
}

// readRefusals answers each run's refusal step. The newest event for a run speaks.
func readRefusals(r *store.Reader, h *History) error {
	rows, err := r.Query(`SELECT COALESCE(object_id, ''), COALESCE(json_extract(payload, '$.step'), '') FROM events WHERE kind = 'drain.refusal' AND object_type = 'run' ORDER BY seq`)
	if err != nil {
		if IsMissingTable(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var runID, step string
		if err := rows.Scan(&runID, &step); err != nil {
			return err
		}
		if runID != "" && step != "" {
			h.refusals[runID] = step
		}
	}
	return rows.Err()
}

// readRetryAuthorizations answers each item's latest retry authorization and the outcome it
// acknowledged. A store written before `retries` existed answers none, which is the answer
// an old store's silence gives; that is an absence, not a failure.
func readRetryAuthorizations(r *store.Reader, h *History) error {
	acks, err := readRetryAcks(r)
	if err != nil {
		return err
	}
	rows, err := r.Query(
		`SELECT retry_id, item_id, supersedes_run_id, requested_at
		   FROM retries ORDER BY requested_at, retry_id`)
	if err != nil {
		if IsMissingTable(err) {
			return nil
		}
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			retryID    string
			itemID     string
			supersedes string
			requested  int64
		)
		if err := rows.Scan(&retryID, &itemID, &supersedes, &requested); err != nil {
			return err
		}
		h.retries[itemID] = retryAuthorization{supersedes: supersedes, acknowledge: acks[retryID]}
	}
	return rows.Err()
}

// readRetryAcks answers every retry acknowledgment, keyed by the retry id it names. An event
// that names no retry, or whose payload names no outcome, is not evidence of an
// acknowledgment and is skipped rather than guessed at.
func readRetryAcks(r *store.Reader) (map[string]string, error) {
	rows, err := r.Query(
		`SELECT COALESCE(object_id, ''), payload FROM events WHERE kind = ? AND object_type = 'retry' ORDER BY seq`,
		retryAckKind)
	if err != nil {
		if IsMissingTable(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	acks := map[string]string{}
	for rows.Next() {
		var retryID, payload string
		if err := rows.Scan(&retryID, &payload); err != nil {
			return nil, err
		}
		var body struct {
			Acknowledge string `json:"acknowledge"`
		}
		if err := json.Unmarshal([]byte(payload), &body); err != nil || body.Acknowledge == "" || retryID == "" {
			continue
		}
		acks[retryID] = body.Acknowledge
	}
	return acks, rows.Err()
}

// Dispatchable answers whether the drain planner would dispatch this item on its next tick,
// given a free lane. It is the planner's own predicate, in the planner's order, for the
// rules a read face can answer from the store:
//
//   - the item is queued, unblocked, and held by neither a question nor an owner-only criterion;
//   - an operator's retry authorization that the store does not refuse makes the item a
//     retry the planner would dispatch; and otherwise
//   - the item's latest run ended in a refusal the planner returns to the item's worker
//     (returnedSteps) makes it dispatchable; and otherwise
//   - the item may not be a retry -- it has no run, its history is in the log, and it has
//     never been in progress.
//
// Three of the planner's holds are not here, and each is a rule whose input the store does
// not carry:
//
//   - a failover (`failover`, and `run-infra-exhausted` when the walk has no hop left),
//     which is the policy's backend preference rather than the store's. The view holds an
//     item whose only failure is the machinery, so a policy that walks to another backend
//     dispatches one the header did not count; the direction is deliberate, because the
//     repository's own policy names one backend in its preference and therefore never walks.
//
//   - the design document's open questions (`question-open`), which are the index's answer
//     rather than the store's -- the recorded decision is read instead, through hold; and
//
//   - the fence rules (`no-fence`, `fence-overlap`), which are the staging layer's: a fence
//     that admits nothing is parsed from the item's allowed_paths by the planner's own
//     boundary code, and two overlapping fences are a property of a tick's item order
//     rather than of one item. The header's figure is a filter over items, not a simulated
//     tick, so two items with overlapping fences are both counted.
//
// A failover and a fence contention undercount in the header, and a question hold overcounts
// until a tick records the hold: the item's own header says what it can actually dispatch,
// and the ruling is the index's. The agreement case pins the rules that are here, so a drift
// shows up as a failing test rather than as a number.
func (h *History) Dispatchable(item Item, stateOf map[string]string, edges map[string][]Edge, hold string, findings map[string]bool) bool {
	if item.State != "in-queue" || hold != "" || item.OwnerOwed {
		return false
	}
	if UnmetBlocker(stateOf, edges, item.ItemID, findings) {
		return false
	}
	if obsHold, held := h.obstacleHolds[item.ItemID]; held {
		authorization, ok := h.retries[item.ItemID]
		if !ok || h.latest[item.ItemID] != obsHold.RunID || authorization.supersedes != obsHold.RunID {
			return false
		}
	}
	// An authorization that names a run that is no longer the item's latest no longer
	// speaks, and the item is routed as if it had none.
	if authorization, ok := h.retries[item.ItemID]; ok && h.latest[item.ItemID] == authorization.supersedes {
		return !h.retryRefused(item.ItemID, authorization)
	}
	if latest := h.latest[item.ItemID]; latest != "" && h.releasedObstacles[item.ItemID] == latest {
		return true
	}
	if latest := h.latest[item.ItemID]; latest != "" && (returnedSteps[h.refusals[latest]] || h.refusals[latest] == "" && h.gateFailed[latest]) {
		return true
	}
	return !h.mayBeARetry(item.ItemID)
}

// mayBeARetry is the planner's conservative half of the retry rule: an item that could be a
// second attempt holds unless a person authorized it, so a run nobody asked to repeat never
// spends a second attempt by accident. An item whose history is not in the log at all is
// unknown rather than never-run, which is the same conservative direction.
func (h *History) mayBeARetry(itemID string) bool {
	return h.ran[itemID] || !h.known[itemID] || h.inProgress[itemID]
}

// retryRefused answers why an authorization does not hold, or false when it does. The checks
// are the planner's three: the claim names the item's latest run, a judged run needs its own
// acknowledgment, and a wall-cut run needs its own.
func (h *History) retryRefused(itemID string, authorization retryAuthorization) bool {
	if h.latest[itemID] != authorization.supersedes {
		return true
	}
	if h.judged[authorization.supersedes] && !h.gatePassed[authorization.supersedes] && authorization.acknowledge != retryAckGateFailed {
		return true
	}
	// Guarded by `!judged`: a walled run can also have committed and reached the gate, and
	// the gate's verdict then governs which acknowledgment a retry may carry (design
	// D-RW2). Without the guard a judged-and-walled run has no acceptable acknowledgment.
	if !h.judged[authorization.supersedes] && h.unjudged[authorization.supersedes] && authorization.acknowledge != retryAckUnjudged {
		return true
	}
	return false
}

// readGateVerdicts answers each run's latest gate verdict result, matching both
// historical `gate.verdict` rows and `drain.gate-verdict` rows. A run the gate
// answered is judged; the result says whether it passed.
func readGateVerdicts(r *store.Reader) (map[string]string, error) {
	rows, err := r.Query(`SELECT COALESCE(object_id, ''), payload FROM events WHERE kind IN ('gate.verdict', 'drain.gate-verdict') AND object_type = 'run' ORDER BY seq`)
	if err != nil {
		if IsMissingTable(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var runID, payload string
		if err := rows.Scan(&runID, &payload); err != nil {
			return nil, err
		}
		var body struct {
			RunID  string `json:"run_id"`
			Result string `json:"result"`
		}
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			continue
		}
		if runID == "" {
			runID = body.RunID
		}
		if runID == "" {
			continue
		}
		out[runID] = body.Result
	}
	return out, rows.Err()
}

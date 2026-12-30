// Provenance, count parity, and refusal invariants: docs/reference/observatory-design.md
package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/lanestate"
	"github.com/mschulkind-oss/tillr-drain/ownercriteria"
	"github.com/mschulkind-oss/tillr-drain/shadowpartition"
	"github.com/mschulkind-oss/tillr-item/intakemeta"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// The epistemic states every span, exchange and artifact carries (design §2.3). They are
// the whole point of the observatory: a gap that renders as a zero or a green is worse
// than a gap, so each one is a closed spelling rather than a hint.
//
//	observed        a record exists and says this happened, with a recorded clock
//	derived_clock   the record exists but its time was inferred (a file's mtime, or a
//	                turn whose clock was copied from the preceding one)
//	unobserved_seam nothing recorded it: the emitter is not wired yet, and the row is
//	                here to be seen as missing
//	unreadable      the source exists and could not be read
const (
	stateObserved       = "observed"
	stateDerivedClock   = "derived_clock"
	stateUnobservedSeam = "unobserved_seam"
	stateUnreadable     = "unreadable"
)

// The store's own tables, spelled here because a read face must not depend on the
// package that registered their DDL. The columns are the ones this face selects, and a
// select that names a column a store does not have is answered as an unreadable section
// rather than a 500, so a half-migrated store still answers what it can.
var (
	errTableMissing = errors.New("the table is not in this store")
)

// isMissingTable answers whether a read failed because the store does not carry the
// table: a store created by a program that never linked that utility's package has no
// items table, and that is an absence to report, not a failure to hide.
func isMissingTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// isMissingColumn answers whether a read failed because a column is not in this store.
// A store OLDER than this binary is read (schemaSupported), and a column a later schema
// added — items.rank is schema 5's — is simply not there yet: the row answers the fact
// the column would have carried as its zero value, which for a rank is "unranked".
func isMissingColumn(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such column")
}

// storeItem is one row of the store's items table.
type storeItem struct {
	OwnerOwed    *ownercriteria.OwnerCriterion
	ItemID       string
	Kind         string
	Title        string
	BodyRef      string
	State        string
	DesignDoc    string
	IntakeSource string
	// StoredIntakeSource and RepairKind are the stored facts admission reads (filled with
	// IntakeSource); IntakeSource itself may be derived from the ID.
	StoredIntakeSource string
	RepairKind         string
	UpdatedAtMS        int64
	AllowedPaths       []string
	// Rank is the item's place in the queue's order (schema 5): a sparse lexical token,
	// empty for an item the queue sorts after every ranked one.
	Rank             string
	Category         string
	RoadmapMilestone string
	Waiter           string
	WaitingReason    string
	// WaitingSource is the stored hold's source, such as conflict:boundary-no-split-<run>.
	WaitingSource string
	Express       bool
	Finished      bool
	HasFinding    bool
}

// storeCriterion is one row of item_criteria.
type storeCriterion struct {
	ItemID      string
	CriterionID string
	Text        string
	State       string
	ClaimClass  string
	LiveCheck   string
}

// storeCriterionSupersession is one row of item_criterion_supersessions.
type storeCriterionSupersession struct {
	ItemID      string
	CriterionID string
	Seq         int
	PriorText   string
	PriorHash   string
	NewText     string
	NewHash     string
	Reason      string
	By          string
	At          string
}

// Edge kinds stored in item_edges.kind.
const (
	edgeKindBlockedBy   = "blocked_by"
	edgeKindAfter       = "after"
	edgeKindDerivedFrom = "derived_from"
)

// storeEdge is one scheduling dependency edge (blocked_by or after).
type storeEdge struct {
	ItemID    string
	BlockedBy string
	Kind      string
}

// storeLane is one row of lanes.
type storeLane struct {
	ActiveNodes []string
	LaneID      string
	State       string
	// RetentionState is lanes.retention_state ("" on a store that predates the column).
	// "examining" marks a canonical examining-gate lane whose legacy state is idle.
	RetentionState string
	RunID          string
	LeasedUntilMS  *int64
	// ResumedSeq is the seq of the latest run.resume for the run holding the lease. A
	// resume newer than that run's `runs` row is a continuation of the same run, which
	// keeps its earlier (paused) row until it finishes: the lease is live work, not a
	// finished run settling.
	ResumedSeq int64
	// DeadRunID and DeadResumedSeq preserve the lease's run identity when a leased run
	// is proven dead before the loop reaps it, so lanes can report its outcome as
	// "interrupted" while projecting the lane itself as idle.
	DeadRunID      string
	DeadResumedSeq int64
}

// storeRun is one row of runs, with the spend the run recorded. UsageTokens and CostUSD
// are pointers because "the backend reported nothing" and "the run cost zero" are
// different answers, and a 0 in their place would be a measurement nobody made.
type storeRun struct {
	TranscriptPath string // Only a recorded child session supplies an alternate log.
	RunID          string
	ItemID         string
	LaneID         string
	Backend        string
	Seat           string
	Workflow       string
	Node           string
	State          string
	EndCause       string
	ExitCode       *int
	StartedAtMS    int64
	FinishedAtMS   int64
	EventSeq       int64
	UsageTokens    *int64
	CostUSD        *float64
	RunnerPID      *int
	RunnerStart    string
}

// storeCandidate is one row of candidates.
type storeCandidate struct {
	CandidateID string
	ItemID      string
	BaseRef     string
	BaseSHA     string
	HeadSHA     string
	TreeSHA     string
	State       string
	EnqueuedMS  int64
}

// storeAttempt is one row of landing_attempts.
type storeAttempt struct {
	AttemptID   string
	CandidateID string
	VerdictID   string
	Result      string
	Reason      string
	TrunkBefore string
	TrunkAfter  string
}

// storeDispatch is one row of dispatches: the loop's own decision, written by the tick
// that made it.
type storeDispatch struct {
	DecisionID   string
	ItemID       string
	LaneID       string
	RunID        string
	Action       string
	Reason       string
	DispatchedMS int64
	PassID       string
}

// nullableString reads a TEXT column that may be NULL.
func nullableString(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}

// readItems answers every item in the store, ordered by id so two reads of one moment
// answer the same order. The queue's rank is selected with it: the board's order is
// rank first, and a store too old to carry the column answers the same rows unranked
// rather than refusing the whole board.
func definitionForReader(r *store.Reader) (definition.Definition, bool) {
	if r == nil {
		return definition.Definition{}, false
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return definition.Definition{}, false
	}
	return declared.Parsed, true
}

func lifecycleFor(d definition.Definition, kind string) definition.Lifecycle {
	if lc, ok := d.LifecycleFor(kind); ok {
		return lc
	}
	return definition.Lifecycle{
		States:      d.States,
		Ready:       d.Ready,
		Blocked:     d.Blocked,
		Closed:      d.Closed,
		Finished:    d.Finished,
		Transitions: d.Transitions,
	}
}

func isClosedState(d definition.Definition, kind, state string) bool {
	if state == "closed" {
		return true
	}
	lc := lifecycleFor(d, kind)
	return lc.Closed != "" && state == lc.Closed
}

func definitionFinished(r *store.Reader) map[string]bool {
	declared, ok := definitionForReader(r)
	if !ok {
		return nil
	}
	all := declared.AllFinished()
	out := make(map[string]bool, len(all))
	for _, state := range all {
		out[state] = true
	}
	return out
}

// finishedByStateOf counts items in each charter-declared finished state, seeded with 0
// for every state in finished so zero-count outcomes remain countable.
// readItemStateCounts aggregates item counts by raw state using a covering index
// scan on items_state instead of loading all terminal item rows.
func readItemStateCounts(r *store.Reader) (map[string]int, error) {
	counts := map[string]int{}
	rows, err := r.Query(`SELECT state, COUNT(*) FROM items GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		counts[state] = n
	}
	return counts, rows.Err()
}

func finishedByStateFromCounts(finished []string, stateCounts map[string]int) map[string]int {
	counts := make(map[string]int, len(finished))
	for _, state := range finished {
		if state != "" {
			counts[state] = stateCounts[state]
		}
	}
	return counts
}

func readItemsByIDs(r *store.Reader, itemIDs []string) ([]storeItem, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	var items []storeItem
	const chunk = 200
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
		part, err := readItemsWhere(r, `WHERE item_id IN (`+placeholders+`)`, args)
		if err != nil {
			return nil, err
		}
		items = append(items, part...)
	}
	return enrichSnapshotItems(r, items)
}

// finishedByStateFromDB counts items in each charter-declared finished state using
// a covering index scan on items_state instead of loading all terminal item rows.
func finishedByStateFromDB(r *store.Reader, finished []string) (map[string]int, error) {
	counts := make(map[string]int, len(finished))
	for _, state := range finished {
		if state != "" {
			counts[state] = 0
		}
	}
	rows, err := r.Query(`SELECT state, COUNT(*) FROM items GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		if _, ok := counts[state]; ok {
			counts[state] += n
		}
	}
	return counts, rows.Err()
}

// readActiveItems reads non-terminal items using the literal partial-index predicate
// matching items_active, plus any extraItemIDs (e.g., terminal items with a live run).
func readActiveItems(r *store.Reader, extraItemIDs []string) ([]storeItem, error) {
	items, err := readItemsWhere(r, `WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`, nil)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		seen[it.ItemID] = true
	}
	var missing []string
	for _, id := range extraItemIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		const chunk = 200
		for start := 0; start < len(missing); start += chunk {
			end := start + chunk
			if end > len(missing) {
				end = len(missing)
			}
			batch := missing[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			extra, err := readItemsWhere(r, `WHERE item_id IN (`+placeholders+`)`, args)
			if err != nil {
				return nil, err
			}
			items = append(items, extra...)
		}
		sort.Slice(items, func(i, j int) bool { return items[i].ItemID < items[j].ItemID })
	}
	return enrichSnapshotItems(r, items)
}

func readItemsWhere(r *store.Reader, whereClause string, args []any) ([]storeItem, error) {
	rows, err := r.Query(`SELECT item_id, title, COALESCE(body_ref, ''), state,
		COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, ''), COALESCE(rank, '') FROM items `+whereClause+` ORDER BY item_id`, args...)
	if isMissingColumn(err) {
		rows, err = r.Query(`SELECT item_id, title, COALESCE(body_ref, ''), state,
			COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, '') FROM items `+whereClause+` ORDER BY item_id`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []storeItem
		for rows.Next() {
			var it storeItem
			var paths string
			if err := rows.Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc,
				&it.UpdatedAtMS, &paths); err != nil {
				return nil, err
			}
			if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
				return nil, fmt.Errorf("item %s: %w", it.ItemID, err)
			}
			out = append(out, it)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		rows.Close()
		if err := fillItemIntakeSources(r, out); err != nil {
			return nil, err
		}
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeItem
	for rows.Next() {
		var it storeItem
		var paths string
		if err := rows.Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc,
			&it.UpdatedAtMS, &paths, &it.Rank); err != nil {
			return nil, err
		}
		if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
			return nil, fmt.Errorf("item %s: %w", it.ItemID, err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := fillItemIntakeSources(r, out); err != nil {
		return nil, err
	}
	if err := fillItemFindings(r, out); err != nil {
		return nil, err
	}
	if err := fillItemKinds(r, out); err != nil {
		return nil, err
	}
	return out, nil
}

func enrichSnapshotItems(r *store.Reader, items []storeItem) ([]storeItem, error) {
	if len(items) == 0 {
		return items, nil
	}
	if err := fillItemKinds(r, items); err != nil {
		return nil, err
	}
	if err := fillItemCategoriesAndMilestones(r, items); err != nil {
		return nil, err
	}
	finished := definitionFinished(r)
	def, hasDef := definitionForReader(r)
	ids := make([]string, len(items))
	var blockedIDs []string
	for i := range items {
		ids[i] = items[i].ItemID
		if hasDef {
			items[i].Finished = lifecycleFor(def, items[i].Kind).IsFinished(items[i].State)
		} else {
			items[i].Finished = finished[items[i].State]
		}
		if items[i].State == "blocked" {
			blockedIDs = append(blockedIDs, items[i].ItemID)
		}
	}
	owed, err := ownercriteria.ReadOwnerCriteriaForItems(r, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].OwnerOwed = owed[items[i].ItemID]
	}
	if len(blockedIDs) > 0 {
		waiting, err := itemmeta.ReadBlockedWaitingOnForItems(r, blockedIDs)
		if err != nil {
			return nil, err
		}
		for i := range items {
			items[i].Waiter, items[i].WaitingReason = waiting[items[i].ItemID].Waiter, waiting[items[i].ItemID].Reason
			items[i].WaitingSource = waiting[items[i].ItemID].Source
		}
	}
	express, err := readExpressItemSetFor(r, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Express = express[items[i].ItemID]
	}
	return items, nil
}

func readItemStatesAndFindingsByIDs(r *store.Reader, itemIDs []string) (map[string]string, map[string]bool, error) {
	states := map[string]string{}
	findings := map[string]bool{}
	if len(itemIDs) == 0 {
		return states, findings, nil
	}
	hasFinding, err := hasItemsColumn(r, "finding")
	if err != nil {
		return nil, nil, err
	}
	findingExpr := "''"
	if hasFinding {
		findingExpr = "COALESCE(finding, '')"
	}
	const chunk = 200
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
		rows, err := r.Query(`SELECT item_id, state, `+findingExpr+` FROM items WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id, state, finding string
			if err := rows.Scan(&id, &state, &finding); err != nil {
				rows.Close()
				return nil, nil, err
			}
			states[id] = state
			if finding != "" {
				findings[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
	}
	return states, findings, nil
}

func finishedByStateOf(finished []string, items []storeItem) map[string]int {
	counts := make(map[string]int, len(finished))
	for _, state := range finished {
		if state != "" {
			counts[state] = 0
		}
	}
	for _, it := range items {
		if _, ok := counts[it.State]; ok {
			counts[it.State]++
		}
	}
	return counts
}

func readItems(r *store.Reader) ([]storeItem, error) {
	items, err := readItemsBase(r)
	if err != nil {
		return nil, err
	}
	if err := fillItemKinds(r, items); err != nil {
		return nil, err
	}
	if err := fillItemCategoriesAndMilestones(r, items); err != nil {
		return nil, err
	}
	finished := definitionFinished(r)
	def, hasDef := definitionForReader(r)
	owed, err := ownercriteria.ReadOwnerCriteria(r)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].OwnerOwed = owed[items[i].ItemID]
		if hasDef {
			items[i].Finished = lifecycleFor(def, items[i].Kind).IsFinished(items[i].State)
		} else {
			items[i].Finished = finished[items[i].State]
		}
	}
	waiting, err := itemmeta.ReadBlockedWaitingOn(r)
	if err != nil {
		return nil, err
	}
	express, err := readExpressItemSet(r)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Waiter, items[i].WaitingReason = waiting[items[i].ItemID].Waiter, waiting[items[i].ItemID].Reason
		items[i].WaitingSource = waiting[items[i].ItemID].Source
		items[i].Express = express[items[i].ItemID]
	}
	return items, nil
}

func readOpenItems(r *store.Reader) ([]storeItem, error) {
	finished := definitionFinished(r)
	var finishedStates []string
	for s, isFin := range finished {
		if isFin {
			finishedStates = append(finishedStates, s)
		}
	}
	if len(finishedStates) == 0 {
		return readItems(r)
	}
	// Use literal SQL predicate matching the items_active partial index when the
	// charter's finished set includes the three standard terminal states, then filter
	// any additional custom finished states in Go.
	whereClause := ""
	var args []any
	if finished["landed"] && finished["closed"] && finished["resolved-elsewhere"] {
		whereClause = `WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere')`
	} else {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(finishedStates)), ",")
		args = make([]any, len(finishedStates))
		for i, s := range finishedStates {
			args[i] = s
		}
		whereClause = `WHERE state NOT IN (` + placeholders + `)`
	}
	rows, err := r.Query(`SELECT item_id, title, COALESCE(body_ref, ''), state,
		COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, ''), COALESCE(rank, '') FROM items
		`+whereClause+` ORDER BY item_id`, args...)
	if isMissingColumn(err) {
		rows, err = r.Query(`SELECT item_id, title, COALESCE(body_ref, ''), state,
			COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, '') FROM items
			`+whereClause+` ORDER BY item_id`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var items []storeItem
		for rows.Next() {
			var it storeItem
			var paths string
			if err := rows.Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc,
				&it.UpdatedAtMS, &paths); err != nil {
				return nil, err
			}
			if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
				return nil, fmt.Errorf("item %s: %w", it.ItemID, err)
			}
			if !finished[it.State] {
				items = append(items, it)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return enrichOpenItems(r, items, finished)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []storeItem
	for rows.Next() {
		var it storeItem
		var paths string
		if err := rows.Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc,
			&it.UpdatedAtMS, &paths, &it.Rank); err != nil {
			return nil, err
		}
		if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
			return nil, fmt.Errorf("item %s: %w", it.ItemID, err)
		}
		if !finished[it.State] {
			items = append(items, it)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := fillItemFindings(r, items); err != nil {
		return nil, err
	}
	if err := fillItemKinds(r, items); err != nil {
		return nil, err
	}
	return enrichOpenItems(r, items, finished)
}

func hasItemsColumn(r *store.Reader, name string) (bool, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = ?)`, name).Scan(&exists); err != nil {
		if isMissingTable(err) {
			return false, nil
		}
		return false, err
	}
	return exists, nil
}

func fillItemFindings(r *store.Reader, items []storeItem) error {
	if len(items) == 0 {
		return nil
	}
	hasFinding, err := hasItemsColumn(r, "finding")
	if err != nil || !hasFinding {
		return err
	}
	found := map[string]bool{}
	const batchSize = 200
	for start := 0; start < len(items); start += batchSize {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		batch := items[start:end]
		args := make([]any, len(batch))
		for i, it := range batch {
			args[i] = it.ItemID
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id FROM items WHERE item_id IN (`+placeholders+`) AND COALESCE(finding, '') != ''`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			found[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	for i := range items {
		if found[items[i].ItemID] {
			items[i].HasFinding = true
		}
	}
	return nil
}

func fillItemKinds(r *store.Reader, items []storeItem) error {
	if len(items) == 0 {
		return nil
	}
	hasKind, err := hasItemsColumn(r, "kind")
	if err != nil || !hasKind {
		return err
	}
	kinds := map[string]string{}
	const batchSize = 200
	for start := 0; start < len(items); start += batchSize {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		batch := items[start:end]
		args := make([]any, len(batch))
		for i, it := range batch {
			args[i] = it.ItemID
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, COALESCE(kind, '') FROM items WHERE item_id IN (`+placeholders+`) AND COALESCE(kind, '') != ''`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, kind string
			if err := rows.Scan(&id, &kind); err != nil {
				rows.Close()
				return err
			}
			kinds[id] = kind
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
	}
	for i := range items {
		if k, ok := kinds[items[i].ItemID]; ok {
			items[i].Kind = k
		}
	}
	return nil
}

func fillItemCategoriesAndMilestones(r *store.Reader, items []storeItem) error {
	if len(items) == 0 {
		return nil
	}
	type itemMetaRow struct {
		category         string
		roadmapMilestone string
		seat             string
		workflow         string
		trunkRepair      bool
	}
	cols := map[string]bool{}
	for _, col := range []string{"category", "roadmap_milestone", "seat", "workflow", "trunk_repair"} {
		has, err := hasItemsColumn(r, col)
		if err != nil {
			return err
		}
		cols[col] = has
	}
	meta := map[string]itemMetaRow{}
	if cols["category"] || cols["roadmap_milestone"] || cols["seat"] || cols["workflow"] || cols["trunk_repair"] {
		sel := func(name, fallback string) string {
			if cols[name] {
				return "COALESCE(" + name + ", " + fallback + ")"
			}
			return fallback
		}
		selectCols := `SELECT item_id, ` +
			sel("category", "''") + `, ` +
			sel("roadmap_milestone", "''") + `, ` +
			sel("seat", "''") + `, ` +
			sel("workflow", "''") + `, ` +
			sel("trunk_repair", "0") + ` FROM items WHERE item_id IN (`
		const batchSize = 200
		for start := 0; start < len(items); start += batchSize {
			end := start + batchSize
			if end > len(items) {
				end = len(items)
			}
			batch := items[start:end]
			args := make([]any, len(batch))
			for i, it := range batch {
				args[i] = it.ItemID
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(selectCols+placeholders+`)`, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id string
				var row itemMetaRow
				var tr int
				if err := rows.Scan(&id, &row.category, &row.roadmapMilestone, &row.seat, &row.workflow, &tr); err != nil {
					rows.Close()
					return err
				}
				row.trunkRepair = tr != 0
				meta[id] = row
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
	}
	for i := range items {
		m := meta[items[i].ItemID]
		cat := m.category
		if cat == "" {
			cat = itemmeta.ClassifyCategory(itemmeta.CategoryInput{
				ItemID:       items[i].ItemID,
				Title:        items[i].Title,
				Seat:         m.seat,
				Workflow:     m.workflow,
				IntakeSource: items[i].IntakeSource,
				TrunkRepair:  m.trunkRepair,
				AllowedPaths: items[i].AllowedPaths,
			})
		}
		items[i].Category = cat
		items[i].RoadmapMilestone = itemmeta.OperationalMilestone(m.roadmapMilestone, cat, items[i].ItemID, items[i].IntakeSource, m.trunkRepair)
	}
	return nil
}

func enrichOpenItems(r *store.Reader, items []storeItem, finished map[string]bool) ([]storeItem, error) {
	if len(items) == 0 {
		return items, nil
	}
	if err := fillItemKinds(r, items); err != nil {
		return nil, err
	}
	if err := fillItemCategoriesAndMilestones(r, items); err != nil {
		return nil, err
	}
	def, hasDef := definitionForReader(r)
	itemIDs := make([]string, len(items))
	var blockedIDs []string
	for i, it := range items {
		itemIDs[i] = it.ItemID
		if hasDef {
			items[i].Finished = lifecycleFor(def, it.Kind).IsFinished(it.State)
		} else {
			items[i].Finished = finished[it.State]
		}
		if it.State == "blocked" {
			blockedIDs = append(blockedIDs, it.ItemID)
		}
	}
	owed, err := ownercriteria.ReadOwnerCriteriaForItems(r, itemIDs)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].OwnerOwed = owed[items[i].ItemID]
	}
	if len(blockedIDs) > 0 {
		waiting, err := itemmeta.ReadBlockedWaitingOnForItems(r, blockedIDs)
		if err != nil {
			return nil, err
		}
		for i := range items {
			items[i].Waiter, items[i].WaitingReason = waiting[items[i].ItemID].Waiter, waiting[items[i].ItemID].Reason
			items[i].WaitingSource = waiting[items[i].ItemID].Source
		}
	}
	return items, nil
}

func readItemsBase(r *store.Reader) ([]storeItem, error) {
	rows, err := r.Query(`SELECT item_id, title, COALESCE(body_ref, ''), state,
		COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, ''), COALESCE(rank, '') FROM items ORDER BY item_id`)
	if isMissingColumn(err) {
		return readItemsUnranked(r)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeItem
	for rows.Next() {
		var it storeItem
		var paths string
		if err := rows.Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc,
			&it.UpdatedAtMS, &paths, &it.Rank); err != nil {
			return nil, err
		}
		if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
			return nil, fmt.Errorf("item %s: %w", it.ItemID, err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := fillItemIntakeSources(r, out); err != nil {
		return nil, err
	}
	if err := fillItemFindings(r, out); err != nil {
		return nil, err
	}
	if err := fillItemKinds(r, out); err != nil {
		return nil, err
	}
	return out, nil
}

// readItemsUnranked is readItems for a store that predates the rank column: the same
// rows, every one unranked.
func readItemsUnranked(r *store.Reader) ([]storeItem, error) {
	rows, err := r.Query(`SELECT item_id, title, COALESCE(body_ref, ''), state,
		COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, '') FROM items ORDER BY item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeItem
	for rows.Next() {
		var it storeItem
		var paths string
		if err := rows.Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc,
			&it.UpdatedAtMS, &paths); err != nil {
			return nil, err
		}
		if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
			return nil, fmt.Errorf("item %s: %w", it.ItemID, err)
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := fillItemIntakeSources(r, out); err != nil {
		return nil, err
	}
	return out, nil
}

// fillItemIntakeSources resolves intake_source for every item in batch using the exact
// precedence order of intakemeta.Resolve, avoiding per-item SQL and item_splits scans.
func fillItemIntakeSources(r *store.Reader, items []storeItem) error {
	if len(items) == 0 {
		return nil
	}
	cols := map[string]bool{}
	colRows, err := r.Query(`SELECT name FROM pragma_table_info('items')`)
	if err != nil {
		return fmt.Errorf("checking items columns: %w", err)
	}
	for colRows.Next() {
		var name string
		if err := colRows.Scan(&name); err != nil {
			colRows.Close()
			return err
		}
		cols[name] = true
	}
	if err := colRows.Err(); err != nil {
		colRows.Close()
		return err
	}
	colRows.Close()

	intakeExpr := "''"
	if cols["intake_source"] {
		intakeExpr = "COALESCE(intake_source, '')"
	}
	wfExpr := "''"
	if cols["workflow"] {
		wfExpr = "COALESCE(workflow, '')"
	}
	repairExpr := "''"
	if cols["repair_kind"] {
		repairExpr = "COALESCE(repair_kind, '')"
	}
	storedByID := make(map[string]string, len(items))
	repairByID := make(map[string]string, len(items))
	workflowByID := make(map[string]string, len(items))
	const batchSize = 200
	for start := 0; start < len(items); start += batchSize {
		end := start + batchSize
		if end > len(items) {
			end = len(items)
		}
		batch := items[start:end]
		args := make([]any, len(batch))
		for i, it := range batch {
			args[i] = it.ItemID
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		metaRows, err := r.Query(`SELECT item_id, `+intakeExpr+`, `+wfExpr+`, `+repairExpr+` FROM items WHERE item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return err
		}
		for metaRows.Next() {
			var id, stored, wf, repair string
			if err := metaRows.Scan(&id, &stored, &wf, &repair); err != nil {
				metaRows.Close()
				return err
			}
			if stored != "" {
				storedByID[id] = stored
			}
			if repair != "" {
				repairByID[id] = repair
			}
			if wf != "" {
				workflowByID[id] = wf
			}
		}
		if err := metaRows.Err(); err != nil {
			metaRows.Close()
			return err
		}
		metaRows.Close()
	}

	// The stored door and repair kind are what a milestone cutoff's admission reads. IntakeSource
	// below may be derived from the ID for display, so the stored value is kept apart.
	for i := range items {
		items[i].StoredIntakeSource = storedByID[items[i].ItemID]
		items[i].RepairKind = repairByID[items[i].ItemID]
	}
	var missingIdx []int
	for i := range items {
		if s := storedByID[items[i].ItemID]; s != "" {
			items[i].IntakeSource = s
		} else {
			missingIdx = append(missingIdx, i)
		}
	}
	if len(missingIdx) == 0 {
		return nil
	}

	readIDSet := func(query string) (map[string]bool, error) {
		set := map[string]bool{}
		qrows, qerr := r.Query(query)
		if isMissingTable(qerr) {
			return set, nil
		}
		if qerr != nil {
			return nil, qerr
		}
		defer qrows.Close()
		for qrows.Next() {
			var id string
			if err := qrows.Scan(&id); err != nil {
				return nil, err
			}
			set[id] = true
		}
		return set, qrows.Err()
	}

	ideaSet, err := readIDSet(`SELECT item_id FROM idea_intake`)
	if err != nil {
		return err
	}
	splitPartSet := map[string]bool{}
	needSplits := false
	for _, idx := range missingIdx {
		if strings.HasPrefix(items[idx].ItemID, "item-part-") {
			needSplits = true
			break
		}
	}
	if needSplits {
		srows, serr := r.Query(`SELECT parent_id, statement FROM item_splits`)
		if serr != nil && !isMissingTable(serr) {
			return serr
		}
		if serr == nil {
			for srows.Next() {
				var parentID, raw string
				if err := srows.Scan(&parentID, &raw); err != nil {
					srows.Close()
					return err
				}
				var st struct {
					Parts []splitPart `json:"parts"`
				}
				if err := json.Unmarshal([]byte(raw), &st); err != nil {
					srows.Close()
					return fmt.Errorf("decoding item_splits for %q: %w", parentID, err)
				}
				for _, p := range st.Parts {
					splitPartSet[splitPartID(parentID, p.Label, p)] = true
				}
			}
			if err := srows.Err(); err != nil {
				srows.Close()
				return err
			}
			srows.Close()
		}
	}
	requestSet, err := readIDSet(`SELECT item_id FROM request_words`)
	if err != nil {
		return err
	}
	planWaitSet, err := readIDSet(`SELECT DISTINCT item_id FROM item_question_waits WHERE source = 'plan'`)
	if err != nil {
		return err
	}
	var syncAddSet map[string]bool
	loadSyncAddSet := func() (map[string]bool, error) {
		if syncAddSet != nil {
			return syncAddSet, nil
		}
		set, err := readIDSet(`SELECT DISTINCT object_id FROM events WHERE kind = 'item.add' AND object_id IS NOT NULL AND json_valid(payload) AND json_extract(payload, '$.filed_by') = 'sync'`)
		if err != nil {
			return nil, err
		}
		syncAddSet = set
		return syncAddSet, nil
	}

	for _, idx := range missingIdx {
		it := &items[idx]
		id := it.ItemID
		switch {
		case strings.HasPrefix(id, "item-comment-"):
			it.IntakeSource = "comment"
		case ideaSet[id]:
			it.IntakeSource = "idea"
		case splitPartSet[id]:
			it.IntakeSource = "split"
		case requestSet[id]:
			it.IntakeSource = "request"
		case workflowByID[id] == "doc-triage@v1":
			it.IntakeSource = "doc-triage"
		case strings.HasPrefix(id, "item-design-"):
			it.IntakeSource = "sync-design"
		case isGeneratedIntakeItemID(id):
			it.IntakeSource = "generated"
		case isCompanionPlanRef(it.BodyRef) || planWaitSet[id]:
			it.IntakeSource = "sync-plan"
		default:
			set, err := loadSyncAddSet()
			if err != nil {
				return err
			}
			if set[id] {
				it.IntakeSource = "sync-block"
			} else {
				it.IntakeSource = "apply"
			}
		}
	}
	return nil
}

func isGeneratedIntakeItemID(itemID string) bool {
	for _, prefix := range []string{
		"fixer-main-",
		"flaky-",
		"revert-main-",
		"disable-main-",
		"defect-",
		"gate-budget-",
		"sync-remote-",
		"rebase-fork-",
		"item-help-",
		"disabled-repair-",
	} {
		if strings.HasPrefix(itemID, prefix) {
			return true
		}
	}
	if orig, ok := strings.CutPrefix(itemID, "rewrite-"); ok {
		return isItemIDShape(orig)
	}
	return false
}

func isItemIDShape(s string) bool {
	if !strings.HasPrefix(s, "item-") || len(s) <= len("item-") {
		return false
	}
	for i := len("item-"); i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func isCompanionPlanRef(bodyRef string) bool {
	if bodyRef == "" {
		return false
	}
	doc := strings.SplitN(bodyRef, "#", 2)[0]
	return strings.HasSuffix(doc, "-plan.md")
}

// decodeAllowedPaths reads the fence's stored form: the list as JSON text, which is the
// shape tillr-item writes into the column (its encodeAllowedPaths). Splitting the column
// on a delimiter instead hands the whole escaped list through as one path, which reads to
// an operator as a fence with a single entry.
//
// An empty column is no fence — every item stored before the column existed — and answers
// an empty list, so an item with no fence is an empty array rather than a list holding an
// empty string. A value that is not JSON is an error rather than a split: this face reports
// a fence it cannot read instead of inventing one it can.
func decodeAllowedPaths(stored string) ([]string, error) {
	if stored == "" {
		return []string{}, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(stored), &paths); err != nil {
		return nil, fmt.Errorf("reading allowed_paths: %w", err)
	}
	if paths == nil {
		return []string{}, nil
	}
	return paths, nil
}

// readItem answers one item, and whether the store carries it.
func readItem(r *store.Reader, itemID string) (storeItem, bool, error) {
	var it storeItem
	var paths string
	err := r.QueryRow(`SELECT item_id, title, COALESCE(body_ref, ''), state,
		COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, ''), COALESCE(rank, '')
		FROM items WHERE item_id = ?`, itemID).
		Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc, &it.UpdatedAtMS, &paths, &it.Rank)
	if isMissingColumn(err) {
		err = r.QueryRow(`SELECT item_id, title, COALESCE(body_ref, ''), state,
			COALESCE(design_doc, ''), updated_at, COALESCE(allowed_paths, '')
			FROM items WHERE item_id = ?`, itemID).
			Scan(&it.ItemID, &it.Title, &it.BodyRef, &it.State, &it.DesignDoc, &it.UpdatedAtMS, &paths)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return storeItem{}, false, nil
	}
	if err != nil {
		return storeItem{}, false, err
	}
	if it.AllowedPaths, err = decodeAllowedPaths(paths); err != nil {
		return storeItem{}, false, fmt.Errorf("item %s: %w", itemID, err)
	}
	if resolved, err := intakemeta.Resolve(r, it.ItemID); err != nil {
		return storeItem{}, false, fmt.Errorf("item %s intake_source: %w", itemID, err)
	} else {
		it.IntakeSource = resolved
	}
	if hasKind, err := hasItemsColumn(r, "kind"); err != nil {
		return storeItem{}, false, err
	} else if hasKind {
		if err := r.QueryRow(`SELECT COALESCE(kind, '') FROM items WHERE item_id = ?`, itemID).Scan(&it.Kind); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return storeItem{}, false, err
		}
	}
	if def, ok := definitionForReader(r); ok {
		it.Finished = lifecycleFor(def, it.Kind).IsFinished(it.State)
	} else {
		it.Finished = definitionFinished(r)[it.State]
	}
	if hasFinding, err := hasItemsColumn(r, "finding"); err != nil {
		return storeItem{}, false, err
	} else if hasFinding {
		if err := r.QueryRow(`SELECT COALESCE(finding, '') != '' FROM items WHERE item_id = ?`, itemID).Scan(&it.HasFinding); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return storeItem{}, false, err
		}
	}
	if it.State == itemmeta.StateBlocked {
		w, _, err := itemmeta.ReadWaitingOn(r, itemID)
		if err != nil {
			return storeItem{}, false, err
		}
		if w != nil {
			it.Waiter, it.WaitingReason, it.WaitingSource = w.Waiter, w.Reason, w.Source
		}
	}
	one := []storeItem{it}
	if err := fillItemCategoriesAndMilestones(r, one); err != nil {
		return storeItem{}, false, err
	}
	return one[0], true, nil
}

func itemCriteriaColumns(r *store.Reader) (hasClaimClass, hasLiveCheck bool, err error) {
	rows, err := r.Query(`SELECT name FROM pragma_table_info('item_criteria')`)
	if err != nil {
		return false, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, false, err
		}
		switch name {
		case "claim_class":
			hasClaimClass = true
		case "live_check":
			hasLiveCheck = true
		}
	}
	return hasClaimClass, hasLiveCheck, rows.Err()
}

// readCriteria answers every criterion of one item, in the item's own order.
func readCriteria(r *store.Reader, itemID string) ([]storeCriterion, error) {
	hasClaimClass, hasLiveCheck, err := itemCriteriaColumns(r)
	if err != nil {
		return nil, err
	}
	claimSel := "''"
	if hasClaimClass {
		claimSel = "COALESCE(claim_class, '')"
	}
	liveSel := "''"
	if hasLiveCheck {
		liveSel = "COALESCE(live_check, '')"
	}
	rows, err := r.Query(`SELECT item_id, criterion_id, text, state, `+claimSel+`, `+liveSel+` FROM item_criteria
		WHERE item_id = ? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeCriterion
	for rows.Next() {
		var c storeCriterion
		if err := rows.Scan(&c.ItemID, &c.CriterionID, &c.Text, &c.State, &c.ClaimClass, &c.LiveCheck); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// readCriterionSupersessions answers every supersession of one item's criteria, keyed by
// criterion_id in sequence order. Older stores without item_criterion_supersessions return
// nil without error.
func readCriterionSupersessions(r *store.Reader, itemID string) (map[string][]storeCriterionSupersession, error) {
	var hasTable bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'item_criterion_supersessions')`).Scan(&hasTable); err != nil {
		return nil, err
	}
	if !hasTable {
		return nil, nil
	}
	rows, err := r.Query(
		`SELECT item_id, criterion_id, seq, prior_text, prior_hash, new_text, new_hash, reason, "by", at
		FROM item_criterion_supersessions
		WHERE item_id = ?
		ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id")+`, seq ASC`,
		itemID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]storeCriterionSupersession)
	for rows.Next() {
		var cs storeCriterionSupersession
		if err := rows.Scan(&cs.ItemID, &cs.CriterionID, &cs.Seq, &cs.PriorText, &cs.PriorHash, &cs.NewText, &cs.NewHash, &cs.Reason, &cs.By, &cs.At); err != nil {
			return nil, err
		}
		out[cs.CriterionID] = append(out[cs.CriterionID], cs)
	}
	return out, rows.Err()
}

// readItemVerdicts reads recorded authorship and findings from each verdict event.
// Sequence order retains repeated judgments of the same criterion.
func readItemVerdicts(r *store.Reader, itemID string) ([]verdictView, error) {
	rows, err := r.Query(`SELECT payload, ts FROM events
		WHERE kind = 'item.verdict' AND object_type = 'item' AND object_id = ? ORDER BY seq`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []verdictView{}
	for rows.Next() {
		var payload string
		var ts int64
		if err := rows.Scan(&payload, &ts); err != nil {
			return nil, err
		}
		var v verdictView
		if err := json.Unmarshal([]byte(payload), &v); err != nil {
			return nil, err
		}
		if v.RecordedAt == "" {
			v.RecordedAt = time.UnixMilli(ts).UTC().Format(time.RFC3339Nano)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func hasItemEdgesKindColumn(r *store.Reader) (bool, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('item_edges') WHERE name = 'kind')`).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// readClosedBlockers names abandoned prerequisites; a landed item, a closed item with
// a verified no_change finding, or a legacy ordering-only after edge is not an alarm.
func readClosedBlockers(r *store.Reader, itemID, waiter string) ([]string, error) {
	waiterID := ""
	if strings.HasPrefix(waiter, "item:") {
		waiterID = strings.TrimPrefix(waiter, "item:")
	}
	hasKind, err := hasItemEdgesKindColumn(r)
	if err != nil {
		return nil, err
	}
	hasFinding, err := hasItemsColumn(r, "finding")
	if err != nil {
		return nil, err
	}
	edgeSubquery := `SELECT blocked_by FROM item_edges WHERE item_id = ?`
	if hasKind {
		edgeSubquery = `SELECT blocked_by FROM item_edges WHERE item_id = ? AND COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') = '` + edgeKindBlockedBy + `'`
	}
	findingFilter := ``
	if hasFinding {
		findingFilter = ` AND COALESCE(finding, '') = ''`
	}
	// Reading items once also deduplicates a waiter recorded as an edge as well.
	rows, err := r.Query(`SELECT item_id FROM items WHERE state = 'closed'`+findingFilter+`
		AND (item_id IN (`+edgeSubquery+`) OR item_id = ?)
		ORDER BY item_id`, itemID, waiterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// readEdges answers the item's scheduling edges, ordered by the target item.
func readEdges(r *store.Reader, itemID string) ([]storeEdge, error) {
	hasKind, err := hasItemEdgesKindColumn(r)
	if err != nil {
		return nil, err
	}
	query := `SELECT item_id, blocked_by, '` + edgeKindBlockedBy + `' FROM item_edges WHERE item_id = ? ORDER BY blocked_by`
	if hasKind {
		query = `SELECT item_id, blocked_by, COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') FROM item_edges WHERE item_id = ? AND COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') != '` + edgeKindDerivedFrom + `' ORDER BY blocked_by`
	}
	rows, err := r.Query(query, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeEdge
	for rows.Next() {
		var e storeEdge
		if err := rows.Scan(&e.ItemID, &e.BlockedBy, &e.Kind); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// readAllEdges answers every scheduling edge in the store, keyed by item_id.
func readEdgesForItems(r *store.Reader, itemIDs []string) (map[string][]storeEdge, error) {
	out := map[string][]storeEdge{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	hasKind, err := hasItemEdgesKindColumn(r)
	if err != nil {
		return nil, err
	}
	const chunk = 200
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
		query := `SELECT item_id, blocked_by, '` + edgeKindBlockedBy + `' FROM item_edges WHERE item_id IN (` + placeholders + `) ORDER BY item_id, blocked_by`
		if hasKind {
			query = `SELECT item_id, blocked_by, COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') FROM item_edges WHERE item_id IN (` + placeholders + `) AND COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') != '` + edgeKindDerivedFrom + `' ORDER BY item_id, blocked_by`
		}
		rows, err := r.Query(query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var e storeEdge
			if err := rows.Scan(&e.ItemID, &e.BlockedBy, &e.Kind); err != nil {
				rows.Close()
				return nil, err
			}
			out[e.ItemID] = append(out[e.ItemID], e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func readAllEdges(r *store.Reader) (map[string][]storeEdge, error) {
	hasKind, err := hasItemEdgesKindColumn(r)
	if err != nil {
		return nil, err
	}
	query := `SELECT item_id, blocked_by, '` + edgeKindBlockedBy + `' FROM item_edges ORDER BY item_id, blocked_by`
	if hasKind {
		query = `SELECT item_id, blocked_by, COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') FROM item_edges WHERE COALESCE(NULLIF(kind, ''), '` + edgeKindBlockedBy + `') != '` + edgeKindDerivedFrom + `' ORDER BY item_id, blocked_by`
	}
	rows, err := r.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]storeEdge{}
	for rows.Next() {
		var e storeEdge
		if err := rows.Scan(&e.ItemID, &e.BlockedBy, &e.Kind); err != nil {
			return nil, err
		}
		out[e.ItemID] = append(out[e.ItemID], e)
	}
	return out, rows.Err()
}

func readerStorePath(r *store.Reader) string {
	if r == nil {
		return ""
	}
	rows, err := r.Query(`PRAGMA database_list`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			return ""
		}
		if name == "main" {
			if file == ":memory:" {
				return ""
			}
			return file
		}
	}
	return ""
}

func defaultLoopDir(storePath, loopDir string) string {
	if loopDir != "" {
		return loopDir
	}
	if storePath == "" {
		return ""
	}
	stateDir := filepath.Dir(storePath)
	if filepath.Base(stateDir) == ".tillr" {
		return settings.EffectiveLoopDir(filepath.Dir(stateDir))
	}
	return filepath.Join(stateDir, "loop")
}

// readLanes answers every lane, ordered by id.
func readLanes(r *store.Reader) ([]storeLane, error) {
	return readLanesIn(r, "")
}

func readLanesIn(r *store.Reader, loopDir string) ([]storeLane, error) {
	return readLanesWith(r, deadRunsReader(r, loopDir))
}

func readLanesWith(r *store.Reader, deadRuns func() (map[string]bool, error)) ([]storeLane, error) {
	// Introspect rather than migrate: a read-only store that predates lanes.lifecycle
	// reads every lane as active. Retired rows are kept for history and count nowhere.
	hasLifecycle, err := lanestate.LifecycleColumn(r)
	if err != nil {
		return nil, err
	}
	laneQuery := func(retention string) string {
		return `SELECT lane_id, state, ` + retention + `, COALESCE(run_id, ''), leased_until FROM lanes WHERE ` + lanestate.LifecycleExpr(hasLifecycle) + ` <> 'retired' ORDER BY lane_id`
	}
	rows, err := r.Query(laneQuery("COALESCE(retention_state, '')"))
	if err != nil && isMissingColumn(err) {
		// A read-only store that predates lanes.retention_state reads no examining lanes.
		rows, err = r.Query(laneQuery("''"))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeLane
	for rows.Next() {
		var l storeLane
		var leased sql.NullInt64
		if err := rows.Scan(&l.LaneID, &l.State, &l.RetentionState, &l.RunID, &leased); err != nil {
			return nil, err
		}
		if leased.Valid {
			ms := leased.Int64
			l.LeasedUntilMS = &ms
		}
		out = append(out, l)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	hasLeased := false
	for i := range out {
		if out[i].State != laneStateLeased {
			continue
		}
		hasLeased = true
		if out[i].RunID == "" {
			continue
		}
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ?`, resumeKind, out[i].RunID).Scan(&out[i].ResumedSeq); err != nil && !isMissingTable(err) {
			return nil, err
		}
	}
	exists, err := hasTable(r, "read_only_runs")
	if err != nil {
		return nil, err
	}
	if exists {
		members, err := r.Query(`SELECT lane_id,run_id FROM read_only_runs WHERE settled=0 ORDER BY run_id`)
		if err != nil {
			return nil, err
		}
		defer members.Close()
		for members.Next() {
			var lane, id string
			if err = members.Scan(&lane, &id); err != nil {
				return nil, err
			}
			for i := range out {
				if out[i].LaneID == lane && out[i].State == laneStateLeased {
					out[i].ActiveNodes = append(out[i].ActiveNodes, id)
				}
			}
		}
		if err = members.Err(); err != nil {
			return nil, err
		}
	}
	if hasLeased {
		dead, err := deadRuns()
		if err != nil && !isMissingTable(err) {
			return nil, err
		}
		for i := range out {
			if out[i].State != laneStateLeased {
				continue
			}
			hadActiveNodes := len(out[i].ActiveNodes) > 0
			if hadActiveNodes {
				kept := out[i].ActiveNodes[:0]
				for _, id := range out[i].ActiveNodes {
					if !dead[id] {
						kept = append(kept, id)
					}
				}
				if len(kept) == 0 {
					out[i].ActiveNodes = nil
				} else {
					out[i].ActiveNodes = kept
				}
			}
			if (dead[out[i].RunID] || hadActiveNodes) && len(out[i].ActiveNodes) == 0 {
				if dead[out[i].RunID] {
					out[i].DeadRunID = out[i].RunID
					out[i].DeadResumedSeq = out[i].ResumedSeq
				}
				out[i].State = "idle"
				out[i].RunID = ""
				out[i].LeasedUntilMS = nil
				out[i].ResumedSeq = 0
				out[i].ActiveNodes = nil
			}
		}
	}
	return out, nil
}

// isLiveRunState reports whether a runs.state value represents an active
// (non-terminal) run under either the canonical DeclaredRunMachine vocabulary
// (staged, running, stopping) or the legacy vocabulary (running).
func isLiveRunState(state string) bool {
	return state == "staged" || state == "running" || state == "stopping"
}

const runsSelectColumns = `run_id, COALESCE(item_id, ''), lane_id, backend, COALESCE(seat, ''), COALESCE(workflow, ''), COALESCE(node, ''), state, COALESCE(end_cause, ''), exit_code, started_at, finished_at, usage_tokens, usage_cost_usd, event_seq, runner_pid, COALESCE(runner_start, '')`

// queryRuns runs a `runs` SELECT and projects any absent schema-migration columns
// (seat, workflow, node, end_cause, usage_tokens, usage_cost_usd, runner_pid, runner_start) as empty/NULL so read-only opens
// against pre-change stores succeed without migrating.
func queryRuns(r *store.Reader, query string, args ...any) (*sql.Rows, error) {
	rows, err := r.Query(query, args...)
	for isMissingColumn(err) {
		switch {
		case strings.Contains(err.Error(), "no such column: seat"):
			query = strings.Replace(query, "COALESCE(seat, '')", "''", 1)
		case strings.Contains(err.Error(), "no such column: workflow"):
			query = strings.Replace(query, "COALESCE(workflow, '')", "''", 1)
		case strings.Contains(err.Error(), "no such column: node"):
			query = strings.Replace(query, "COALESCE(node, '')", "''", 1)
		case strings.Contains(err.Error(), "no such column: end_cause"):
			query = strings.Replace(query, "COALESCE(end_cause, '')", "''", 1)
		case strings.Contains(err.Error(), "no such column: usage_tokens"):
			query = strings.Replace(query, "usage_tokens", "NULL", 1)
		case strings.Contains(err.Error(), "no such column: usage_cost_usd"):
			query = strings.Replace(query, "usage_cost_usd", "NULL", 1)
		case strings.Contains(err.Error(), "no such column: runner_pid"):
			query = strings.Replace(query, "runner_pid", "NULL", 1)
		case strings.Contains(err.Error(), "no such column: runner_start"):
			query = strings.Replace(query, "COALESCE(runner_start, '')", "''", 1)
		default:
			return nil, err
		}
		rows, err = r.Query(query, args...)
	}
	return rows, err
}

// readRuns answers every run, ordered by start so a caller's list reads as a history.
func readRuns(r *store.Reader) ([]storeRun, error) {
	rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs ORDER BY started_at, run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// readLiveRuns reads only non-terminal runs using the literal partial-index predicate
// matching runs_live.
func readLiveRuns(r *store.Reader) ([]storeRun, error) {
	rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs WHERE state IN ('staged', 'running', 'stopping') ORDER BY started_at, run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// readRecentRuns reads the newest limit runs in ascending started_at order.
func readRecentRuns(r *store.Reader, limit int) ([]storeRun, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs ORDER BY started_at DESC, run_id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Reverse to ascending order matching readRuns tail slice.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// readGlobalSpendSummary aggregates total_cost_usd, cost_unreported_runs, and
// unreported_runs across all runs without loading every terminal run into Go.
func readGlobalSpendSummary(r *store.Reader) (totalCost float64, costSeen bool, unreported int, costUnreported int, err error) {
	var costCount int
	err = r.QueryRow(`SELECT COALESCE(SUM(usage_cost_usd), 0), COUNT(usage_cost_usd) FROM runs`).Scan(&totalCost, &costCount)
	if err != nil {
		if isMissingColumn(err) {
			// Legacy store without usage_cost_usd: count all runs as unreported unless not-applicable.
			if err2 := r.QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&costUnreported); err2 != nil {
				return 0, false, 0, 0, err2
			}
			return 0, false, costUnreported, costUnreported, nil
		}
		return 0, false, 0, 0, err
	}
	costSeen = costCount > 0

	rows, err := r.Query(`SELECT run_id, usage_tokens, event_seq FROM runs WHERE usage_cost_usd IS NULL`)
	if isMissingColumn(err) {
		rows, err = r.Query(`SELECT run_id, NULL, event_seq FROM runs WHERE usage_cost_usd IS NULL`)
	}
	if err != nil {
		return 0, false, 0, 0, err
	}
	defer rows.Close()
	var nilCostRuns []storeRun
	for rows.Next() {
		var run storeRun
		var tok sql.NullInt64
		if err := rows.Scan(&run.RunID, &tok, &run.EventSeq); err != nil {
			return 0, false, 0, 0, err
		}
		if tok.Valid {
			v := tok.Int64
			run.UsageTokens = &v
		}
		nilCostRuns = append(nilCostRuns, run)
	}
	if err := rows.Err(); err != nil {
		return 0, false, 0, 0, err
	}
	notApplicable, err := readSpendNotApplicableFor(r, nilCostRuns)
	if err != nil {
		return 0, false, 0, 0, err
	}
	for _, run := range nilCostRuns {
		if notApplicable[run.RunID] {
			continue
		}
		costUnreported++
		if run.UsageTokens == nil {
			unreported++
		}
	}
	return totalCost, costSeen, unreported, costUnreported, nil
}

func readItemRunsPage(r *store.Reader, itemID string, q archiveQuery) ([]storeRun, string, error) {
	args := []any{itemID}
	where := "item_id = ?"
	if q.before != nil {
		where += " AND event_seq < ?"
		args = append(args, *q.before)
	}
	args = append(args, q.limit+1)
	rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs WHERE `+where+` ORDER BY event_seq DESC, run_id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []storeRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	more := len(out) > q.limit
	if more {
		out = out[:q.limit]
	}
	cursor := ""
	if more {
		cursor = archiveCursor(out[len(out)-1].EventSeq, true)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, cursor, nil
}

func readRunsForItems(r *store.Reader, itemIDs []string) ([]storeRun, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	var out []storeRun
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
		rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs WHERE item_id IN (`+placeholders+`) ORDER BY started_at, run_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, run)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAtMS != out[j].StartedAtMS {
			return out[i].StartedAtMS < out[j].StartedAtMS
		}
		return out[i].RunID < out[j].RunID
	})
	return out, nil
}

func readRunsByIDs(r *store.Reader, runIDs []string) (map[string]storeRun, error) {
	out := map[string]storeRun{}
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
		rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs WHERE run_id IN (`+placeholders+`)`, args...)
		if isMissingTable(err) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			run, err := scanRun(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[run.RunID] = run
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// `runs` row is written by the terminal write, so a run that is going has none — and the one
// moment a reader wants a run's transcript is while it is working. The projection is the
// snapshot's own (`liveRuns`), so the two answers agree rather than being two readings of a
// lease.
func readRunOrLive(r *store.Reader, runID string) (storeRun, bool, error) {
	return readRunOrLiveIn(r, runID, "")
}

func readRunOrLiveIn(r *store.Reader, runID, loopDir string) (storeRun, bool, error) {
	run, found, err := readRun(r, runID)
	if err != nil || found {
		return run, found, err
	}
	child, childFound, childErr := readChildRun(r, runID)
	if childErr != nil || childFound {
		return child, childFound, childErr
	}
	lanes, err := readLanesIn(r, loopDir)
	if err != nil {
		return storeRun{}, false, nil
	}
	allocations, err := readAllocationsFor(r, []string{runID})
	if err != nil {
		return storeRun{}, false, nil
	}
	for _, live := range liveRuns(lanes, nil, allocations) {
		if live.RunID == runID {
			return live, true, nil
		}
	}
	return storeRun{}, false, nil
}

// readRun answers one run, and whether the store carries it.
func readRun(r *store.Reader, runID string) (storeRun, bool, error) {
	rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs WHERE run_id = ?`, runID)
	if err != nil {
		return storeRun{}, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return storeRun{}, false, rows.Err()
	}
	run, err := scanRun(rows)
	if err != nil {
		return storeRun{}, false, err
	}
	return run, true, nil
}

// readItemRuns answers the runs dispatched for one item.
func readItemRuns(r *store.Reader, itemID string) ([]storeRun, error) {
	rows, err := queryRuns(r, `SELECT `+runsSelectColumns+` FROM runs WHERE item_id = ? ORDER BY started_at, run_id`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// rowScanner is what both *sql.Rows and *sql.Row offer the one run scan.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanRun(sc rowScanner) (storeRun, error) {
	var run storeRun
	var exitCode, tokens, runnerPID sql.NullInt64
	var cost sql.NullFloat64
	if err := sc.Scan(&run.RunID, &run.ItemID, &run.LaneID, &run.Backend, &run.Seat, &run.Workflow, &run.Node, &run.State, &run.EndCause, &exitCode,
		&run.StartedAtMS, &run.FinishedAtMS, &tokens, &cost, &run.EventSeq, &runnerPID, &run.RunnerStart); err != nil {
		return storeRun{}, err
	}
	if exitCode.Valid {
		code := int(exitCode.Int64)
		run.ExitCode = &code
	}
	if tokens.Valid {
		n := tokens.Int64
		run.UsageTokens = &n
	}
	if cost.Valid {
		usd := cost.Float64
		run.CostUSD = &usd
	}
	if runnerPID.Valid && runnerPID.Int64 > 0 {
		pid := int(runnerPID.Int64)
		run.RunnerPID = &pid
	}
	return run, nil
}

// readItemCandidates answers the candidates enqueued for one item, newest last.
func readItemCandidates(r *store.Reader, itemID string) ([]storeCandidate, error) {
	rows, err := r.Query(`SELECT candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at
		FROM candidates WHERE item_id = ? ORDER BY enqueued_at, candidate_id`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeCandidate
	for rows.Next() {
		var c storeCandidate
		if err := rows.Scan(&c.CandidateID, &c.ItemID, &c.BaseRef, &c.BaseSHA, &c.HeadSHA,
			&c.TreeSHA, &c.State, &c.EnqueuedMS); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// readAttempts answers the landing attempts for one candidate.
func readAttempts(r *store.Reader, candidateID string) ([]storeAttempt, error) {
	rows, err := r.Query(`SELECT attempt_id, candidate_id, verdict_id, result, COALESCE(reason, ''),
		trunk_before, trunk_after FROM landing_attempts WHERE candidate_id = ? ORDER BY event_seq, attempt_id`, candidateID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeAttempt
	for rows.Next() {
		var a storeAttempt
		if err := rows.Scan(&a.AttemptID, &a.CandidateID, &a.VerdictID, &a.Result, &a.Reason,
			&a.TrunkBefore, &a.TrunkAfter); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// readCandidates answers every candidate in the store, ordered by enqueue time.
func readCandidates(r *store.Reader) ([]storeCandidate, error) {
	rows, err := r.Query(`SELECT candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at
		FROM candidates ORDER BY enqueued_at, candidate_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeCandidate
	for rows.Next() {
		var c storeCandidate
		if err := rows.Scan(&c.CandidateID, &c.ItemID, &c.BaseRef, &c.BaseSHA, &c.HeadSHA,
			&c.TreeSHA, &c.State, &c.EnqueuedMS); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func readCandidatesForItems(r *store.Reader, itemIDs []string) ([]storeCandidate, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	var out []storeCandidate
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
		rows, err := r.Query(`SELECT candidate_id, item_id, base_ref, base_sha, head_sha, tree_sha, state, enqueued_at
			FROM candidates WHERE item_id IN (`+placeholders+`) ORDER BY enqueued_at, candidate_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c storeCandidate
			if err := rows.Scan(&c.CandidateID, &c.ItemID, &c.BaseRef, &c.BaseSHA, &c.HeadSHA,
				&c.TreeSHA, &c.State, &c.EnqueuedMS); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
func readAllAttempts(r *store.Reader) ([]storeAttempt, error) {
	rows, err := r.Query(`SELECT attempt_id, candidate_id, verdict_id, result, COALESCE(reason, ''),
		trunk_before, trunk_after FROM landing_attempts ORDER BY event_seq, attempt_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeAttempt
	for rows.Next() {
		var a storeAttempt
		if err := rows.Scan(&a.AttemptID, &a.CandidateID, &a.VerdictID, &a.Result, &a.Reason,
			&a.TrunkBefore, &a.TrunkAfter); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func readAttemptsForCandidates(r *store.Reader, candidateIDs []string) ([]storeAttempt, error) {
	if len(candidateIDs) == 0 {
		return nil, nil
	}
	var out []storeAttempt
	const chunk = 400
	for start := 0; start < len(candidateIDs); start += chunk {
		end := start + chunk
		if end > len(candidateIDs) {
			end = len(candidateIDs)
		}
		batch := candidateIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT attempt_id, candidate_id, verdict_id, result, COALESCE(reason, ''),
			trunk_before, trunk_after FROM landing_attempts WHERE candidate_id IN (`+placeholders+`) ORDER BY event_seq, attempt_id`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a storeAttempt
			if err := rows.Scan(&a.AttemptID, &a.CandidateID, &a.VerdictID, &a.Result, &a.Reason,
				&a.TrunkBefore, &a.TrunkAfter); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, a)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
func readAttemptResultCounts(r *store.Reader) (map[string]int, error) {
	out := map[string]int{}
	rows, err := r.Query(`SELECT result, COUNT(*) FROM landing_attempts GROUP BY result`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var res string
		var n int
		if err := rows.Scan(&res, &n); err != nil {
			return nil, err
		}
		out[res] = n
	}
	return out, rows.Err()
}

func readDispatchActionCounts(r *store.Reader) (map[string]int, error) {
	out := map[string]int{}
	rows, err := r.Query(`SELECT action, COUNT(*) FROM dispatches GROUP BY action`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var action string
		var n int
		if err := rows.Scan(&action, &n); err != nil {
			return nil, err
		}
		out[action] = n
	}
	return out, rows.Err()
}

func readLastDispatch(r *store.Reader) (*storeDispatch, error) {
	rows, err := r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
		action, reason, dispatched_at, COALESCE(pass_id, '') FROM dispatches ORDER BY dispatched_at DESC, rowid DESC LIMIT 1`)
	legacy := isMissingColumn(err)
	if legacy {
		rows, err = r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
		 action, reason, dispatched_at FROM dispatches ORDER BY dispatched_at DESC, decision_id DESC LIMIT 1`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var d storeDispatch
	columns := []any{&d.DecisionID, &d.ItemID, &d.LaneID, &d.RunID, &d.Action, &d.Reason, &d.DispatchedMS}
	if !legacy {
		columns = append(columns, &d.PassID)
	}
	if err := rows.Scan(columns...); err != nil {
		return nil, err
	}
	return &d, rows.Err()
}

func readDispatchesForItems(r *store.Reader, itemIDs []string) ([]storeDispatch, error) {
	if len(itemIDs) == 0 {
		return nil, nil
	}
	var out []storeDispatch
	const chunk = 200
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
		rows, err := r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
			action, reason, dispatched_at, COALESCE(pass_id, '') FROM dispatches WHERE item_id IN (`+placeholders+`) ORDER BY dispatched_at, rowid`, args...)
		legacy := isMissingColumn(err)
		if legacy {
			rows, err = r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
			 action, reason, dispatched_at FROM dispatches WHERE item_id IN (`+placeholders+`) ORDER BY dispatched_at, decision_id`, args...)
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var d storeDispatch
			columns := []any{&d.DecisionID, &d.ItemID, &d.LaneID, &d.RunID, &d.Action, &d.Reason, &d.DispatchedMS}
			if !legacy {
				columns = append(columns, &d.PassID)
			}
			if err := rows.Scan(columns...); err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, d)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DispatchedMS != out[j].DispatchedMS {
			return out[i].DispatchedMS < out[j].DispatchedMS
		}
		return out[i].DecisionID < out[j].DecisionID
	})
	return out, nil
}

func readAllDispatches(r *store.Reader) ([]storeDispatch, error) {
	rows, err := r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
		action, reason, dispatched_at, COALESCE(pass_id, '') FROM dispatches ORDER BY dispatched_at, rowid`)
	legacy := isMissingColumn(err)
	if legacy {
		rows, err = r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
		 action, reason, dispatched_at FROM dispatches ORDER BY dispatched_at, decision_id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeDispatch
	for rows.Next() {
		var d storeDispatch
		columns := []any{&d.DecisionID, &d.ItemID, &d.LaneID, &d.RunID, &d.Action, &d.Reason, &d.DispatchedMS}
		if !legacy {
			columns = append(columns, &d.PassID)
		}
		if err := rows.Scan(columns...); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// storeTick is one row of drain_passes: the gate's own wall time for one tick, with the
// phases it was measured beside and the budget it was measured against.
type storeTick struct {
	TickID       string
	StartedAtMS  int64
	StageMS      int64
	DispatchMS   int64
	GateMS       int64
	LandMS       int64
	GateBudgetMS int64
	OverBudget   bool
}

// readDrainTicks answers every tick the loop measured, oldest first. A store written by a
// drain that had no tick table answers no rows rather than failing the board: the trend is a
// measurement the board shows, not the board's subject.
func readDrainTicks(r *store.Reader) ([]storeTick, error) {
	rows, err := r.Query(`SELECT tick_id, started_at, stage_ms, dispatch_ms, gate_ms, land_ms,
		gate_budget_ms, gate_over_budget FROM drain_passes WHERE COALESCE(gate_count, 1) > 0 ORDER BY started_at, tick_id`)
	if isMissingColumn(err) {
		rows, err = r.Query(`SELECT tick_id, started_at, stage_ms, dispatch_ms, gate_ms, land_ms,
		 gate_budget_ms, gate_over_budget FROM drain_passes ORDER BY started_at, tick_id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeTick
	for rows.Next() {
		var t storeTick
		var over int
		if err := rows.Scan(&t.TickID, &t.StartedAtMS, &t.StageMS, &t.DispatchMS, &t.GateMS,
			&t.LandMS, &t.GateBudgetMS, &over); err != nil {
			return nil, err
		}
		t.OverBudget = over != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

// readRecentDrainTicks answers the last limit ticks the loop measured, oldest first.
func readRecentDrainTicks(r *store.Reader, limit int) ([]storeTick, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.Query(`SELECT tick_id, started_at, stage_ms, dispatch_ms, gate_ms, land_ms,
		gate_budget_ms, gate_over_budget FROM drain_passes WHERE COALESCE(gate_count, 1) > 0 ORDER BY started_at DESC, tick_id DESC LIMIT ?`, limit)
	if isMissingColumn(err) {
		rows, err = r.Query(`SELECT tick_id, started_at, stage_ms, dispatch_ms, gate_ms, land_ms,
		 gate_budget_ms, gate_over_budget FROM drain_passes ORDER BY started_at DESC, tick_id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeTick
	for rows.Next() {
		var t storeTick
		var over int
		if err := rows.Scan(&t.TickID, &t.StartedAtMS, &t.StageMS, &t.DispatchMS, &t.GateMS,
			&t.LandMS, &t.GateBudgetMS, &over); err != nil {
			return nil, err
		}
		t.OverBudget = over != 0
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// readItemDispatches answers the loop's decisions about one item, oldest first.
func readItemDispatches(r *store.Reader, itemID string) ([]storeDispatch, error) {
	rows, err := r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
		action, reason, dispatched_at, COALESCE(pass_id, '') FROM dispatches WHERE item_id = ? ORDER BY dispatched_at, rowid`, itemID)
	legacy := isMissingColumn(err)
	if legacy {
		rows, err = r.Query(`SELECT decision_id, item_id, COALESCE(lane_id, ''), COALESCE(run_id, ''),
		 action, reason, dispatched_at FROM dispatches WHERE item_id = ? ORDER BY dispatched_at, decision_id`, itemID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeDispatch
	for rows.Next() {
		var d storeDispatch
		columns := []any{&d.DecisionID, &d.ItemID, &d.LaneID, &d.RunID, &d.Action, &d.Reason, &d.DispatchedMS}
		if !legacy {
			columns = append(columns, &d.PassID)
		}
		if err := rows.Scan(columns...); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// countTicks answers how many ticks the loop recorded a decision in. A tick writes one
// decision row per item it considered, so the row count is not the tick count: on the live
// store on 2026-11-14 the two differed by two orders of magnitude, 1548 rows across 27
// ticks, and the header bar drew "1548 ticks". Every row a tick writes carries that tick's
// clock, so the distinct `dispatched_at` values are the ticks.
func countTicks(r *store.Reader) (int, error) {
	var n int
	err := r.QueryRow(`SELECT
	 (SELECT COUNT(*) FROM drain_passes WHERE ended_at IS NOT NULL) +
	 (SELECT COUNT(DISTINCT COALESCE(pass_id, dispatched_at)) FROM dispatches
	  WHERE pass_id IS NULL OR pass_id NOT IN (SELECT tick_id FROM drain_passes WHERE ended_at IS NOT NULL))`).Scan(&n)
	if isMissingColumn(err) || isMissingTable(err) {
		err = r.QueryRow(`SELECT COUNT(DISTINCT dispatched_at) FROM dispatches`).Scan(&n)
	}
	return n, err
}

// countDispatches answers how many decisions the loop recorded, per action.
func countDispatches(r *store.Reader) (map[string]int, error) {
	rows, err := r.Query(`SELECT action, COUNT(*) FROM dispatches GROUP BY action`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var action string
		var n int
		if err := rows.Scan(&action, &n); err != nil {
			return nil, err
		}
		out[action] = n
	}
	return out, rows.Err()
}

// countAttempts answers how many landing attempts ended each way.
func countAttempts(r *store.Reader) (map[string]int, error) {
	rows, err := r.Query(`SELECT result, COUNT(*) FROM landing_attempts GROUP BY result`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var result string
		var n int
		if err := rows.Scan(&result, &n); err != nil {
			return nil, err
		}
		out[result] = n
	}
	return out, rows.Err()
}

// itemProjection is the closed seven-state reading of one item (design §3.1): what the
// operator sees, the raw machinery strings it was read from, and, for a blocked item,
// what it is waiting on.
type itemProjection struct {
	State      string   `json:"state"`
	RawState   string   `json:"raw_state"`
	Underlying string   `json:"underlying,omitempty"`
	WaitingOn  []string `json:"waiting_on,omitempty"`
	// Hold is the loop's own reason for holding the item, when its latest decision is a
	// question hold (`question-open`, `questions-unknown`, `design-doc-missing`). The
	// seven-state projection stays closed: the state is blocked, and the reason is this
	// field, so a rail row can read `question-open` without inventing an eighth state.
	Hold string `json:"hold,omitempty"`
}

// ProjectItemState maps one item row to the seven human states. It is the only place
// the store's raw machinery strings are read as a state, so a view cannot invent an
// eighth one: `in-progress` reads as Working only while a run is live, and a candidate
// the queue holds reads as InQueue whatever the row says.
//
// hold is the loop's latest question-hold reason for the item, or empty when its latest
// decision was not a question hold. It is a reason rather than a state: the item is
// blocked by it, and the state remains one of the seven.
func ProjectItemState(item storeItem, enqueued *storeCandidate, active *storeRun, waitingOn []string, hold string) itemProjection {
	return ProjectItemStateFromPartition("", item, enqueued, active, waitingOn, hold)
}

// ProjectItemStateFromPartition maps one item row to the seven human states using the
// shared snapshot partition bucket when non-empty.
func ProjectItemStateFromPartition(bucket string, item storeItem, enqueued *storeCandidate, active *storeRun, waitingOn []string, hold string) itemProjection {
	if bucket != "" {
		p := itemProjection{State: "not_started", RawState: item.State}
		switch bucket {
		case shadowpartition.BucketInvalid:
			if item.State == "landed" {
				p.State = "landed"
			} else {
				p.State = "blocked"
			}
			p.Hold = shadowpartition.BucketInvalid
			p.Underlying = "invalid cross-table state tuple"
			return p
		case shadowpartition.BucketTerminal:
			if active != nil && isLiveRunState(active.State) {
				p.State = "working"
				return p
			}
			switch item.State {
			case itemmeta.StateLanded:
				p.State = "landed"
			case itemmeta.StateResolvedElsewhere:
				p.State = "resolved_elsewhere"
			case itemmeta.StateClosed:
				p.State = "closed"
			default:
				p.State = "finished"
			}
			return p
		case shadowpartition.BucketActive:
			if active != nil && isLiveRunState(active.State) {
				p.State = "working"
				return p
			}
			// A dead prior-domain run row can still look active in the raw SQL
			// partition until the drain reaps it; do not project "working" when
			// no live run remains after dead-run reconciliation.
			if item.Finished {
				p.State = "finished"
			} else if len(waitingOn) > 0 {
				p.State = "blocked"
				p.Underlying = "waiting on " + strings.Join(waitingOn, ", ")
				p.WaitingOn = waitingOn
			} else if item.State == "blocked" {
				p.State = "blocked"
			} else {
				p.State = "in_queue"
			}
			return p
		case shadowpartition.BucketSettling:
			if active != nil && isLiveRunState(active.State) {
				p.State = "working"
			} else {
				p.State = "in_queue"
			}
			return p
		case shadowpartition.BucketHeld:
			p.State = "blocked"
			p.Underlying = "waiter not recorded"
			p.WaitingOn = waitingOn
			if item.Waiter != "" {
				p.Underlying = item.Waiter + ": " + item.WaitingReason
				p.WaitingOn = []string{item.Waiter}
			}
			if hold != "" && (item.State != "blocked" || item.Waiter == "") {
				p.Hold = hold
				p.Underlying = hold
			}
			return p
		case shadowpartition.BucketReady:
			if active != nil && isLiveRunState(active.State) {
				p.State = "working"
			} else if item.Finished {
				p.State = "finished"
			} else if len(waitingOn) > 0 {
				p.State = "blocked"
				p.Underlying = "waiting on " + strings.Join(waitingOn, ", ")
				p.WaitingOn = waitingOn
			} else {
				p.State = "in_queue"
			}
		case shadowpartition.BucketNotReady:
			if item.Finished {
				p.State = "finished"
			} else if len(waitingOn) > 0 {
				p.State = "blocked"
				p.Underlying = "waiting on " + strings.Join(waitingOn, ", ")
				p.WaitingOn = waitingOn
			}
		}
		if hold != "" && (item.State != "blocked" || item.Waiter == "") && !isFinishedProjected(p.State) {
			p.State = "blocked"
			p.Hold = hold
			p.Underlying = hold
		}
		return p
	}
	p := itemProjection{State: "not_started", RawState: item.State}
	switch item.State {
	case itemmeta.StateLanded:
		p.State = "landed"
	case itemmeta.StateResolvedElsewhere:
		p.State = "resolved_elsewhere"
	case itemmeta.StateClosed:
		p.State = "closed"
	case "completed":
		// The legacy spelling stays readable: it is Landed only when a landing attempt
		// says so, because the state name alone is not evidence anything landed.
		if enqueued != nil {
			p.State = "landed"
		}
	case itemmeta.StateBlocked:
		p.State = "blocked"
		p.Underlying = "waiter not recorded"
		p.WaitingOn = waitingOn
		if item.Waiter != "" {
			p.Underlying = item.Waiter + ": " + item.WaitingReason
			p.WaitingOn = []string{item.Waiter}
		}
	case itemmeta.StateInQueue:
		p.State = "in_queue"
	case "in-progress":
		// The store's `in-progress` is a retired spelling: it is evidence the item was
		// dispatched, never a claim that anything is running now. It reads as queued, which
		// is where the migration takes the row; the lease below is what decides Working, so
		// a stopped item can no longer read as "8 working" over zero live lanes.
		p.State = "in_queue"
	default:
		if item.Finished {
			p.State = "finished"
		}
	}
	if enqueued != nil && p.State != "finished" {
		p.State = "in_queue"
	}
	if active != nil && isLiveRunState(active.State) {
		p.State = "working"
	}
	if len(waitingOn) > 0 && !isFinishedProjected(p.State) {
		p.State = "blocked"
		if p.Underlying == "" {
			p.Underlying = "waiting on " + strings.Join(waitingOn, ", ")
		}
		if item.State != "blocked" || item.Waiter == "" {
			p.WaitingOn = waitingOn
		}
	}
	// A question hold is the loop's latest decision about the item, so it wins over the
	// store's own state: the store says in-queue, and the planner says the design still
	// asks something. A terminal item keeps its terminal state; a stale hold cannot reopen
	// work that has landed.
	if hold != "" && (item.State != "blocked" || item.Waiter == "") && !isFinishedProjected(p.State) {
		p.State = "blocked"
		p.Hold = hold
		p.Underlying = hold
	}
	return p
}

func isFinishedProjected(state string) bool {
	return state == "landed" || state == "resolved_elsewhere" || state == "closed" || state == "finished"
}

func waitingOnTargets(edges []storeEdge, states map[string]string) []string {
	var out []string
	for _, edge := range edges {
		if edge.Kind == edgeKindAfter && terminalItemStates[states[edge.BlockedBy]] {
			continue
		}
		out = append(out, edge.BlockedBy)
	}
	return out
}

func closedBlockersFor(it storeItem, edges []storeEdge, states map[string]string, findings ...map[string]bool) []string {
	var findingOf map[string]bool
	if len(findings) > 0 {
		findingOf = findings[0]
	}
	seen := map[string]bool{}
	var out []string
	for _, edge := range edges {
		if edge.Kind == edgeKindAfter {
			continue
		}
		if states[edge.BlockedBy] == "closed" && !findingOf[edge.BlockedBy] && !seen[edge.BlockedBy] {
			seen[edge.BlockedBy] = true
			out = append(out, edge.BlockedBy)
		}
	}
	if depID, ok := strings.CutPrefix(it.Waiter, "item:"); ok && states[depID] == "closed" && !findingOf[depID] && !seen[depID] {
		seen[depID] = true
		out = append(out, depID)
	}
	sort.Strings(out)
	return out
}

func projectClosedBlockers(p *itemProjection, closedBlockers []string) {
	if len(closedBlockers) == 0 || isFinishedProjected(p.State) {
		return
	}
	p.State = "blocked"
	noun := "item"
	if len(closedBlockers) > 1 {
		noun = "items"
	}
	if p.Underlying == "" || p.Underlying == "waiter not recorded" || strings.HasPrefix(p.Underlying, "waiting on ") {
		p.Underlying = fmt.Sprintf("blocked by closed %s (%s) without landing; owner/operator: remove the dependency or reopen the closed %s",
			noun, strings.Join(closedBlockers, ", "), noun)
	}
	if len(p.WaitingOn) == 0 {
		p.WaitingOn = closedBlockers
	}
}

// traceReader answers a run's recorded observations by asking `tillr-trace run <id>`,
// which parses that run's artifacts (its log, proc-exec.jsonl and gate records) on demand
// and prints one JSON document. Nothing is cached and nothing is written: the owner ruled on
// 2026-11-18 that the persistent trace index was derived data to remove until a measured
// performance problem asks for a cache. One parser serves the CLI and the observatory, so
// the claim verdicts the observatory shows are the ones `tillr-trace audit` prints.
type traceReader struct {
	bin     string
	store   string
	loopDir string
	state   string
	note    string
	// load runs the program for one run and answers its stdout; a test replaces it.
	load              func(runID string) ([]byte, error)
	loadSlow          func(runID string) ([]byte, error)
	loadSlowAggregate func(runs int, checkID string) ([]byte, error)
}

// newTraceReader resolves the program once. A missing program is an absence the caller
// reports rather than an error: the store alone answers some of every question.
func newTraceReader(bin, storePath, loopDir string) *traceReader {
	t := &traceReader{bin: bin, store: storePath, loopDir: loopDir}
	if bin == "" {
		t.state = "absent"
		t.note = "no tillr-trace program was named or found, so a run's own recorded streams are not read"
		return t
	}
	if _, err := exec.LookPath(bin); err != nil {
		t.state = "absent"
		t.note = fmt.Sprintf("the tillr-trace program %s is not there: %v", bin, err)
		return t
	}
	t.state = "present"
	t.load = t.exec
	t.loadSlow = t.execSlow
	t.loadSlowAggregate = t.execSlowAggregate
	return t
}

// available says whether a run's recorded streams can be read at all.
func (t *traceReader) available() bool     { return t.state == "present" && t.load != nil }
func (t *traceReader) availableSlow() bool { return t.state == "present" && t.loadSlow != nil }

func (t *traceReader) exec(runID string) ([]byte, error) {
	args := []string{"--store", t.store}
	if t.loopDir != "" {
		args = append(args, "--loop-dir", t.loopDir)
	}
	cmd := exec.Command(t.bin, append(args, "run", runID)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s run %s: %v: %s", t.bin, runID, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (t *traceReader) execSlow(runID string) ([]byte, error) {
	args := []string{"--store", t.store}
	if t.loopDir != "" {
		args = append(args, "--loop-dir", t.loopDir)
	}
	cmd := exec.Command(t.bin, append(args, "slow", runID, "--json")...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s slow %s --json: %v: %s", t.bin, runID, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (t *traceReader) execSlowAggregate(runs int, checkID string) ([]byte, error) {
	args := []string{"--store", t.store}
	if t.loopDir != "" {
		args = append(args, "--loop-dir", t.loopDir)
	}
	args = append(args, "slow", "--runs", strconv.Itoa(runs))
	if checkID != "" {
		args = append(args, "--check", checkID)
	}
	args = append(args, "--json")
	cmd := exec.Command(t.bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s slow --runs %d --json: %v: %s", t.bin, runs, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// slow delegates to `tillr-trace slow <runID> --json` and returns the raw JSON payload.
func (t *traceReader) slow(runID string) (json.RawMessage, error) {
	if !t.availableSlow() {
		return nil, fmt.Errorf("%s", t.note)
	}
	raw, err := t.loadSlow(runID)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if !json.Valid(trimmed) {
		return nil, fmt.Errorf("%s slow %s --json returned invalid JSON", t.bin, runID)
	}
	return json.RawMessage(trimmed), nil
}

// slowAggregate delegates to `tillr-trace slow --runs N [--check CHECK_ID] --json`.
func (t *traceReader) slowAggregate(runs int, checkID string) (json.RawMessage, error) {
	if t.state != "present" || t.loadSlowAggregate == nil {
		return nil, fmt.Errorf("%s", t.note)
	}
	raw, err := t.loadSlowAggregate(runs, checkID)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if !json.Valid(trimmed) {
		return nil, fmt.Errorf("%s slow --runs %d --json returned invalid JSON", t.bin, runs)
	}
	return json.RawMessage(trimmed), nil
}

// runTrace is one run as tillr-trace read it from the run's artifacts. Found is false for a
// run whose id neither the store nor a run directory knows.
type runTrace struct {
	Found  bool
	Row    runIndex
	Events []obsEvent
	Claims []claimCheck
	// ShimRefusals and ShimBypasses are the run's shim-refusals.jsonl lines as tillr-trace read them.
	ShimRefusals []shimRecord
	ShimBypasses []shimRecord
}

// shimRecord is one shim.refusal or shim.bypass line of a run, in the shape the Run Detail page shows.
type shimRecord struct {
	Kind   string   `json:"kind"`
	TS     float64  `json:"ts"`
	LaneID string   `json:"lane_id,omitempty"`
	Tool   string   `json:"tool"`
	Rule   string   `json:"rule"`
	Reason string   `json:"reason,omitempty"`
	Argv   []string `json:"argv,omitempty"`
	Target string   `json:"target,omitempty"`
}

// traceRunDocument is the contracted JSON document printed by `tillr-trace run <id>`.
type traceRunDocument struct {
	Run          *traceRunMeta     `json:"run"`
	Events       []traceObsEvent   `json:"events"`
	Claims       []traceClaimCheck `json:"claims"`
	ShimRefusals []shimRecord      `json:"shim_refusals"`
	ShimBypasses []shimRecord      `json:"shim_bypasses"`
}

type traceRunMeta struct {
	RunID     string  `json:"run_id"`
	LogPath   *string `json:"log_path"`
	LogState  string  `json:"log_state"`
	ProcPath  *string `json:"proc_path"`
	ProcState string  `json:"proc_state"`
	GitPath   *string `json:"git_path"`
	GitState  string  `json:"git_state"`
	BriefPath *string `json:"brief_path"`
	FencePath *string `json:"fence_path"`
	BaseSHA   *string `json:"base_sha"`
	Detail    string  `json:"detail"`
}

type traceObsEvent struct {
	ObsID      string          `json:"obs_id"`
	Kind       string          `json:"kind"`
	TSStart    string          `json:"ts_start"`
	TSEnd      *string         `json:"ts_end"`
	DurationMS *int64          `json:"duration_ms"`
	Seam       string          `json:"seam"`
	SpanID     string          `json:"span_id"`
	Summary    string          `json:"summary"`
	Payload    json.RawMessage `json:"payload"`
}

type traceClaimCheck struct {
	ClaimID           string  `json:"claim_id"`
	ClaimKind         string  `json:"claim_kind"`
	ClaimText         string  `json:"claim_text"`
	ObservedStatus    string  `json:"observed_status"`
	DiscrepancyReason *string `json:"discrepancy_reason"`
	ObservedAt        string  `json:"observed_at"`
}

// run reads one run's artifacts. Each call parses them again, so a handler reads once and
// passes the answer on; a large run (268,000 subprocess rows) takes about ten seconds.
func (t *traceReader) run(runID string) (runTrace, error) {
	if !t.available() {
		return runTrace{}, nil
	}
	raw, err := t.load(runID)
	if err != nil {
		return runTrace{}, err
	}
	var doc traceRunDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return runTrace{}, fmt.Errorf("%s run %s answered a document that is not the run shape: %v", t.bin, runID, err)
	}
	if doc.Run == nil {
		return runTrace{}, nil
	}
	nonEmpty := func(v *string) *string {
		if v == nil || *v == "" {
			return nil
		}
		return v
	}
	r := doc.Run
	out := runTrace{Found: true, Row: runIndex{RunID: runID, LogPath: nonEmpty(r.LogPath), LogState: r.LogState,
		ProcPath: nonEmpty(r.ProcPath), ProcState: r.ProcState, GitPath: nonEmpty(r.GitPath), GitState: r.GitState,
		BriefPath: nonEmpty(r.BriefPath), FencePath: nonEmpty(r.FencePath), BaseSHA: nonEmpty(r.BaseSHA), Detail: r.Detail}}
	for _, e := range doc.Events {
		out.Events = append(out.Events, obsEvent{ObsID: e.ObsID, Kind: e.Kind, TSStart: e.TSStart, TSEnd: e.TSEnd,
			DurationMS: e.DurationMS, Seam: e.Seam, SpanID: e.SpanID, Summary: e.Summary, Payload: string(e.Payload)})
	}
	out.ShimRefusals, out.ShimBypasses = doc.ShimRefusals, doc.ShimBypasses
	for _, c := range doc.Claims {
		reason := ""
		if c.DiscrepancyReason != nil {
			reason = *c.DiscrepancyReason
		}
		out.Claims = append(out.Claims, claimCheck{ClaimID: c.ClaimID, ClaimKind: c.ClaimKind, ClaimText: c.ClaimText,
			ObservedStatus: c.ObservedStatus, DiscrepancyReason: reason, ObservedAt: c.ObservedAt})
	}
	return out, nil
}

// runIndex is a run's row as tillr-trace reads it: which of the run's artifact streams
// exist, and at what paths. missing is the honest answer for a file no emitter wrote.
type runIndex struct {
	RunID     string
	LogPath   *string
	LogState  string
	ProcPath  *string
	ProcState string
	GitPath   *string
	GitState  string
	BriefPath *string
	FencePath *string
	BaseSHA   *string
	Detail    string
}

// obsEvent is one recorded observation of a run: a model turn, a tool call, a process
// execution or a gate record. Events are in the recorded order; an empty list means
// nothing was recorded and is not evidence that nothing ran.
type obsEvent struct {
	ObsID      string
	Kind       string
	TSStart    string
	TSEnd      *string
	DurationMS *int64
	Seam       string
	SpanID     string
	Summary    string
	Payload    string
}

// claimCheck is one of the four temporal verification predicates tillr-trace answers for
// a run.
type claimCheck struct {
	ClaimID           string
	ClaimKind         string
	ClaimText         string
	ObservedStatus    string
	DiscrepancyReason string
	ObservedAt        string
}

// allocation is the run.allocate event a lane claim appends: the run's start as recorded
// before any terminal record exists. It is the live half of the ledger — the `runs` table's
// own comment says the row is created by the terminal write, so a run that is still going
// has an event and no row (`tools/tillr-run/run/lease.go`, ClaimLease).
type allocation struct {
	RunID       string
	ItemID      string
	Backend     string
	Seat        string
	Workflow    string
	Node        string
	LaneID      string
	StartedAtMS int64
}

// allocateKind is `run.AllocateKind` from tools/tillr-run, spelled here because this module
// does not depend on that one: the reader wants one string, and a dependency for it would
// pull the lease machinery into the read-only face. tests/tillr-observatory-*.test.* pins
// the two spellings equal.
const allocateKind = "run.allocate"

// resumeKind is `run.ResumeKind` from tools/tillr-run, spelled here for the same reason as
// allocateKind: a continuation's claim of its lane, newer than the run's terminal row.
const resumeKind = "run.resume"

// readAllocations answers the last allocation per run id. A run is allocated once, so a
// second event for one run id would be a bug worth seeing rather than overwriting silently —
// the last one wins and the read is ordered so that "last" is the store's own sequence.
func readAllocations(r *store.Reader) (map[string]allocation, error) {
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, allocateKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]allocation{}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var body struct {
			RunID     string `json:"run_id"`
			ItemID    string `json:"item_id"`
			Backend   string `json:"backend"`
			Seat      string `json:"seat"`
			Workflow  string `json:"workflow"`
			Node      string `json:"node"`
			LaneID    string `json:"lane_id"`
			StartedAt string `json:"started_at"`
		}
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			// An unreadable allocation is not a reason to refuse the board: the run it
			// describes is simply not projected as live, and the lane row still shows the
			// lease. The alternative — answering no board at all — hides every other item
			// behind one bad row.
			continue
		}
		started, _ := time.Parse(time.RFC3339, body.StartedAt)
		out[body.RunID] = allocation{
			RunID:       body.RunID,
			ItemID:      body.ItemID,
			Backend:     body.Backend,
			Seat:        body.Seat,
			Workflow:    body.Workflow,
			Node:        body.Node,
			LaneID:      body.LaneID,
			StartedAtMS: started.UnixMilli(),
		}
	}
	return out, rows.Err()
}

func queuedItemIDs(items []storeItem) []string {
	var out []string
	for _, it := range items {
		if it.State == "in-queue" && it.ItemID != "" {
			out = append(out, it.ItemID)
		}
	}
	return out
}

func activeAllocationRunIDs(lanes []storeLane, runs []storeRun) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, l := range lanes {
		if l.RetentionState == laneRetentionExamining {
			add(l.RunID)
			continue
		}
		if l.State != laneStateLeased {
			continue
		}
		if len(l.ActiveNodes) > 0 {
			for _, id := range l.ActiveNodes {
				add(id)
			}
		} else {
			add(l.RunID)
		}
	}
	for _, r := range runs {
		if isLiveRunState(r.State) {
			add(r.RunID)
		}
	}
	return out
}

func readAllocationsFor(r *store.Reader, runIDs []string) (map[string]allocation, error) {
	out := map[string]allocation{}
	if len(runIDs) == 0 {
		return out, nil
	}
	// Query per run with literal kind = 'run.allocate' and = ? so SQLite always
	// chooses the partial expression index events_run_allocate_run.
	for _, id := range runIDs {
		if id == "" {
			continue
		}
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = 'run.allocate' AND json_valid(payload) AND json_extract(payload, '$.run_id') = ? ORDER BY seq`, id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var payload string
			if err := rows.Scan(&payload); err != nil {
				rows.Close()
				return nil, err
			}
			var body struct {
				RunID     string `json:"run_id"`
				ItemID    string `json:"item_id"`
				Backend   string `json:"backend"`
				Seat      string `json:"seat"`
				Workflow  string `json:"workflow"`
				Node      string `json:"node"`
				LaneID    string `json:"lane_id"`
				StartedAt string `json:"started_at"`
			}
			if err := json.Unmarshal([]byte(payload), &body); err != nil {
				continue
			}
			started, _ := time.Parse(time.RFC3339, body.StartedAt)
			out[body.RunID] = allocation{
				RunID:       body.RunID,
				ItemID:      body.ItemID,
				Backend:     body.Backend,
				Seat:        body.Seat,
				Workflow:    body.Workflow,
				Node:        body.Node,
				LaneID:      body.LaneID,
				StartedAtMS: started.UnixMilli(),
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// the verdict it belongs to. The nanosecond bounds are read as int64 and serialized as
// decimal strings by the payload; a JSON number above 2^53 would lose precision in the
// browser, and the whole point of the column is the exact instant.
type storeGateSpan struct {
	SpanID         string
	TraceID        string
	ParentSpanID   string
	VerdictID      string
	RunID          string
	TickID         string
	CheckID        string
	Kind           string
	Label          string
	Status         string
	StartUnixNano  int64
	EndUnixNano    int64
	WaitedMSJSON   string
	AttributesJSON string
}

// gateSpansTable reports whether the store carries the `gate_spans` table. A store created
// before the table existed answers no spans, which is a fact about the store rather than a
// failure to read it: the server is read-only and never migrates a store it is inspecting.
func gateSpansTable(r *store.Reader) (bool, error) {
	var name string
	err := r.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'gate_spans'`).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return name == "gate_spans", nil
}

// readGateSpans answers one run's executed gate spans, in the order the gate recorded
// them: the plan first, then the checks by their start.
func readGateSpans(r *store.Reader, runID string) ([]storeGateSpan, error) {
	exists, err := gateSpansTable(r)
	if err != nil || !exists {
		return nil, err
	}
	rows, err := r.Query(`SELECT span_id, trace_id, parent_span_id, verdict_id, run_id,
		tick_id, check_id, kind, label, status, start_unix_nano, end_unix_nano,
		waited_ms_json, attributes_json FROM gate_spans WHERE run_id = ?
		ORDER BY start_unix_nano, span_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storeGateSpan
	for rows.Next() {
		var span storeGateSpan
		if err := rows.Scan(&span.SpanID, &span.TraceID, &span.ParentSpanID, &span.VerdictID,
			&span.RunID, &span.TickID, &span.CheckID, &span.Kind, &span.Label, &span.Status,
			&span.StartUnixNano, &span.EndUnixNano, &span.WaitedMSJSON,
			&span.AttributesJSON); err != nil {
			return nil, err
		}
		out = append(out, span)
	}
	return out, rows.Err()
}

type liveProofSnapshot struct {
	OwedByItem   map[string][]owedProof
	FailedByItem map[string][]liveProofFlag
	QueueOwed    []queueOwedProofSummary
}

type currentLandingRow struct {
	LandingID  string
	TrunkAfter string
	EventSeq   int64
	SinceMS    int64
}

func criterionTextHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func readCheckEnvironment(root, checkID string) string {
	if root == "" || checkID == "" {
		return ""
	}
	for _, candidate := range []string{
		filepath.Join(root, "tools", "gate", "checks", checkID+".json"),
	} {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var doc struct {
			Environment string `json:"environment"`
		}
		if json.Unmarshal(data, &doc) == nil && doc.Environment != "" {
			return doc.Environment
		}
	}
	return ""
}

func readCurrentLandingForItem(r *store.Reader, itemID string) (*currentLandingRow, error) {
	var hasLandings, hasRewrites bool
	if err := r.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings'), EXISTS (SELECT 1 FROM sqlite_master WHERE type='table' AND name='trunk_rewrites')`,
	).Scan(&hasLandings, &hasRewrites); err != nil || !hasLandings {
		return nil, err
	}
	var hasSeq, hasKind bool
	colRows, err := r.Query(`SELECT name FROM pragma_table_info('landings')`)
	if err != nil {
		return nil, err
	}
	for colRows.Next() {
		var name string
		if err := colRows.Scan(&name); err != nil {
			colRows.Close()
			return nil, err
		}
		switch name {
		case "event_seq":
			hasSeq = true
		case "kind":
			hasKind = true
		}
	}
	if err := colRows.Err(); err != nil {
		colRows.Close()
		return nil, err
	}
	colRows.Close()

	finalFilter := ""
	if hasKind {
		finalFilter = ` AND COALESCE(l.kind, 'final') = 'final'`
	}
	commitMatch := `e.object_id = l.trunk_after`
	if hasRewrites {
		commitMatch = `e.object_id IN (
			WITH RECURSIVE aliases(sha) AS (
				SELECT l.trunk_after
				UNION SELECT w.new_sha FROM trunk_rewrites w JOIN aliases a ON w.old_sha = a.sha
			) SELECT sha FROM aliases
		)`
	}
	seqCol := "0"
	orderCol := "l.rowid DESC"
	if hasSeq {
		seqCol = "COALESCE(l.event_seq, 0)"
		orderCol = "l.event_seq DESC"
	}
	query := `SELECT l.landing_id, COALESCE(l.trunk_after, ''), ` + seqCol + `
		FROM landings l
		WHERE l.item_id = ? AND l.result = 'landed'` + finalFilter + `
		AND NOT EXISTS (
			SELECT 1 FROM events e WHERE ` + commitMatch + `
			AND e.kind = 'drain.revert' AND e.object_type = 'landing' AND e.object_id <> ''
			AND json_extract(e.payload, '$.result') = 'reverted'
			AND json_extract(e.payload, '$.landing') = +e.object_id
			AND json_extract(e.payload, '$.item_id') = +l.item_id AND l.item_id <> ''
			AND json_extract(e.payload, '$.run_id') = +l.run_id AND l.run_id <> ''
		)
		ORDER BY ` + orderCol + `, l.landing_id DESC LIMIT 1`
	var row currentLandingRow
	err = r.QueryRow(query, itemID).Scan(&row.LandingID, &row.TrunkAfter, &row.EventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.EventSeq > 0 {
		var ts int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(ts), 0) FROM events WHERE seq = ?`, row.EventSeq).Scan(&ts); err == nil && ts > 0 {
			row.SinceMS = ts
		}
	}
	return &row, nil
}

func readLiveProofSnapshot(r *store.Reader, root string, items []storeItem, edges map[string][]storeEdge) (liveProofSnapshot, error) {
	snap := liveProofSnapshot{
		OwedByItem:   map[string][]owedProof{},
		FailedByItem: map[string][]liveProofFlag{},
	}
	hasClaimClass, hasLiveCheck, err := itemCriteriaColumns(r)
	if err != nil || !hasClaimClass {
		return snap, err
	}
	liveSel := "''"
	if hasLiveCheck {
		liveSel = "COALESCE(live_check, '')"
	}
	rows, err := r.Query(`SELECT item_id, criterion_id, text, state, COALESCE(claim_class, ''), ` + liveSel + `
		FROM item_criteria WHERE claim_class = 'live-run' ORDER BY item_id, ` + itemmeta.CriterionOrderSQL("criterion_id"))
	if err != nil {
		if isMissingTable(err) {
			return snap, nil
		}
		return snap, err
	}
	criteriaByItem := map[string][]storeCriterion{}
	for rows.Next() {
		var c storeCriterion
		if err := rows.Scan(&c.ItemID, &c.CriterionID, &c.Text, &c.State, &c.ClaimClass, &c.LiveCheck); err != nil {
			rows.Close()
			return snap, err
		}
		criteriaByItem[c.ItemID] = append(criteriaByItem[c.ItemID], c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return snap, err
	}
	rows.Close()
	if len(criteriaByItem) == 0 {
		return snap, nil
	}

	itemByID := map[string]storeItem{}
	for _, it := range items {
		itemByID[it.ItemID] = it
	}
	var missingCriteriaItems []string
	for itemID := range criteriaByItem {
		if _, ok := itemByID[itemID]; !ok {
			missingCriteriaItems = append(missingCriteriaItems, itemID)
		}
	}
	if len(missingCriteriaItems) > 0 {
		const chunk = 200
		for start := 0; start < len(missingCriteriaItems); start += chunk {
			end := start + chunk
			if end > len(missingCriteriaItems) {
				end = len(missingCriteriaItems)
			}
			batch := missingCriteriaItems[start:end]
			args := make([]any, len(batch))
			for i, id := range batch {
				args[i] = id
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			extra, err := readItemsWhere(r, `WHERE item_id IN (`+placeholders+`)`, args)
			if err != nil {
				return snap, err
			}
			for _, it := range extra {
				itemByID[it.ItemID] = it
			}
		}
	}

	// Read drain.live-run and drain.live-env-error / drain.live-env-ok events if any.
	type liveRunEvent struct {
		LiveRunID       string `json:"live_run_id"`
		CheckID         string `json:"check_id"`
		Environment     string `json:"environment"`
		Result          string `json:"result"`
		EvaluatedCommit string `json:"evaluated_commit"`
		ItemID          string `json:"item_id"`
	}
	activeRunsByCheck := map[string]liveRunEvent{}
	envByCheck := map[string]string{}
	envErrors := map[string]bool{}
	evRows, err := r.Query(`SELECT kind, payload FROM events WHERE kind IN ('drain.live-run', 'drain.live-env-error', 'drain.live-env-ok') ORDER BY seq`)
	if err != nil {
		return snap, err
	}
	for evRows.Next() {
		var kind, raw string
		if err := evRows.Scan(&kind, &raw); err != nil {
			evRows.Close()
			return snap, err
		}
		switch kind {
		case "drain.live-run":
			var ev liveRunEvent
			if json.Unmarshal([]byte(raw), &ev) == nil {
				if ev.CheckID != "" && ev.Environment != "" {
					envByCheck[ev.CheckID] = ev.Environment
				}
				if ev.Result == "running" && ev.CheckID != "" {
					activeRunsByCheck[ev.CheckID] = ev
				} else if ev.CheckID != "" {
					delete(activeRunsByCheck, ev.CheckID)
				}
			}
		case "drain.live-env-error":
			var ev struct {
				Environment string `json:"environment"`
			}
			if json.Unmarshal([]byte(raw), &ev) == nil && ev.Environment != "" {
				envErrors[ev.Environment] = true
			}
		case "drain.live-env-ok":
			var ev struct {
				Environment string `json:"environment"`
			}
			if json.Unmarshal([]byte(raw), &ev) == nil && ev.Environment != "" {
				delete(envErrors, ev.Environment)
			}
		}
	}
	if err := evRows.Err(); err != nil {
		evRows.Close()
		return snap, err
	}
	evRows.Close()

	depCounts := dependentCountsByBlocker(items, edges)

	type owedSortEntry struct {
		summary   queueOwedProofSummary
		landedSeq int64
	}
	var summaries []owedSortEntry

	for itemID, criteria := range criteriaByItem {
		it, ok := itemByID[itemID]
		if !ok {
			continue
		}
		landing, err := readCurrentLandingForItem(r, itemID)
		if err != nil {
			return snap, err
		}
		var withdrawnSeq int64
		if err := r.QueryRow(
			`SELECT COALESCE(MAX(seq), 0) FROM events WHERE object_type = 'item' AND object_id = ? AND kind = 'item.verdicts-withdrawn'`,
			itemID,
		).Scan(&withdrawnSeq); err != nil {
			return snap, err
		}
		var watermark int64
		if landing != nil {
			watermark = landing.EventSeq
		}
		if withdrawnSeq > watermark {
			watermark = withdrawnSeq
		}

		type verdictEntry struct {
			CriterionID   string `json:"criterion_id"`
			CriterionHash string `json:"criterion_hash"`
			Verdict       string `json:"verdict"`
		}
		provedByCrit := map[string]bool{}
		latestVerdictByCrit := map[string]string{}
		vRows, err := r.Query(
			`SELECT payload FROM events WHERE kind = 'item.verdict' AND object_type = 'item' AND object_id = ? AND seq > ? ORDER BY seq`,
			itemID, watermark,
		)
		if err != nil {
			return snap, err
		}
		hashes := map[string]string{}
		for _, c := range criteria {
			hashes[c.CriterionID] = criterionTextHash(c.Text)
		}
		for vRows.Next() {
			var raw string
			if err := vRows.Scan(&raw); err != nil {
				vRows.Close()
				return snap, err
			}
			var v verdictEntry
			if json.Unmarshal([]byte(raw), &v) != nil {
				continue
			}
			if v.CriterionHash != "" && v.CriterionHash != hashes[v.CriterionID] {
				continue
			}
			if v.Verdict == "done" {
				provedByCrit[v.CriterionID] = true
			} else if v.Verdict == "not-done" {
				provedByCrit[v.CriterionID] = false
			}
			latestVerdictByCrit[v.CriterionID] = v.Verdict
		}
		if err := vRows.Err(); err != nil {
			vRows.Close()
			return snap, err
		}
		vRows.Close()

		if it.State == "landed" && landing != nil {
			sinceMS := landing.SinceMS
			if sinceMS == 0 {
				sinceMS = it.UpdatedAtMS
			}
			since := ""
			if sinceMS > 0 {
				since = time.UnixMilli(sinceMS).UTC().Format(time.RFC3339Nano)
			}
			var owedList []owedProof
			var critIDs []string
			for _, c := range criteria {
				if provedByCrit[c.CriterionID] {
					continue
				}
				env := envByCheck[c.LiveCheck]
				if env == "" {
					env = readCheckEnvironment(root, c.LiveCheck)
				}
				liveState := "queued"
				mover := "drain; live runner"
				liveRunID := ""
				if c.LiveCheck == "" {
					liveState = "manual"
					mover = "the owner"
				} else if active, ok := activeRunsByCheck[c.LiveCheck]; ok {
					liveState = "running"
					liveRunID = active.LiveRunID
					if liveRunID != "" {
						mover = "live-run:" + liveRunID
					}
				} else if env != "" && envErrors[env] {
					liveState = "probe-error"
					mover = "operator; check live environment " + env
				}
				owedList = append(owedList, owedProof{
					CriterionID: c.CriterionID,
					Text:        c.Text,
					LiveCheck:   c.LiveCheck,
					Environment: env,
					LandedSHA:   landing.TrunkAfter,
					LiveState:   liveState,
					LiveRunID:   liveRunID,
					Mover:       mover,
					Since:       since,
				})
				critIDs = append(critIDs, c.CriterionID)
			}
			if len(owedList) > 0 {
				snap.OwedByItem[itemID] = owedList
				first := owedList[0]
				summaries = append(summaries, owedSortEntry{
					summary: queueOwedProofSummary{
						ItemID:         itemID,
						Title:          it.Title,
						LandedSHA:      landing.TrunkAfter,
						LandedSeq:      landing.EventSeq,
						CriterionIDs:   critIDs,
						CriterionID:    first.CriterionID,
						LiveCheck:      first.LiveCheck,
						Environment:    first.Environment,
						LiveState:      first.LiveState,
						Mover:          first.Mover,
						Since:          first.Since,
						DependentCount: depCounts[itemID],
					},
					landedSeq: landing.EventSeq,
				})
			}
		} else if it.State != "closed" && it.State != "resolved-elsewhere" {
			lSHA := ""
			if landing != nil {
				lSHA = landing.TrunkAfter
			}
			for _, c := range criteria {
				if latestVerdictByCrit[c.CriterionID] == "not-done" {
					snap.FailedByItem[itemID] = append(snap.FailedByItem[itemID], liveProofFlag{
						BlockerID:   itemID,
						CriterionID: c.CriterionID,
						LiveCheck:   c.LiveCheck,
						LandedSHA:   lSHA,
						Status:      "failed",
					})
				}
			}
		}
	}

	sort.Slice(summaries, func(i, j int) bool {
		if summaries[i].landedSeq != summaries[j].landedSeq {
			return summaries[i].landedSeq < summaries[j].landedSeq
		}
		return summaries[i].summary.ItemID < summaries[j].summary.ItemID
	})
	for _, s := range summaries {
		snap.QueueOwed = append(snap.QueueOwed, s.summary)
	}
	return snap, nil
}

func readItemLiveRuns(r *store.Reader, itemID string) ([]liveRunView, error) {
	rows, err := r.Query(`SELECT ts, payload FROM events WHERE kind = 'drain.live-run' ORDER BY seq DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []liveRunView
	for rows.Next() {
		var ts int64
		var raw string
		if err := rows.Scan(&ts, &raw); err != nil {
			return nil, err
		}
		var ev struct {
			LiveRunID       string   `json:"live_run_id"`
			CheckID         string   `json:"check_id"`
			Environment     string   `json:"environment"`
			Result          string   `json:"result"`
			EvaluatedCommit string   `json:"evaluated_commit"`
			LogPath         string   `json:"log_path"`
			ItemID          string   `json:"item_id"`
			CoveredItems    []string `json:"covered_items"`
		}
		if json.Unmarshal([]byte(raw), &ev) != nil {
			continue
		}
		matched := ev.ItemID == itemID
		if !matched {
			for _, cid := range ev.CoveredItems {
				if cid == itemID {
					matched = true
					break
				}
			}
		}
		if !matched {
			continue
		}
		recordedAt := ""
		if ts > 0 {
			recordedAt = time.UnixMilli(ts).UTC().Format(time.RFC3339Nano)
		}
		out = append(out, liveRunView{
			LiveRunID:       ev.LiveRunID,
			CheckID:         ev.CheckID,
			Environment:     ev.Environment,
			Result:          ev.Result,
			EvaluatedCommit: ev.EvaluatedCommit,
			LogPath:         ev.LogPath,
			RecordedAt:      recordedAt,
		})
	}
	return out, rows.Err()
}

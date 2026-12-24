package statepartition

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// Reader is the read side of one store read transaction. *store.Reader satisfies it, so
// a caller that wants a consistent snapshot opens one ReadTx and hands its reader here.
type Reader interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Run is a runs row that is running now.
type Run struct {
	RunID, ItemID, LaneID string
	ReadOnlyGroup         string // non-empty when an unsettled read_only_runs row binds this run to a group on its item and lane
	Seat                  string // optional seat name (e.g. "review", "compliance") when runs.seat is present
}

type roMembership struct {
	groupID, itemID, laneID string
}

// Attempt is a node_runs row whose outcome is running.
type Attempt struct {
	ItemID  string
	Attempt int
	RunID   string
}

// Checkout is a leased lanes row, with the item its run belongs to ("" when unknown).
// Retained is true for a retention lease (no expiry): a finished run's checkout kept for a
// pending candidate or a restart examination. A live lease carries an expiry.
// LeaseState carries the canonical LeaseState when read from SQLite (empty for
// hand-constructed snapshots, which Reconcile normalizes via checkoutLeaseState).
type Checkout struct {
	LaneID, RunID, ItemID string
	Retained              bool
	LeaseState            LeaseState
}

// Receipt is a landings row (or a legacy landed attempt, always final).
type Receipt struct {
	ItemID, Result, Kind string
}

// Hold is an active revision-bound hold: it releases only after an attempt newer than
// AfterAttempt, so a running attempt numbered above it contradicts the hold.
type Hold struct {
	HoldID, ItemID string
	AfterAttempt   int
}

// Item is an items row.
type Item struct {
	ItemID, State string
}

// TrunkProof is a trunk_proofs row.
type TrunkProof struct {
	TrunkSHA   string
	ProofEpoch int64
	State      string
}

// BackendWindow is a backend_windows row.
type BackendWindow struct {
	Backend      string
	ClosureState string
	WindowGen    int64
	ResetAt      int64
}

// Snapshot is everything the reconciler and the partition read, taken in one transaction.
type Snapshot struct {
	Items                []Item
	Runs                 []Run
	Attempts             []Attempt
	Checkouts            []Checkout
	Receipts             []Receipt
	Claims               map[string]string // landing_claims: item id to run id
	Holds                []Hold
	Blockers             map[string][]string // item id to the items it waits on
	BlockerStates        map[string]string   // optional state lookup for blockers outside Items
	SplitRequiredParts   map[string][]string // item_splits: parent item id to required part item ids
	SplitPartStates      map[string]string   // optional state lookup for split parts outside Items
	AwaitingConflictRuns map[string]string   // item id to active conflict-resolution run_id (latest item.conflict with status="awaiting")
	TrunkProofs          []TrunkProof
	BackendWindows       []BackendWindow
}

func tables(r Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

func hasColumn(r Reader, table, column string) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, table, column).Scan(&n)
	return n > 0, err
}

func hasIndex(r Reader, table, index string) (bool, error) {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND tbl_name=? AND name=?`, table, index).Scan(&n)
	return n > 0, err
}

// ReadSnapshot reads every table the reconciler needs through r. Call it inside one read
// transaction so the tables describe the same moment. A table an older store lacks reads
// as empty.
func ReadSnapshot(r Reader) (Snapshot, error) {
	have, err := tables(r)
	if err != nil {
		return Snapshot{}, fmt.Errorf("statepartition: listing tables: %w", err)
	}
	s := Snapshot{Claims: map[string]string{}, Blockers: map[string][]string{}, BlockerStates: map[string]string{}, SplitRequiredParts: map[string][]string{}, SplitPartStates: map[string]string{}, AwaitingConflictRuns: map[string]string{}}
	each := func(query string, scan func(*sql.Rows) error, args ...any) error {
		rows, err := r.Query(query, args...)
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return fmt.Errorf("statepartition: %w", err)
			}
		}
		return rows.Err()
	}
	if have["items"] {
		indexed, err := hasIndex(r, "items", "items_active")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		query := `SELECT item_id, state FROM items WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY item_id`
		if indexed {
			query = `SELECT item_id, state FROM items INDEXED BY items_active WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY item_id`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var it Item
			err := rows.Scan(&it.ItemID, &it.State)
			s.Items = append(s.Items, it)
			return err
		}); err != nil {
			return Snapshot{}, err
		}
	}
	runItem := map[string]string{}
	if have["runs"] {
		hasSeat, err := hasColumn(r, "runs", "seat")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		seatExpr := `''`
		if hasSeat {
			seatExpr = `coalesce(seat,'')`
		}
		indexed, err := hasIndex(r, "runs", "runs_live")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		runTable := "runs"
		if indexed {
			runTable = "runs INDEXED BY runs_live"
		}
		if err := each(`SELECT run_id, coalesce(item_id,''), coalesce(lane_id,''), state, `+seatExpr+` FROM `+runTable+` WHERE state IN ('staged', 'running', 'stopping')`, func(rows *sql.Rows) error {
			var id, item, laneID, state, seat string
			if err := rows.Scan(&id, &item, &laneID, &state, &seat); err != nil {
				return err
			}
			runItem[id] = item
			s.Runs = append(s.Runs, Run{RunID: id, ItemID: item, LaneID: laneID, Seat: seat})
			return nil
		}); err != nil {
			return Snapshot{}, err
		}
	}
	roMember := map[string]roMembership{}
	if have["read_only_runs"] {
		indexed, err := hasIndex(r, "read_only_runs", "read_only_active_items")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		table := "read_only_runs"
		if indexed {
			table = "read_only_runs INDEXED BY read_only_active_items"
		}
		if err := each(`SELECT run_id, coalesce(group_id,''), coalesce(item_id,''), coalesce(lane_id,'') FROM `+table+` WHERE settled=0`, func(rows *sql.Rows) error {
			var id, groupID, item, laneID string
			if err := rows.Scan(&id, &groupID, &item, &laneID); err != nil {
				return err
			}
			if _, known := runItem[id]; !known {
				runItem[id] = item
			}
			if groupID != "" {
				if _, known := runItem[groupID]; !known {
					runItem[groupID] = item
				}
			}
			if groupID != "" {
				roMember[id] = roMembership{groupID: groupID, itemID: item, laneID: laneID}
			}
			return nil
		}); err != nil {
			return Snapshot{}, err
		}
	}
	roGroupByLane := map[string]string{}
	for i := range s.Runs {
		if m, ok := roMember[s.Runs[i].RunID]; ok && m.itemID == s.Runs[i].ItemID && m.laneID == s.Runs[i].LaneID {
			s.Runs[i].ReadOnlyGroup = m.groupID
			if m.laneID != "" && m.groupID != "" {
				roGroupByLane[m.laneID] = m.groupID
			}
		}
	}
	if have["node_runs"] {
		if err := each(`SELECT item_id, attempt, run_id FROM node_runs WHERE outcome='running'`+attemptRunLive(have)+` ORDER BY item_id, attempt, node_id`, func(rows *sql.Rows) error {
			var a Attempt
			err := rows.Scan(&a.ItemID, &a.Attempt, &a.RunID)
			s.Attempts = append(s.Attempts, a)
			return err
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["lanes"] {
		hasRetention, err := hasColumn(r, "lanes", "retention_state")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		query := `SELECT lane_id, coalesce(run_id,''), leased_until, '' FROM lanes WHERE state='leased' ORDER BY lane_id`
		if hasRetention {
			query = `SELECT lane_id, coalesce(run_id,''), leased_until, coalesce(retention_state,'') FROM lanes WHERE state='leased' ORDER BY lane_id`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var c Checkout
			var until sql.NullInt64
			var retState string
			if err := rows.Scan(&c.LaneID, &c.RunID, &until, &retState); err != nil {
				return err
			}
			c.Retained = !until.Valid
			c.ItemID = runItem[c.RunID]
			if c.ItemID == "" && c.RunID != "" && have["runs"] {
				_ = r.QueryRow(`SELECT coalesce(item_id,'') FROM runs WHERE run_id=?`, c.RunID).Scan(&c.ItemID)
			}
			if c.ItemID == "" && c.RunID != "" && have["read_only_runs"] {
				_ = r.QueryRow(`SELECT coalesce(item_id,'') FROM read_only_runs WHERE run_id=? OR group_id=? LIMIT 1`, c.RunID, c.RunID).Scan(&c.ItemID)
			}
			isROGroup := c.RunID != "" && roGroupByLane[c.LaneID] == c.RunID
			c.LeaseState = LeaseStateFromLaneRow(retState, "leased", until.Valid, isROGroup)
			s.Checkouts = append(s.Checkouts, c)
			return nil
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["items"] && have["landings"] {
		itemsIndexed, err := hasIndex(r, "items", "items_active")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		landingsIndexed, err := hasIndex(r, "landings", "landings_item_run")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		itemTable, landingTable, join := "items i", "landings l", " JOIN "
		if itemsIndexed {
			itemTable = "items i INDEXED BY items_active"
		}
		if itemsIndexed && landingsIndexed {
			join = " CROSS JOIN "
		}
		if landingsIndexed {
			landingTable = "landings l INDEXED BY landings_item_run"
		}
		query := `SELECT DISTINCT l.item_id, l.result, 'final' FROM ` + itemTable + join + landingTable + ` ON l.item_id=i.item_id WHERE i.state NOT IN ('landed', 'closed', 'resolved-elsewhere') AND l.result='landed'`
		if ok, err := hasColumn(r, "landings", "kind"); err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		} else if ok {
			query = `SELECT DISTINCT l.item_id, l.result, l.kind FROM ` + itemTable + join + landingTable + ` ON l.item_id=i.item_id WHERE i.state NOT IN ('landed', 'closed', 'resolved-elsewhere') AND l.result='landed' AND l.kind='final'`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var c Receipt
			err := rows.Scan(&c.ItemID, &c.Result, &c.Kind)
			s.Receipts = append(s.Receipts, c)
			return err
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["items"] && have["candidates"] && have["landing_attempts"] {
		// A legacy landed attempt is a final receipt: the retired ledger predates early cuts.
		indexed, err := hasIndex(r, "items", "items_active")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		from := "items i JOIN candidates c"
		if indexed {
			from = "items i INDEXED BY items_active CROSS JOIN candidates c"
		}
		if err := each(`SELECT DISTINCT c.item_id FROM `+from+` ON c.item_id=i.item_id JOIN landing_attempts a ON a.candidate_id=c.candidate_id WHERE i.state NOT IN ('landed', 'closed', 'resolved-elsewhere') AND a.result='landed'`, func(rows *sql.Rows) error {
			c := Receipt{Result: "landed", Kind: "final"}
			err := rows.Scan(&c.ItemID)
			s.Receipts = append(s.Receipts, c)
			return err
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["landing_claims"] {
		table := "landing_claims"
		indexed, err := hasIndex(r, "landing_claims", "landing_claims_active_item")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		if indexed {
			table = "landing_claims INDEXED BY landing_claims_active_item"
		}
		query := `SELECT item_id, run_id FROM ` + table
		hasState, err := hasColumn(r, "landing_claims", "state")
		if err != nil {
			return Snapshot{}, err
		}
		if hasState {
			query += ` WHERE state IN ('prepared', 'publishing')`
		} else if indexed {
			// The index can only exist on a schema with state; keep legacy stores readable.
			query = `SELECT item_id, run_id FROM landing_claims`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var item, run string
			err := rows.Scan(&item, &run)
			s.Claims[item] = run
			return err
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["holds"] {
		// The Hold machine's table is not built yet; a store that has one is read, and a
		// store without it has no revision-bound holds to violate.
		indexed, err := hasIndex(r, "holds", "holds_active")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		table := "holds"
		if indexed {
			table = "holds INDEXED BY holds_active"
		}
		if err := each(`SELECT hold_id, item_id, release_after_attempt FROM `+table+` WHERE state='active'`, func(rows *sql.Rows) error {
			var h Hold
			err := rows.Scan(&h.HoldID, &h.ItemID, &h.AfterAttempt)
			s.Holds = append(s.Holds, h)
			return err
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["items"] && have["item_edges"] {
		indexed, err := hasIndex(r, "items", "items_active")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		from := "items i JOIN item_edges e"
		if indexed {
			from = "items i INDEXED BY items_active CROSS JOIN item_edges e"
		}
		query := `SELECT e.item_id, e.blocked_by FROM ` + from + ` ON e.item_id=i.item_id WHERE i.state NOT IN ('landed', 'closed', 'resolved-elsewhere')`
		if ok, err := hasColumn(r, "item_edges", "kind"); err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		} else if ok {
			query += ` AND e.kind='blocked_by'`
		}
		blockerSet := map[string]bool{}
		var extraBlockers []string
		active := map[string]bool{}
		for _, it := range s.Items {
			active[it.ItemID] = true
		}
		if err := each(query, func(rows *sql.Rows) error {
			var item, by string
			if err := rows.Scan(&item, &by); err != nil {
				return err
			}
			s.Blockers[item] = append(s.Blockers[item], by)
			if !active[by] && !blockerSet[by] {
				blockerSet[by] = true
				extraBlockers = append(extraBlockers, by)
			}
			return nil
		}); err != nil {
			return Snapshot{}, err
		}
		if err := readItemStates(r, s.BlockerStates, extraBlockers); err != nil {
			return Snapshot{}, err
		}
	}
	if err := readSharedProofState(r, have, &s); err != nil {
		return Snapshot{}, err
	}
	if have["items"] && have["item_splits"] {
		indexed, err := hasIndex(r, "items", "items_active")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		from := "items i JOIN item_splits p"
		if indexed {
			from = "items i INDEXED BY items_active CROSS JOIN item_splits p"
		}
		if err := each(`SELECT p.parent_id, p.statement FROM `+from+` ON p.parent_id=i.item_id WHERE i.state NOT IN ('landed', 'closed', 'resolved-elsewhere')`, func(rows *sql.Rows) error {
			var parentID string
			var raw []byte
			if err := rows.Scan(&parentID, &raw); err != nil {
				return err
			}
			req, err := requiredSplitPartIDs(parentID, raw)
			if err != nil {
				return err
			}
			if len(req) > 0 {
				s.SplitRequiredParts[parentID] = req
			}
			return nil
		}); err != nil {
			return Snapshot{}, err
		}
		var partIDs []string
		partSeen := map[string]bool{}
		for _, req := range s.SplitRequiredParts {
			for _, id := range req {
				if !partSeen[id] {
					partSeen[id] = true
					partIDs = append(partIDs, id)
				}
			}
		}
		if err := readItemStates(r, s.SplitPartStates, partIDs); err != nil {
			return Snapshot{}, err
		}
		if have["landings"] {
			if err := readReceiptsForItems(r, &s, partIDs); err != nil {
				return Snapshot{}, err
			}
		}
		if have["candidates"] && have["landing_attempts"] {
			if err := readLegacyReceiptsForItems(r, &s, partIDs); err != nil {
				return Snapshot{}, err
			}
		}
	}
	if have["events"] {
		if have["items"] {
			activeIDs := make([]string, 0, len(s.Items))
			for _, it := range s.Items {
				if !terminalStates[it.State] {
					activeIDs = append(activeIDs, it.ItemID)
				}
			}
			if err := readAwaitingConflictRunsForItems(r, s.AwaitingConflictRuns, activeIDs); err != nil {
				return Snapshot{}, err
			}
		} else {
			if err := each(`SELECT coalesce(object_id,''), payload FROM events WHERE kind='item.conflict' ORDER BY seq`, func(rows *sql.Rows) error {
				var objID string
				var body []byte
				if err := rows.Scan(&objID, &body); err != nil {
					return err
				}
				recordAwaitingConflictRun(s.AwaitingConflictRuns, objID, body)
				return nil
			}); err != nil {
				return Snapshot{}, err
			}
		}
	}
	return s, nil
}

// readSharedProofState reads the trunk proofs and backend windows, which every assessment
// needs whole: a contradiction in either is a shared fault that halts every item.
func readSharedProofState(r Reader, have map[string]bool, s *Snapshot) error {
	each := func(query string, scan func(*sql.Rows) error) error {
		rows, err := r.Query(query)
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return fmt.Errorf("statepartition: %w", err)
			}
		}
		return rows.Err()
	}
	if have["trunk_proofs"] {
		if err := each(`SELECT coalesce(trunk_sha,''), proof_epoch, coalesce(state,'') FROM trunk_proofs ORDER BY trunk_sha`, func(rows *sql.Rows) error {
			var tp TrunkProof
			err := rows.Scan(&tp.TrunkSHA, &tp.ProofEpoch, &tp.State)
			s.TrunkProofs = append(s.TrunkProofs, tp)
			return err
		}); err != nil {
			return err
		}
	}
	if have["backend_windows"] {
		hasClosure, err := hasColumn(r, "backend_windows", "closure_state")
		if err != nil {
			return err
		}
		hasGen, err := hasColumn(r, "backend_windows", "window_gen")
		if err != nil {
			return err
		}
		closureExpr := `'closed'`
		if hasClosure {
			closureExpr = `coalesce(closure_state,'')`
		}
		genExpr := `1`
		if hasGen {
			genExpr = `window_gen`
		}
		if err := each(`SELECT coalesce(backend,''), `+closureExpr+`, `+genExpr+`, reset_at FROM backend_windows ORDER BY backend`, func(rows *sql.Rows) error {
			var bw BackendWindow
			err := rows.Scan(&bw.Backend, &bw.ClosureState, &bw.WindowGen, &bw.ResetAt)
			s.BackendWindows = append(s.BackendWindows, bw)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// ReadSnapshotForItems reads a scoped snapshot for itemIDs without scanning finished
// history. When itemIDs is empty, it returns an empty snapshot.
func ReadSnapshotForItems(r Reader, itemIDs []string) (Snapshot, error) {
	s := Snapshot{
		Claims:               map[string]string{},
		Blockers:             map[string][]string{},
		BlockerStates:        map[string]string{},
		SplitRequiredParts:   map[string][]string{},
		SplitPartStates:      map[string]string{},
		AwaitingConflictRuns: map[string]string{},
	}
	if len(itemIDs) == 0 {
		return s, nil
	}
	have, err := tables(r)
	if err != nil {
		return Snapshot{}, fmt.Errorf("statepartition: listing tables: %w", err)
	}
	inClause := func(n int) string {
		return strings.Repeat("?,", n-1) + "?"
	}
	argsOf := func(ids []string) []any {
		out := make([]any, len(ids))
		for i, id := range ids {
			out[i] = id
		}
		return out
	}
	each := func(query string, scan func(*sql.Rows) error, args ...any) error {
		rows, err := r.Query(query, args...)
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return fmt.Errorf("statepartition: %w", err)
			}
		}
		return rows.Err()
	}
	itemArgs := argsOf(itemIDs)
	ph := inClause(len(itemIDs))
	if have["items"] {
		if err := each(`SELECT item_id, state FROM items WHERE item_id IN (`+ph+`) ORDER BY item_id`, func(rows *sql.Rows) error {
			var it Item
			err := rows.Scan(&it.ItemID, &it.State)
			s.Items = append(s.Items, it)
			return err
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	runItem := map[string]string{}
	if have["runs"] {
		hasSeat, err := hasColumn(r, "runs", "seat")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		seatExpr := `''`
		if hasSeat {
			seatExpr = `coalesce(seat,'')`
		}
		if err := each(`SELECT run_id, coalesce(item_id,''), coalesce(lane_id,''), state, `+seatExpr+` FROM runs WHERE item_id IN (`+ph+`) AND state IN ('staged', 'running', 'stopping')`, func(rows *sql.Rows) error {
			var id, item, laneID, state, seat string
			if err := rows.Scan(&id, &item, &laneID, &state, &seat); err != nil {
				return err
			}
			runItem[id] = item
			s.Runs = append(s.Runs, Run{RunID: id, ItemID: item, LaneID: laneID, Seat: seat})
			return nil
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	roMember := map[string]roMembership{}
	if have["read_only_runs"] {
		if err := each(`SELECT run_id, coalesce(group_id,''), coalesce(item_id,''), coalesce(lane_id,'') FROM read_only_runs WHERE item_id IN (`+ph+`) AND settled=0`, func(rows *sql.Rows) error {
			var id, groupID, item, laneID string
			if err := rows.Scan(&id, &groupID, &item, &laneID); err != nil {
				return err
			}
			if _, known := runItem[id]; !known {
				runItem[id] = item
			}
			if groupID != "" {
				if _, known := runItem[groupID]; !known {
					runItem[groupID] = item
				}
				roMember[id] = roMembership{groupID: groupID, itemID: item, laneID: laneID}
			}
			return nil
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	roGroupByLane := map[string]string{}
	for i := range s.Runs {
		if m, ok := roMember[s.Runs[i].RunID]; ok && m.itemID == s.Runs[i].ItemID && m.laneID == s.Runs[i].LaneID {
			s.Runs[i].ReadOnlyGroup = m.groupID
			if m.laneID != "" && m.groupID != "" {
				roGroupByLane[m.laneID] = m.groupID
			}
		}
	}
	if have["node_runs"] {
		if err := each(`SELECT item_id, attempt, run_id FROM node_runs WHERE item_id IN (`+ph+`) AND outcome='running'`+attemptRunLive(have)+` ORDER BY item_id, attempt, node_id`, func(rows *sql.Rows) error {
			var a Attempt
			err := rows.Scan(&a.ItemID, &a.Attempt, &a.RunID)
			s.Attempts = append(s.Attempts, a)
			return err
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	if have["lanes"] {
		hasRetention, err := hasColumn(r, "lanes", "retention_state")
		if err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		}
		query := `SELECT lane_id, coalesce(run_id,''), leased_until, '' FROM lanes WHERE state='leased' ORDER BY lane_id`
		if hasRetention {
			query = `SELECT lane_id, coalesce(run_id,''), leased_until, coalesce(retention_state,'') FROM lanes WHERE state='leased' ORDER BY lane_id`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var c Checkout
			var until sql.NullInt64
			var retState string
			if err := rows.Scan(&c.LaneID, &c.RunID, &until, &retState); err != nil {
				return err
			}
			c.Retained = !until.Valid
			c.ItemID = runItem[c.RunID]
			if c.ItemID == "" && c.RunID != "" && have["runs"] {
				_ = r.QueryRow(`SELECT coalesce(item_id,'') FROM runs WHERE run_id=?`, c.RunID).Scan(&c.ItemID)
			}
			if c.ItemID == "" && c.RunID != "" && have["read_only_runs"] {
				_ = r.QueryRow(`SELECT coalesce(item_id,'') FROM read_only_runs WHERE run_id=? OR group_id=? LIMIT 1`, c.RunID, c.RunID).Scan(&c.ItemID)
			}
			isROGroup := c.RunID != "" && roGroupByLane[c.LaneID] == c.RunID
			c.LeaseState = LeaseStateFromLaneRow(retState, "leased", until.Valid, isROGroup)
			for _, id := range itemIDs {
				if c.ItemID == id {
					s.Checkouts = append(s.Checkouts, c)
					break
				}
			}
			return nil
		}); err != nil {
			return Snapshot{}, err
		}
	}
	if have["landings"] {
		query := `SELECT DISTINCT item_id, result, 'final' FROM landings WHERE item_id IN (` + ph + `) AND result='landed'`
		if ok, err := hasColumn(r, "landings", "kind"); err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		} else if ok {
			query = `SELECT DISTINCT item_id, result, kind FROM landings WHERE item_id IN (` + ph + `) AND result='landed' AND kind='final'`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var c Receipt
			err := rows.Scan(&c.ItemID, &c.Result, &c.Kind)
			s.Receipts = append(s.Receipts, c)
			return err
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	if have["candidates"] && have["landing_attempts"] {
		if err := each(`SELECT DISTINCT c.item_id FROM landing_attempts a JOIN candidates c ON c.candidate_id=a.candidate_id WHERE c.item_id IN (`+ph+`) AND a.result='landed'`, func(rows *sql.Rows) error {
			c := Receipt{Result: "landed", Kind: "final"}
			err := rows.Scan(&c.ItemID)
			s.Receipts = append(s.Receipts, c)
			return err
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	if have["landing_claims"] {
		query := `SELECT item_id, run_id FROM landing_claims WHERE item_id IN (` + ph + `)`
		hasState, err := hasColumn(r, "landing_claims", "state")
		if err != nil {
			return Snapshot{}, err
		}
		if hasState {
			query += ` AND state IN ('prepared', 'publishing')`
		}
		if err := each(query, func(rows *sql.Rows) error {
			var item, run string
			err := rows.Scan(&item, &run)
			s.Claims[item] = run
			return err
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	if have["holds"] {
		if err := each(`SELECT hold_id, item_id, release_after_attempt FROM holds WHERE item_id IN (`+ph+`) AND state='active'`, func(rows *sql.Rows) error {
			var h Hold
			err := rows.Scan(&h.HoldID, &h.ItemID, &h.AfterAttempt)
			s.Holds = append(s.Holds, h)
			return err
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
	}
	if have["item_edges"] {
		query := `SELECT item_id, blocked_by FROM item_edges WHERE item_id IN (` + ph + `)`
		if ok, err := hasColumn(r, "item_edges", "kind"); err != nil {
			return Snapshot{}, fmt.Errorf("statepartition: %w", err)
		} else if ok {
			query += ` AND kind='blocked_by'`
		}
		blockerSet := map[string]bool{}
		var extraBlockers []string
		known := map[string]bool{}
		for _, id := range itemIDs {
			known[id] = true
		}
		if err := each(query, func(rows *sql.Rows) error {
			var item, by string
			if err := rows.Scan(&item, &by); err != nil {
				return err
			}
			s.Blockers[item] = append(s.Blockers[item], by)
			if !known[by] && !blockerSet[by] {
				blockerSet[by] = true
				extraBlockers = append(extraBlockers, by)
			}
			return nil
		}, itemArgs...); err != nil {
			return Snapshot{}, err
		}
		if len(extraBlockers) > 0 && have["items"] {
			bph := inClause(len(extraBlockers))
			if err := each(`SELECT item_id, state FROM items WHERE item_id IN (`+bph+`)`, func(rows *sql.Rows) error {
				var it Item
				err := rows.Scan(&it.ItemID, &it.State)
				// Record blocker states so PartitionOf knows whether they are terminal, without
				// adding them to s.Items (which would emit placements for finished blockers).
				s.BlockerStates[it.ItemID] = it.State
				return err
			}, argsOf(extraBlockers)...); err != nil {
				return Snapshot{}, err
			}
		}
	}
	if err := readSharedProofState(r, have, &s); err != nil {
		return Snapshot{}, err
	}
	if have["item_splits"] {
		known := map[string]bool{}
		for _, id := range itemIDs {
			known[id] = true
		}
		seenParents := map[string]bool{}
		queue := append([]string(nil), itemIDs...)
		var extraParts []string
		extraSeen := map[string]bool{}
		for len(queue) > 0 {
			var batch []string
			for _, id := range queue {
				if !seenParents[id] {
					seenParents[id] = true
					batch = append(batch, id)
				}
			}
			queue = nil
			if len(batch) == 0 {
				break
			}
			bph := inClause(len(batch))
			if err := each(`SELECT parent_id, statement FROM item_splits WHERE parent_id IN (`+bph+`)`, func(rows *sql.Rows) error {
				var parentID string
				var raw []byte
				if err := rows.Scan(&parentID, &raw); err != nil {
					return err
				}
				req, err := requiredSplitPartIDs(parentID, raw)
				if err != nil {
					return err
				}
				if len(req) > 0 {
					s.SplitRequiredParts[parentID] = req
					for _, partID := range req {
						if !known[partID] && !extraSeen[partID] {
							extraSeen[partID] = true
							extraParts = append(extraParts, partID)
						}
						if !seenParents[partID] {
							queue = append(queue, partID)
						}
					}
				}
				return nil
			}, argsOf(batch)...); err != nil {
				return Snapshot{}, err
			}
		}
		if len(extraParts) > 0 {
			epph := inClause(len(extraParts))
			epArgs := argsOf(extraParts)
			if have["items"] {
				if err := each(`SELECT item_id, state FROM items WHERE item_id IN (`+epph+`)`, func(rows *sql.Rows) error {
					var it Item
					if err := rows.Scan(&it.ItemID, &it.State); err != nil {
						return err
					}
					s.SplitPartStates[it.ItemID] = it.State
					return nil
				}, epArgs...); err != nil {
					return Snapshot{}, err
				}
			}
			if have["landings"] {
				query := `SELECT DISTINCT item_id, result, 'final' FROM landings WHERE item_id IN (` + epph + `) AND result='landed'`
				if ok, err := hasColumn(r, "landings", "kind"); err != nil {
					return Snapshot{}, fmt.Errorf("statepartition: %w", err)
				} else if ok {
					query = `SELECT DISTINCT item_id, result, kind FROM landings WHERE item_id IN (` + epph + `) AND result='landed' AND kind='final'`
				}
				if err := each(query, func(rows *sql.Rows) error {
					var c Receipt
					err := rows.Scan(&c.ItemID, &c.Result, &c.Kind)
					s.Receipts = append(s.Receipts, c)
					return err
				}, epArgs...); err != nil {
					return Snapshot{}, err
				}
			}
			if have["candidates"] && have["landing_attempts"] {
				if err := each(`SELECT DISTINCT c.item_id FROM landing_attempts a JOIN candidates c ON c.candidate_id=a.candidate_id WHERE c.item_id IN (`+epph+`) AND a.result='landed'`, func(rows *sql.Rows) error {
					c := Receipt{Result: "landed", Kind: "final"}
					err := rows.Scan(&c.ItemID)
					s.Receipts = append(s.Receipts, c)
					return err
				}, epArgs...); err != nil {
					return Snapshot{}, err
				}
			}
		}
	}
	if have["events"] {
		if err := readAwaitingConflictRunsForItems(r, s.AwaitingConflictRuns, itemIDs); err != nil {
			return Snapshot{}, err
		}
	}
	return s, nil
}

func readItemStates(r Reader, dst map[string]string, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	for start := 0; start < len(itemIDs); start += 900 {
		end := min(start+900, len(itemIDs))
		ids := itemIDs[start:end]
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		rows, err := r.Query(`SELECT item_id, state FROM items WHERE item_id IN (`+strings.Repeat("?,", len(ids)-1)+`?)`, args...)
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				rows.Close()
				return fmt.Errorf("statepartition: %w", err)
			}
			dst[id] = state
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("statepartition: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
	}
	return nil
}

func readReceiptsForItems(r Reader, s *Snapshot, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	hasKind, err := hasColumn(r, "landings", "kind")
	if err != nil {
		return fmt.Errorf("statepartition: %w", err)
	}
	for start := 0; start < len(itemIDs); start += 900 {
		end := min(start+900, len(itemIDs))
		ids := itemIDs[start:end]
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		query := `SELECT DISTINCT item_id, result, 'final' FROM landings WHERE item_id IN (` + strings.Repeat("?,", len(ids)-1) + `?) AND result='landed'`
		if hasKind {
			query = `SELECT DISTINCT item_id, result, kind FROM landings WHERE item_id IN (` + strings.Repeat("?,", len(ids)-1) + `?) AND result='landed' AND kind='final'`
		}
		rows, err := r.Query(query, args...)
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		for rows.Next() {
			var receipt Receipt
			if err := rows.Scan(&receipt.ItemID, &receipt.Result, &receipt.Kind); err != nil {
				rows.Close()
				return fmt.Errorf("statepartition: %w", err)
			}
			s.Receipts = append(s.Receipts, receipt)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("statepartition: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
	}
	return nil
}

func readLegacyReceiptsForItems(r Reader, s *Snapshot, itemIDs []string) error {
	for start := 0; start < len(itemIDs); start += 900 {
		end := min(start+900, len(itemIDs))
		ids := itemIDs[start:end]
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		rows, err := r.Query(`SELECT DISTINCT c.item_id FROM landing_attempts a JOIN candidates c ON c.candidate_id=a.candidate_id WHERE c.item_id IN (`+strings.Repeat("?,", len(ids)-1)+`?) AND a.result='landed'`, args...)
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		for rows.Next() {
			var receipt Receipt
			if err := rows.Scan(&receipt.ItemID); err != nil {
				rows.Close()
				return fmt.Errorf("statepartition: %w", err)
			}
			receipt.Result, receipt.Kind = "landed", "final"
			s.Receipts = append(s.Receipts, receipt)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("statepartition: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
	}
	return nil
}

// readAwaitingConflictRunsForItems reads only the latest item.conflict event per named item
// via idx_events_object_kind_seq so cost scales O(active_items) instead of O(total_events).
func readAwaitingConflictRunsForItems(r Reader, dst map[string]string, itemIDs []string) error {
	for _, itemID := range itemIDs {
		if itemID == "" {
			continue
		}
		var body []byte
		err := r.QueryRow(
			`SELECT payload FROM events WHERE object_id = ? AND kind = 'item.conflict' ORDER BY seq DESC LIMIT 1`,
			itemID,
		).Scan(&body)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return fmt.Errorf("statepartition: %w", err)
		}
		recordAwaitingConflictRun(dst, itemID, body)
	}
	return nil
}

// recordAwaitingConflictRun tracks the latest item.conflict transition per item:
// status="awaiting" with a non-empty design_run_id authorizes that conflict-resolution run
// (conflict-answer@v1 or conflict-design) while the item remains blocked; any later
// non-awaiting transition clears it.
func recordAwaitingConflictRun(m map[string]string, objID string, body []byte) {
	var c struct {
		ItemID      string `json:"item_id"`
		Status      string `json:"status"`
		DesignRunID string `json:"design_run_id"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		return
	}
	itemID := c.ItemID
	if itemID == "" {
		itemID = objID
	}
	if itemID == "" {
		return
	}
	if c.Status == "awaiting" && c.DesignRunID != "" {
		m[itemID] = c.DesignRunID
	} else {
		delete(m, itemID)
	}
}

func requiredSplitPartIDs(parentID string, raw []byte) ([]string, error) {
	var st struct {
		Parts []struct {
			Label      string   `json:"label"`
			ItemID     string   `json:"item_id,omitempty"`
			Required   *bool    `json:"required"`
			ReplacedBy []string `json:"replaced_by,omitempty"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	var req []string
	for _, p := range st.Parts {
		if p.Required != nil && *p.Required && len(p.ReplacedBy) == 0 {
			if p.ItemID != "" {
				req = append(req, p.ItemID)
				continue
			}
			sum := sha256.Sum256([]byte(parentID + "\x00" + p.Label))
			req = append(req, fmt.Sprintf("item-part-%x", sum))
		}
	}
	return req, nil
}

func isLiveRunState(state string) bool {
	return state == "staged" || state == "running" || state == "stopping"
}

// attemptRunLive narrows a node_runs scan to attempts whose run is not known to have
// finished. A settle failure can leave the row `running` after its run exited; counting
// it would partition the item active and refuse clear-fault and retry for good.
func attemptRunLive(have map[string]bool) string {
	if !have["runs"] {
		return ""
	}
	return " AND NOT EXISTS (SELECT 1 FROM runs WHERE runs.run_id = node_runs.run_id AND runs.state NOT IN ('staged', 'running', 'stopping'))"
}

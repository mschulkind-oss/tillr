package pendingprojection

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Kinds is the pending-work event vocabulary projected into active_item_pending_events.
// It is deliberately data-only so the schema owner does not import the planner consumer.
var Kinds = []string{
	"drain.started", "drain.staged", "drain.node-advanced", "drain.graph-changed",
	"drain.gate-verdict", "gate.verdict", "land.landing", "run.resume",
	"drain.examination-claimed", "drain.examination-released",
	"drain.candidate", "drain.retirement", "drain.prepared-candidate", "drain.candidate-carried",
	"drain.candidate-rewrite-conflict", "drain.judge.landed", "drain.gated",
	"boundary.check", "drain.orphaned", "drain.red-cap", "drain.trunk-path-dirty",
	"drain.gate-stall", "drain.repair-held", "drain.item-fault-cleared",
	"drain.examination.owner", "drain.candidate-release-started", "drain.candidate-lane",
	"drain.candidate-assigned", "drain.candidate-staged", "drain.design-quota-refused",
	"drain.examined", "drain.candidate-discarded", "drain.candidate-regate",
}

const DDL = `
CREATE TABLE IF NOT EXISTS active_item_work (
  item_id TEXT PRIMARY KEY,
  head_seq INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS active_item_pending_events (
  seq INTEGER PRIMARY KEY,
  item_id TEXT NOT NULL,
  ts INTEGER NOT NULL,
  kind TEXT NOT NULL,
  object_type TEXT,
  object_id TEXT,
  revision INTEGER,
  payload TEXT NOT NULL,
  FOREIGN KEY (item_id) REFERENCES active_item_work(item_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS active_item_pending_events_item_seq
  ON active_item_pending_events(item_id, seq);
CREATE INDEX IF NOT EXISTS active_item_pending_events_object
  ON active_item_pending_events(object_id, seq);
`

// rebuildMarkerKey is the meta row that says this store's projection was rebuilt whole by a
// version that also catches up events from programs without the append hook. Rows written
// before that can lack such events below the recorded head, where no catch-up looks.
const rebuildMarkerKey = "pending_projection_rebuild_v2"

const terminalStates = `'landed','closed','resolved-elsewhere','completed'`

// directItemSQL is the item an events row names itself, without looking up a run. The
// history index is built on this exact expression, so a query must spell it the same way.
const directItemSQL = `COALESCE(NULLIF(json_extract(payload,'$.decision.item_id'),''),NULLIF(json_extract(payload,'$.item_id'),''),CASE WHEN object_type='item' THEN object_id END)`

// pendingRowSQL selects the events rows whose kind is projected.
var pendingRowSQL = `kind IN ('` + strings.Join(Kinds, `','`) + `') AND json_valid(payload)`

// historyIndexDDL lets one item's whole pending history be read without scanning the log.
// Backfilling an item runs inside a write transaction, where a scan would hold the lock.
var historyIndexDDL = `
CREATE INDEX IF NOT EXISTS events_pending_item ON events(` + directItemSQL + `) WHERE ` + pendingRowSQL + `;
`

func init() {
	if err := store.RegisterDDL("active-item-work", DDL+historyIndexDDL+settlementDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill("active-item-work", "active_item_work", rebuildActiveProjection); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill("active-item-work", "pending_dispatch_runs", backfillPendingDispatchRuns); err != nil {
		panic(err)
	}
	if err := store.RegisterAppendHook(projectAppend); err != nil {
		panic(err)
	}
}

var pendingKinds = func() map[string]bool {
	out := make(map[string]bool, len(Kinds))
	for _, kind := range Kinds {
		out[kind] = true
	}
	return out
}()

// Rebuild replaces both pending-work projections in the same state.db transaction.
func Rebuild(ctx context.Context, tx store.MigrationExec) error {
	if err := rebuildActiveProjection(ctx, tx); err != nil {
		return err
	}
	return backfillPendingDispatchRuns(ctx, tx)
}

func rebuildActiveProjection(ctx context.Context, tx store.MigrationExec) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM active_item_pending_events`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM active_item_work`); err != nil {
		return err
	}
	// A store whose item or run tables are not linked into this program has no active
	// items to project: the empty projection is the correct rebuild.
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('items','runs')`).Scan(&present); err != nil {
		return err
	}
	if present < 2 {
		return recordHead(ctx, tx)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO active_item_work(item_id, head_seq, updated_at)
SELECT item_id, 0, unixepoch('subsec') * 1000
FROM items INDEXED BY items_pending
WHERE state NOT IN (`+terminalStates+`)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO active_item_pending_events(seq,item_id,ts,kind,object_type,object_id,revision,payload)
SELECT e.seq, resolved.item_id, e.ts, e.kind, e.object_type, e.object_id, e.revision, e.payload
FROM events e
JOIN (
  SELECT seq, COALESCE(
    `+directItemSQL+`,
    (SELECT r.item_id FROM runs r WHERE r.run_id = json_extract(payload, '$.run_id')),
    (SELECT r.item_id FROM runs r WHERE r.run_id = object_id),
    (`+introducingItemSQL+`)
  ) AS item_id
  FROM events outside
  WHERE `+pendingRowSQL+`
) resolved ON resolved.seq = e.seq
JOIN active_item_work a ON a.item_id = resolved.item_id`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE active_item_work
SET head_seq = COALESCE((SELECT MAX(seq) FROM active_item_pending_events p WHERE p.item_id=active_item_work.item_id),0)`); err != nil {
		return err
	}
	return recordHead(ctx, tx)
}

// introducingItemSQL is the item whose own event introduced the run that the outer row
// names, for a run with no runs row. The unary + keeps the lookup on the object index.
const introducingItemSQL = `SELECT ` + directItemSQL + ` FROM events
    WHERE object_type='run' AND object_id=COALESCE(json_extract(outside.payload,'$.run_id'),outside.object_id)
      AND +json_valid(payload) AND +` + directItemSQL + ` IS NOT NULL LIMIT 1`

// recordHead stamps the source head the projection was rebuilt from, and that it was rebuilt.
func recordHead(ctx context.Context, tx store.MigrationExec) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES('projection_head_seq',(SELECT COALESCE(MAX(seq),0) FROM events)),('`+rebuildMarkerKey+`','1')
ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	return err
}

// rebuilt reports whether the store carries the rebuild marker.
func rebuilt(q querier) (bool, error) {
	var found bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM meta WHERE key=?)`, rebuildMarkerKey).Scan(&found)
	return found, err
}

// txExec runs Rebuild inside an append's transaction, whose event is what wakes subscribers.
type txExec struct{ tx *store.Tx }

func (x txExec) QueryContext(_ context.Context, query string, args ...any) (*sql.Rows, error) {
	return x.tx.Query(query, args...)
}

func (x txExec) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	return x.tx.ExecNoWake(query, args...)
}

func (x txExec) QueryRowContext(_ context.Context, query string, args ...any) *sql.Row {
	return x.tx.QueryRow(query, args...)
}

// querier is the read half shared by a write transaction and a read transaction.
type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func hasTable(q querier, name string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&n)
	return n > 0, err
}

// projectionHeadRecorded reports whether the store records a projection head at all. A store
// without one predates the projection.
func projectionHeadRecorded(q querier) (bool, error) {
	var found bool
	err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM meta WHERE key='projection_head_seq')`).Scan(&found)
	return found, err
}

// projectedHead answers the last event the projection covers, or 0 if none is recorded.
func projectedHead(q querier) (int64, error) {
	var value string
	if err := q.QueryRow(`SELECT value FROM meta WHERE key='projection_head_seq'`).Scan(&value); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, err
	}
	head, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("pendingprojection: reading projection_head_seq: %w", err)
	}
	return head, nil
}

// projectAppend projects one appended event. Programs that do not link this package append
// events without running it, so it first projects whatever they left after the recorded
// head: the head never moves past an event the projection has not seen. The first append to
// a store without the rebuild marker rebuilds the projection whole instead.
func projectAppend(tx *store.Tx, e event.Event, seq int64) error {
	healed, err := rebuilt(tx)
	if err != nil {
		return err
	}
	if !healed {
		migrated, err := hasTable(tx, "active_item_work")
		if err != nil || !migrated {
			// Migration rebuilds the whole projection when it creates the tables.
			return err
		}
		if err := Rebuild(context.Background(), txExec{tx}); err != nil {
			return fmt.Errorf("pendingprojection: rebuilding a projection from before %s: %w", rebuildMarkerKey, err)
		}
	}
	head, err := projectedHead(tx)
	if err != nil {
		return err
	}
	if head < seq-1 {
		migrated, err := hasTable(tx, "active_item_work")
		if err != nil {
			return err
		}
		if !migrated {
			// Migration rebuilds the whole projection when it creates the tables.
			return nil
		}
		if err := catchUp(tx, head, seq-1); err != nil {
			return err
		}
	}
	if err := project(tx, e, seq); err != nil {
		return err
	}
	_, err = tx.ExecNoWake(`
INSERT INTO meta(key,value) VALUES('projection_head_seq',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fmt.Sprint(seq))
	return err
}

// catchUp projects the events in (head, through] and reconciles the active set with items,
// since an unhooked writer may also have closed, reopened or created an item.
func catchUp(tx *store.Tx, head, through int64) error {
	hasItems, err := hasTable(tx, "items")
	if err != nil || !hasItems {
		return err
	}
	if _, err := tx.ExecNoWake(`DELETE FROM active_item_work WHERE EXISTS (
  SELECT 1 FROM items i WHERE i.item_id=active_item_work.item_id AND i.state IN (` + terminalStates + `))`); err != nil {
		return err
	}
	gap, err := gapEvents(tx, head, through)
	if err != nil {
		return err
	}
	for _, e := range gap {
		if err := project(tx, e, e.Seq); err != nil {
			return err
		}
	}
	missing, err := unprojectedItems(tx, nil)
	if err != nil {
		return err
	}
	for _, itemID := range missing {
		if err := activate(tx, itemID, through, time.Now().UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// project applies one event to the projection rows, without moving the recorded head.
func project(tx *store.Tx, e event.Event, seq int64) error {
	e.Seq = seq
	if err := projectDispatch(tx, e); err != nil {
		return err
	}
	itemID, err := itemForAppend(tx, e)
	if err != nil || itemID == "" {
		return err
	}
	ended, err := itemEnded(tx, itemID)
	if err != nil {
		return err
	}
	if ended {
		_, err := tx.ExecNoWake(`DELETE FROM active_item_work WHERE item_id=?`, itemID)
		return err
	}
	if err := activate(tx, itemID, seq, e.At.UnixMilli()); err != nil {
		return err
	}
	if !pendingKinds[e.Kind] {
		return nil
	}
	_, err = tx.ExecNoWake(`
INSERT OR REPLACE INTO active_item_pending_events(seq,item_id,ts,kind,object_type,object_id,revision,payload)
VALUES(?,?,?,?,?,?,?,?)`, seq, itemID, e.At.UnixMilli(), e.Kind, nullString(e.ObjectType), nullObjectID(e.ObjectID), nullRevision(e.Revision), rawPayload(e.Payload))
	return err
}

// activate moves an item's row to seq. Creating the row restores the item's history through
// seq, because closing the item deleted whatever had been projected for it.
func activate(tx *store.Tx, itemID string, seq, at int64) error {
	res, err := tx.ExecNoWake(`INSERT INTO active_item_work(item_id,head_seq,updated_at) VALUES(?,?,?) ON CONFLICT(item_id) DO NOTHING`, itemID, seq, at)
	if err != nil {
		return err
	}
	created, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if created == 0 {
		_, err := tx.ExecNoWake(`UPDATE active_item_work SET head_seq=?, updated_at=? WHERE item_id=?`, seq, at, itemID)
		return err
	}
	history, err := historySQL(tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecNoWake(`
INSERT OR REPLACE INTO active_item_pending_events(seq,item_id,ts,kind,object_type,object_id,revision,payload)
SELECT seq,?1,ts,kind,object_type,object_id,revision,payload FROM events WHERE seq IN (`+history+`)`, itemID, seq)
	return err
}

// historySQL answers the query for the seqs of item ?1's pending events through seq ?2:
// the events that name the item, then those that name only one of its runs. A run with no
// runs row belongs to the item whose event introduced it, as in itemForAppend.
func historySQL(q querier) (string, error) {
	runs := "runs"
	hasRuns, err := hasTable(q, "runs")
	if err != nil {
		return "", err
	}
	if !hasRuns {
		runs = `(SELECT NULL AS run_id, NULL AS item_id WHERE 0)`
	}
	// Each unary + keeps SQLite off an index: seeking the history index for NULL or the kind
	// index would visit other items' events, where the run indexes visit only this item's.
	// The + on own_run drops its TEXT affinity, which an expression index cannot match.
	viaRun := `+` + pendingRowSQL + ` AND +` + directItemSQL + ` IS NULL
    AND COALESCE((SELECT r.item_id FROM ` + runs + ` r WHERE r.run_id=json_extract(payload,'$.run_id')),?1)=?1`
	return `
WITH direct AS MATERIALIZED (
  SELECT seq,object_type,object_id FROM events WHERE ` + pendingRowSQL + ` AND ` + directItemSQL + `=?1
), own AS MATERIALIZED (
  SELECT r.run_id AS own_run FROM ` + runs + ` r WHERE r.item_id=?1
  UNION
  SELECT d.object_id FROM direct d WHERE d.object_type='run' AND d.object_id IS NOT NULL
    AND NOT EXISTS (SELECT 1 FROM ` + runs + ` r WHERE r.run_id=d.object_id)
), history AS (
  SELECT seq FROM direct
  UNION
  SELECT seq FROM own CROSS JOIN events ON object_id=own_run WHERE ` + viaRun + `
  UNION
  SELECT seq FROM own CROSS JOIN events ON json_extract(payload,'$.run_id')=+own_run
    WHERE json_extract(payload,'$.run_id') IS NOT NULL AND ` + viaRun + `
)
SELECT seq FROM history WHERE +seq<=?2`, nil
}

// unprojectedItems names the active items whose history the projection may not hold, limited
// to itemIDs when any are given: those with no projection row, or every active item when the
// store predates the rebuild marker. The items table must exist.
func unprojectedItems(q querier, itemIDs []string) ([]string, error) {
	healed, err := rebuilt(q)
	if err != nil {
		return nil, err
	}
	query := `SELECT i.item_id FROM items i INDEXED BY items_pending WHERE i.state NOT IN (` + terminalStates + `)`
	if healed {
		query += ` AND NOT EXISTS (SELECT 1 FROM active_item_work a WHERE a.item_id=i.item_id)`
	}
	var args []any
	if len(itemIDs) != 0 {
		query += ` AND i.item_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",") + `)`
		for _, id := range itemIDs {
			args = append(args, id)
		}
	}
	return queryStrings(q, query, args...)
}

func queryStrings(q querier, query string, args ...any) ([]string, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

func gapEvents(q querier, head, through int64) ([]event.Event, error) {
	return queryEvents(q, `SELECT seq,ts,kind,object_type,object_id,revision,payload FROM events
WHERE seq>? AND seq<=? AND `+pendingRowSQL+` ORDER BY seq`, head, through)
}

// itemEnded reports whether the item is in a terminal state. An item with no row is not.
func itemEnded(q querier, itemID string) (bool, error) {
	var state string
	err := q.QueryRow(`SELECT state FROM items WHERE item_id=?`, itemID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return terminal(state), err
}

func itemForAppend(tx querier, e event.Event) (string, error) {
	var payload map[string]json.RawMessage
	if len(e.Payload) > 0 {
		_ = json.Unmarshal(e.Payload, &payload)
	}
	jsonString := func(raw json.RawMessage) string {
		var value string
		_ = json.Unmarshal(raw, &value)
		return value
	}
	var decision map[string]json.RawMessage
	_ = json.Unmarshal(payload["decision"], &decision)
	if itemID := jsonString(decision["item_id"]); itemID != "" {
		return itemID, nil
	}
	if itemID := jsonString(payload["item_id"]); itemID != "" {
		return itemID, nil
	}
	if e.ObjectType == "item" && e.ObjectID != nil {
		return *e.ObjectID, nil
	}
	runID := jsonString(payload["run_id"])
	if runID == "" && e.ObjectType == "run" && e.ObjectID != nil {
		runID = *e.ObjectID
	}
	if runID != "" {
		var itemID string
		// A store whose run table is not linked into this program has no run to resolve
		// through it; fall through to the pending-event lookup, as Rebuild does.
		hasRuns, err := hasTable(tx, "runs")
		if err != nil {
			return "", err
		}
		if hasRuns {
			// A run may have no item; that run falls through to the pending-event lookup too.
			var runItem sql.NullString
			err := tx.QueryRow(`SELECT item_id FROM runs WHERE run_id=?`, runID).Scan(&runItem)
			if err == nil && runItem.Valid {
				return runItem.String, nil
			}
			if err != nil && err != sql.ErrNoRows {
				return "", err
			}
		}
		err = tx.QueryRow(`SELECT item_id FROM active_item_pending_events WHERE object_id=? LIMIT 1`, runID).Scan(&itemID)
		if err == nil {
			return itemID, nil
		}
		if err != sql.ErrNoRows {
			return "", err
		}
	}
	return "", nil
}

func terminal(state string) bool {
	switch state {
	case "landed", "closed", "resolved-elsewhere", "completed":
		return true
	default:
		return false
	}
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullObjectID(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullRevision(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func rawPayload(payload json.RawMessage) string {
	if len(payload) == 0 {
		return "{}"
	}
	return string(payload)
}

// ReadEvents reads the active projection and outstanding terminal work. itemIDs limits
// the result to named items; an empty set reads all work. A reader cannot write, so what
// the next hooked append will catch up is read from the log here: the history of active
// items with no row (or of all of them, before the one-time rebuild), and events appended
// since the recorded head.
func ReadEvents(r *store.Reader, itemIDs []string) ([]event.Event, error) {
	hasItems, err := hasTable(r, "items")
	if err != nil {
		return nil, err
	}
	query := `SELECT p.seq,p.ts,p.kind,p.object_type,p.object_id,p.revision,p.payload
FROM active_item_pending_events p
JOIN active_item_work a ON a.item_id=p.item_id WHERE 1=1`
	if hasItems {
		query += ` AND NOT EXISTS (SELECT 1 FROM items i WHERE i.item_id=p.item_id AND i.state IN (` + terminalStates + `))`
	}
	args := []any{}
	wanted := make(map[string]bool, len(itemIDs))
	if len(itemIDs) != 0 {
		query += ` AND p.item_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",") + `)`
		for _, id := range itemIDs {
			args = append(args, id)
			wanted[id] = true
		}
	}
	projected, err := queryEvents(r, query+` ORDER BY p.seq`, args...)
	if err != nil {
		return nil, err
	}
	if !hasItems {
		return projected, nil
	}
	head, err := projectedHead(r)
	if err != nil {
		return nil, err
	}
	recorded, err := projectionHeadRecorded(r)
	if err != nil {
		return nil, err
	}
	through, err := r.EventHeadSeq()
	if err != nil {
		return nil, err
	}
	missing, err := unprojectedItems(r, itemIDs)
	if err != nil {
		return nil, err
	}
	settling, err := terminalItems(r, wanted)
	if err != nil {
		return nil, err
	}
	late, err := itemEvents(r, append(missing, settling...), through)
	if err != nil {
		return nil, err
	}
	// Without a recorded head the gap is unknown, and reading it would fold the log from seq 0.
	// The store is then unhealed, so the history of every active item was read above.
	if recorded && head < through {
		gap, err := gapEvents(r, head, through)
		if err != nil {
			return nil, err
		}
		// Runs introduced inside the gap are not in the projection for itemForAppend to find.
		runItems := map[string]string{}
		for _, e := range gap {
			itemID, err := itemForAppend(r, e)
			if err != nil {
				return nil, err
			}
			if e.ObjectType == "run" && e.ObjectID != nil {
				if itemID == "" {
					itemID = runItems[*e.ObjectID]
				} else {
					runItems[*e.ObjectID] = itemID
				}
			}
			if itemID == "" || len(wanted) != 0 && !wanted[itemID] {
				continue
			}
			ended, err := itemEnded(r, itemID)
			if err != nil {
				return nil, err
			}
			if !ended {
				late = append(late, e)
			}
		}
	}
	if len(late) == 0 {
		return projected, nil
	}
	merged := append(projected, late...)
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].Seq < merged[j].Seq })
	out := merged[:1]
	for _, e := range merged[1:] {
		if e.Seq != out[len(out)-1].Seq {
			out = append(out, e)
		}
	}
	return out, nil
}

// ActiveItems answers the items that are not in a terminal state, projected or not.
func ActiveItems(r *store.Reader) (map[string]bool, error) {
	out := map[string]bool{}
	hasItems, err := hasTable(r, "items")
	if err != nil || !hasItems {
		return out, err
	}
	ids, err := queryStrings(r, `SELECT item_id FROM items INDEXED BY items_pending WHERE state NOT IN (`+terminalStates+`)`)
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// HasHistory reports whether the item has a pending event at or before seq.
func HasHistory(r *store.Reader, itemID string, seq int64) (bool, error) {
	history, err := historySQL(r)
	if err != nil {
		return false, err
	}
	var found bool
	err = r.QueryRow(`SELECT EXISTS (`+history+`)`, itemID, seq).Scan(&found)
	return found, err
}

func queryEvents(q querier, query string, args ...any) ([]event.Event, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []event.Event
	for rows.Next() {
		var e event.Event
		var ts int64
		var objectType, objectID sql.NullString
		var revision sql.NullInt64
		var payload string
		if err := rows.Scan(&e.Seq, &ts, &e.Kind, &objectType, &objectID, &revision, &payload); err != nil {
			return nil, err
		}
		e.At = time.UnixMilli(ts).UTC()
		if objectType.Valid {
			e.ObjectType = objectType.String
		}
		if objectID.Valid {
			value := objectID.String
			e.ObjectID = &value
		}
		if revision.Valid {
			value := revision.Int64
			e.Revision = &value
		}
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

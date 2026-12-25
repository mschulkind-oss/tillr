// Package projections maintains the state.db projections that pendingprojection does not
// own: active_item_faults (item holds and host-boundary convictions keyed by item and
// reason) and heavy_proof_summary (the singleton in-flight heavy-proof state plus a ring of
// the last DurationRingSize completed durations).
//
// Each projection is updated by a Go-side append hook in the same transaction as the event
// it describes, so a rollback takes both. Terminal items never get fault rows. Rebuild
// replaces every state.db projection from the event log in one transaction.
//
// This package imports only the standard library, event, store, and pendingprojection, so
// tools/tillr-drain/schema can link it without linking the drain loop.
package projections

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/pendingprojection"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// DurationRingSize bounds the completed heavy-proof durations kept in heavy_proof_summary.
const DurationRingSize = 50

const (
	itemFaultKind      = "drain.item-fault"
	itemFaultClearKind = "drain.item-fault-cleared"
	boundaryKind       = "boundary.check"
	heavyProgressKind  = "drain.heavy-progress"
	hostBoundaryReason = "host-boundary-violation"
)

const owner = "drain-projections"

// DDL creates the two projections owned here. heavy_proof_summary holds at most one row
// (id = 1), and durations_ms holds at most DurationRingSize integers.
const DDL = `
CREATE TABLE IF NOT EXISTS active_item_faults (
  item_id TEXT NOT NULL,
  reason TEXT NOT NULL,
  seq INTEGER NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  lane_id TEXT NOT NULL DEFAULT '',
  head_sha TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (item_id, reason)
);

CREATE TABLE IF NOT EXISTS heavy_proof_summary (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  head_seq INTEGER NOT NULL DEFAULT 0,
  in_flight INTEGER NOT NULL DEFAULT 0,
  in_flight_sha TEXT NOT NULL DEFAULT '',
  in_flight_start_ms INTEGER NOT NULL DEFAULT 0,
  last_ended_sha TEXT NOT NULL DEFAULT '',
  last_fixer_id TEXT NOT NULL DEFAULT '',
  durations_ms TEXT NOT NULL DEFAULT '[]'
);
`

func init() {
	if err := store.RegisterDDL(owner, DDL); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill(owner, "active_item_faults", backfillFaults); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill(owner, "heavy_proof_summary", backfillHeavy); err != nil {
		panic(err)
	}
	if err := store.RegisterAppendHook(projectAppend); err != nil {
		panic(err)
	}
}

// conn is the statement surface shared by a write transaction and a migration.
type conn interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

// hookConn writes without marking the transaction as a wake-hint change: these rows are
// observed through the event appended in the same transaction.
type hookConn struct{ tx *store.Tx }

func (h hookConn) Exec(query string, args ...any) (sql.Result, error) {
	return h.tx.ExecNoWake(query, args...)
}
func (h hookConn) QueryRow(query string, args ...any) *sql.Row { return h.tx.QueryRow(query, args...) }
func (h hookConn) Query(query string, args ...any) (*sql.Rows, error) {
	return h.tx.Query(query, args...)
}

// migrationConn adapts a first-writable migration's statement surface to conn.
type migrationConn struct {
	ctx context.Context
	tx  store.MigrationExec
}

func (m migrationConn) Exec(query string, args ...any) (sql.Result, error) {
	return m.tx.ExecContext(m.ctx, query, args...)
}
func (m migrationConn) QueryRow(query string, args ...any) *sql.Row {
	return m.tx.QueryRowContext(m.ctx, query, args...)
}
func (m migrationConn) Query(query string, args ...any) (*sql.Rows, error) {
	return m.tx.QueryContext(m.ctx, query, args...)
}

// Rebuild replaces all three state.db projections in the caller's transaction:
// active_item_work and active_item_pending_events through pendingprojection.Rebuild, then
// active_item_faults and heavy_proof_summary from the event log. The only meta row it
// writes is the one pendingprojection records (projection_head_seq, with its rebuild marker).
func Rebuild(ctx context.Context, tx store.MigrationExec) error {
	if err := pendingprojection.Rebuild(ctx, tx); err != nil {
		return err
	}
	c := migrationConn{ctx: ctx, tx: tx}
	if err := rebuildFaults(c); err != nil {
		return err
	}
	return rebuildHeavy(c)
}

func backfillFaults(ctx context.Context, tx store.MigrationExec) error {
	return rebuildFaults(migrationConn{ctx: ctx, tx: tx})
}

func backfillHeavy(ctx context.Context, tx store.MigrationExec) error {
	return rebuildHeavy(migrationConn{ctx: ctx, tx: tx})
}

func rebuildFaults(c conn) error {
	if _, err := c.Exec(`DELETE FROM active_item_faults`); err != nil {
		return err
	}
	events, err := queryEvents(c, `SELECT seq,ts,kind,object_type,object_id,revision,payload FROM events
WHERE kind IN (?,?) OR (kind=? AND json_valid(payload) AND json_extract(payload,'$.clean')=0)
ORDER BY seq`, itemFaultKind, itemFaultClearKind, boundaryKind)
	if err != nil {
		return err
	}
	for _, e := range events {
		if err := applyFault(c, e, e.Seq); err != nil {
			return err
		}
	}
	return nil
}

func rebuildHeavy(c conn) error {
	if _, err := c.Exec(`DELETE FROM heavy_proof_summary`); err != nil {
		return err
	}
	if _, err := c.Exec(`INSERT INTO heavy_proof_summary(id) VALUES(1)`); err != nil {
		return err
	}
	events, err := queryEvents(c, `SELECT seq,ts,kind,object_type,object_id,revision,payload FROM events
WHERE kind=? ORDER BY seq`, heavyProgressKind)
	if err != nil {
		return err
	}
	for _, e := range events {
		if err := applyHeavy(c, e, e.Seq); err != nil {
			return err
		}
	}
	return nil
}

// projectAppend is the append hook. It runs in the transaction of the event it projects.
func projectAppend(tx *store.Tx, e event.Event, seq int64) error {
	c := hookConn{tx: tx}
	switch e.Kind {
	case itemFaultKind, itemFaultClearKind, boundaryKind:
		return applyFault(c, e, seq)
	case heavyProgressKind:
		return applyHeavy(c, e, seq)
	}
	// An event that names an item is the only way an item's terminal state reaches the
	// faults projection without a fault event, so evict that item's rows here.
	if e.ObjectType == "item" && e.ObjectID != nil {
		terminal, err := itemTerminal(c, *e.ObjectID)
		if err != nil {
			return err
		}
		if terminal {
			_, err := c.Exec(`DELETE FROM active_item_faults WHERE item_id=?`, *e.ObjectID)
			return err
		}
	}
	return nil
}

// holdPayload is the subset of a drain.item-fault payload (and each boundary run) the
// projection reads.
type holdPayload struct {
	ItemID  string `json:"item_id"`
	RunID   string `json:"run_id"`
	LaneID  string `json:"lane_id"`
	HeadSHA string `json:"head_sha"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail"`
}

// applyFault applies one fault-related event. Payloads that do not decode are skipped
// rather than failing the append that wrote them, so one bad event cannot block the drain.
func applyFault(c conn, e event.Event, seq int64) error {
	switch e.Kind {
	case itemFaultKind:
		var h holdPayload
		if json.Unmarshal(e.Payload, &h) != nil {
			return nil
		}
		return putFault(c, h, seq)
	case boundaryKind:
		var b struct {
			Clean          bool          `json:"clean"`
			Runs           []holdPayload `json:"runs"`
			FirstViolation *struct {
				Kind   string `json:"kind"`
				Target string `json:"target"`
				Detail string `json:"detail"`
			} `json:"first_violation"`
		}
		if json.Unmarshal(e.Payload, &b) != nil || b.Clean {
			return nil
		}
		detail := "stored boundary conviction"
		if b.FirstViolation != nil {
			detail = b.FirstViolation.Kind + ": " + b.FirstViolation.Target + ": " + b.FirstViolation.Detail
		}
		for _, run := range b.Runs {
			run.Reason, run.Detail = hostBoundaryReason, detail
			if err := putFault(c, run, seq); err != nil {
				return err
			}
		}
		return nil
	case itemFaultClearKind:
		var cleared holdPayload
		if json.Unmarshal(e.Payload, &cleared) != nil || e.ObjectID == nil {
			return nil
		}
		_, err := c.Exec(`DELETE FROM active_item_faults WHERE item_id=? AND reason=?`, *e.ObjectID, cleared.Reason)
		return err
	}
	return nil
}

// putFault records a hold for its item and reason, unless the item is terminal. A terminal
// item keeps no fault rows, and one that was never terminal gets none after it ends.
func putFault(c conn, h holdPayload, seq int64) error {
	if h.ItemID == "" {
		return nil
	}
	terminal, err := itemTerminal(c, h.ItemID)
	if err != nil {
		return err
	}
	if terminal {
		_, err := c.Exec(`DELETE FROM active_item_faults WHERE item_id=?`, h.ItemID)
		return err
	}
	_, err = c.Exec(`INSERT INTO active_item_faults(item_id,reason,seq,run_id,lane_id,head_sha,detail)
VALUES(?,?,?,?,?,?,?)
ON CONFLICT(item_id,reason) DO UPDATE SET seq=excluded.seq, run_id=excluded.run_id,
  lane_id=excluded.lane_id, head_sha=excluded.head_sha, detail=excluded.detail`,
		h.ItemID, h.Reason, seq, h.RunID, h.LaneID, h.HeadSHA, h.Detail)
	return err
}

// heavyState is the heavy_proof_summary row as the hook reads and writes it.
type heavyState struct {
	inFlight        bool
	inFlightSHA     string
	inFlightStartMS int64
	lastEndedSHA    string
	lastFixerID     string
	durations       []int64
}

// applyHeavy applies one drain.heavy-progress event. It mirrors the legacy fold in the
// control room: started and progress set the in-flight tip, ended closes it and records a
// duration when the ended tip matches the in-flight tip. The row's head_seq advances for
// every progress event, including undecodable ones, so readers can tell a current summary.
func applyHeavy(c conn, e event.Event, seq int64) error {
	var p struct {
		Phase   string `json:"phase"`
		TipSHA  string `json:"tip_sha"`
		FixerID string `json:"fixer_id"`
	}
	if json.Unmarshal(e.Payload, &p) != nil {
		_, err := c.Exec(`UPDATE heavy_proof_summary SET head_seq=? WHERE id=1`, seq)
		return err
	}
	if _, err := c.Exec(`INSERT OR IGNORE INTO heavy_proof_summary(id) VALUES(1)`); err != nil {
		return err
	}
	s, err := loadHeavy(c)
	if err != nil {
		return err
	}
	ts := e.At.UnixMilli()
	switch p.Phase {
	case "started":
		if p.TipSHA != "" && ts > 0 {
			s.inFlight, s.inFlightSHA, s.inFlightStartMS = true, p.TipSHA, ts
		}
	case "progress":
		if p.TipSHA != "" {
			if s.inFlightSHA != p.TipSHA {
				s.inFlightSHA, s.inFlightStartMS = p.TipSHA, 0
				if ts > 0 {
					s.inFlightStartMS = ts
				}
			}
			s.inFlight = true
		}
	case "ended":
		s.inFlight = false
		if p.TipSHA != "" {
			s.lastEndedSHA = p.TipSHA
			if s.inFlightSHA == p.TipSHA && s.inFlightStartMS > 0 && ts >= s.inFlightStartMS {
				s.durations = append(s.durations, ts-s.inFlightStartMS)
				if len(s.durations) > DurationRingSize {
					s.durations = s.durations[len(s.durations)-DurationRingSize:]
				}
			}
		}
		s.inFlightSHA, s.inFlightStartMS = "", 0
	}
	if p.FixerID != "" {
		s.lastFixerID = p.FixerID
	}
	return saveHeavy(c, s, seq)
}

func loadHeavy(c conn) (heavyState, error) {
	var s heavyState
	var inFlight int
	var durations string
	err := c.QueryRow(`SELECT in_flight,in_flight_sha,in_flight_start_ms,last_ended_sha,last_fixer_id,durations_ms
FROM heavy_proof_summary WHERE id=1`).Scan(&inFlight, &s.inFlightSHA, &s.inFlightStartMS, &s.lastEndedSHA, &s.lastFixerID, &durations)
	if err != nil {
		return s, fmt.Errorf("projections: reading heavy_proof_summary: %w", err)
	}
	s.inFlight = inFlight != 0
	if err := json.Unmarshal([]byte(durations), &s.durations); err != nil {
		return s, fmt.Errorf("projections: decoding heavy_proof_summary durations: %w", err)
	}
	return s, nil
}

func saveHeavy(c conn, s heavyState, seq int64) error {
	durations, err := json.Marshal(s.durations)
	if err != nil {
		return err
	}
	inFlight := 0
	if s.inFlight {
		inFlight = 1
	}
	_, err = c.Exec(`UPDATE heavy_proof_summary SET head_seq=?, in_flight=?, in_flight_sha=?, in_flight_start_ms=?,
  last_ended_sha=?, last_fixer_id=?, durations_ms=? WHERE id=1`,
		seq, inFlight, s.inFlightSHA, s.inFlightStartMS, s.lastEndedSHA, s.lastFixerID, string(durations))
	return err
}

// itemTerminal reports whether the item is in a terminal state. An item with no row, or a
// store with no items table, is not terminal.
func itemTerminal(c conn, itemID string) (bool, error) {
	var state string
	err := c.QueryRow(`SELECT state FROM items WHERE item_id=?`, itemID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) || isNoSuchTable(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	switch state {
	case "landed", "closed", "resolved-elsewhere", "completed":
		return true, nil
	}
	return false, nil
}

func isNoSuchTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// queryEvents reads event rows for a rebuild or backfill.
func queryEvents(c conn, query string, args ...any) ([]event.Event, error) {
	rows, err := c.Query(query, args...)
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
		e.ObjectType = objectType.String
		if objectID.Valid {
			v := objectID.String
			e.ObjectID = &v
		}
		if revision.Valid {
			v := revision.Int64
			e.Revision = &v
		}
		e.Payload = json.RawMessage(payload)
		out = append(out, e)
	}
	return out, rows.Err()
}

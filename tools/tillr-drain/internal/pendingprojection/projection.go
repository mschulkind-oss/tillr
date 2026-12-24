package pendingprojection

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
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

func init() {
	if err := store.RegisterDDL("active-item-work", DDL); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill("active-item-work", "active_item_work", Rebuild); err != nil {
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

// Rebuild deterministically replaces the active pending-work projection and records
// the source head in the same state.db transaction.
func Rebuild(ctx context.Context, tx store.MigrationExec) error {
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
FROM items
WHERE state NOT IN ('landed','closed','resolved-elsewhere','completed')`); err != nil {
		return err
	}
	args := make([]any, len(Kinds))
	for i := range Kinds {
		args[i] = Kinds[i]
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(Kinds)), ",")
	if _, err := tx.ExecContext(ctx, `
INSERT INTO active_item_pending_events(seq,item_id,ts,kind,object_type,object_id,revision,payload)
SELECT e.seq, resolved.item_id, e.ts, e.kind, e.object_type, e.object_id, e.revision, e.payload
FROM events e
JOIN (
  SELECT seq, COALESCE(
    json_extract(payload, '$.decision.item_id'),
    json_extract(payload, '$.item_id'),
    CASE WHEN object_type = 'item' THEN object_id END,
    (SELECT r.item_id FROM runs r WHERE r.run_id = COALESCE(object_id, json_extract(payload, '$.run_id')) LIMIT 1)
  ) AS item_id
  FROM events
  WHERE json_valid(payload) AND kind IN (`+placeholders+`)
) resolved ON resolved.seq = e.seq
JOIN active_item_work a ON a.item_id = resolved.item_id`, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE active_item_work
SET head_seq = COALESCE((SELECT MAX(seq) FROM active_item_pending_events p WHERE p.item_id=active_item_work.item_id),0)`); err != nil {
		return err
	}
	return recordHead(ctx, tx)
}

// recordHead stamps the source head the projection was rebuilt from.
func recordHead(ctx context.Context, tx store.MigrationExec) error {
	_, err := tx.ExecContext(ctx, `
INSERT INTO meta(key,value) VALUES('projection_head_seq',(SELECT COALESCE(MAX(seq),0) FROM events))
ON CONFLICT(key) DO UPDATE SET value=excluded.value`)
	return err
}

func projectAppend(tx *store.Tx, e event.Event, seq int64) error {
	itemID, err := itemForAppend(tx, e)
	if err != nil {
		return err
	}
	if itemID != "" {
		var state string
		err = tx.QueryRow(`SELECT state FROM items WHERE item_id=?`, itemID).Scan(&state)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil && terminal(state) {
			if _, err := tx.ExecNoWake(`DELETE FROM active_item_work WHERE item_id=?`, itemID); err != nil {
				return err
			}
			itemID = ""
		} else {
			if _, err := tx.ExecNoWake(`
INSERT INTO active_item_work(item_id,head_seq,updated_at) VALUES(?,?,?)
ON CONFLICT(item_id) DO UPDATE SET head_seq=excluded.head_seq, updated_at=excluded.updated_at`, itemID, seq, e.At.UnixMilli()); err != nil {
				return err
			}
		}
	}
	if itemID != "" && pendingKinds[e.Kind] {
		if _, err := tx.ExecNoWake(`
INSERT OR REPLACE INTO active_item_pending_events(seq,item_id,ts,kind,object_type,object_id,revision,payload)
VALUES(?,?,?,?,?,?,?,?)`, seq, itemID, e.At.UnixMilli(), e.Kind, nullString(e.ObjectType), nullObjectID(e.ObjectID), nullRevision(e.Revision), rawPayload(e.Payload)); err != nil {
			return err
		}
	}
	_, err = tx.ExecNoWake(`
INSERT INTO meta(key,value) VALUES('projection_head_seq',?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fmt.Sprint(seq))
	return err
}

func itemForAppend(tx *store.Tx, e event.Event) (string, error) {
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
		var hasRuns int
		if err := tx.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='runs'`).Scan(&hasRuns); err != nil {
			return "", err
		}
		if hasRuns > 0 {
			err := tx.QueryRow(`SELECT item_id FROM runs WHERE run_id=?`, runID).Scan(&itemID)
			if err == nil {
				return itemID, nil
			}
			if err != sql.ErrNoRows {
				return "", err
			}
		}
		err := tx.QueryRow(`SELECT item_id FROM active_item_pending_events WHERE object_id=? LIMIT 1`, runID).Scan(&itemID)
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

// ReadEvents reads only the bounded active projection. itemIDs limits the result to
// the planner's active item set; an empty set is the complete active projection.
func ReadEvents(r *store.Reader, itemIDs []string) ([]event.Event, error) {
	const columns = `SELECT p.seq,p.ts,p.kind,p.object_type,p.object_id,p.revision,p.payload
FROM active_item_pending_events p
JOIN active_item_work a ON a.item_id=p.item_id`
	query := columns
	args := []any{}
	if len(itemIDs) != 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
		query += ` WHERE p.item_id IN (` + placeholders + `)`
		args = make([]any, len(itemIDs))
		for i := range itemIDs {
			args[i] = itemIDs[i]
		}
	}
	rows, err := r.Query(query+` ORDER BY p.seq`, args...)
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

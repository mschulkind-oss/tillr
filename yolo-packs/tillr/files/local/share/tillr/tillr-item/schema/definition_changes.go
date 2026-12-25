package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	AddKind             = "item.add"
	UpdateKind          = "item.update"
	definitionChangeDDL = `
CREATE TABLE IF NOT EXISTS item_definition_changes (
  item_id TEXT PRIMARY KEY,
  head_seq INTEGER NOT NULL,
  definition TEXT,
  change_at INTEGER NOT NULL,
  change_seq INTEGER NOT NULL
) WITHOUT ROWID;
-- Compaction may remove item snapshots. Do not trust a projection of the
-- old history even if its latest event survived.
CREATE TRIGGER IF NOT EXISTS item_definition_changes_prune AFTER DELETE ON events
WHEN OLD.kind IN ('` + AddKind + `','` + UpdateKind + `') BEGIN
  DELETE FROM item_definition_changes WHERE item_id = OLD.object_id;
END;`
	definitionHistorySQL = `SELECT object_id, seq, ts, kind, payload FROM events
WHERE object_id IN (SELECT value FROM json_each(?)) AND kind IN ('` + AddKind + `','` + UpdateKind + `') ORDER BY seq`
	saveDefinitionChangeSQL = `INSERT INTO item_definition_changes(item_id,head_seq,definition,change_at,change_seq)
VALUES (?,?,?,?,?) ON CONFLICT(item_id) DO UPDATE SET
head_seq=excluded.head_seq, definition=excluded.definition, change_at=excluded.change_at, change_seq=excluded.change_seq`
)

func init() {
	const owner = "item-definition-changes"
	if err := store.RegisterDDL(owner, definitionChangeDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterTableBackfill(owner, "item_definition_changes", backfillDefinitionChanges); err != nil {
		panic(err)
	}
	if err := store.RegisterAppendHook(projectDefinitionChange); err != nil {
		panic(err)
	}
}

// DefinitionChange is the most recent substantive change by (event timestamp, sequence).
// A new item, a rerank, and a state-only update do not change its definition.
type DefinitionChange struct{ AtMS, Seq int64 }

type definitionChangeState struct {
	head       int64
	definition *itemDefinition
	change     DefinitionChange
}

func (s *definitionChangeState) observe(seq, at int64, kind string, raw []byte) {
	s.head = seq
	var next itemDefinition
	if err := json.Unmarshal(raw, &next); err != nil {
		return
	}
	if kind == UpdateKind && s.definition != nil && !equalItemDefinitions(*s.definition, next) &&
		(at > s.change.AtMS || (at == s.change.AtMS && seq > s.change.Seq)) {
		s.change = DefinitionChange{AtMS: at, Seq: seq}
	}
	s.definition = &next
}

func (s definitionChangeState) args(id string) ([]any, error) {
	var value any
	if s.definition != nil {
		encoded, err := json.Marshal(s.definition)
		if err != nil {
			return nil, err
		}
		value = string(encoded)
	}
	return []any{id, s.head, value, s.change.AtMS, s.change.Seq}, nil
}

func foldDefinitionChanges(rows *sql.Rows, states map[string]definitionChangeState) (int64, error) {
	defer rows.Close()
	var last int64
	for rows.Next() {
		var id, kind string
		var seq, at int64
		var raw []byte
		if err := rows.Scan(&id, &seq, &at, &kind, &raw); err != nil {
			return 0, err
		}
		last = seq
		state := states[id]
		state.observe(seq, at, kind, raw)
		states[id] = state
	}
	return last, rows.Err()
}

func backfillDefinitionChanges(ctx context.Context, tx store.MigrationExec) error {
	states := map[string]definitionChangeState{}
	var after int64
	for {
		// Merge narrow index entries first; do not sort all historical payloads.
		rows, err := tx.QueryContext(ctx, `SELECT e.object_id,e.seq,e.ts,e.kind,e.payload FROM (
SELECT seq FROM events WHERE kind='`+AddKind+`' AND seq>?1 AND object_id IS NOT NULL
UNION ALL
SELECT seq FROM events WHERE kind='`+UpdateKind+`' AND seq>?1 AND object_id IS NOT NULL
ORDER BY seq LIMIT 512) batch JOIN events e ON e.seq=batch.seq ORDER BY batch.seq`, after)
		if err != nil {
			return err
		}
		next, err := foldDefinitionChanges(rows, states)
		if err != nil {
			return err
		}
		if next == 0 {
			break
		}
		after = next
	}
	for id, state := range states {
		args, err := state.args(id)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, saveDefinitionChangeSQL, args...); err != nil {
			return err
		}
	}
	return nil
}

func projectDefinitionChange(tx *store.Tx, e event.Event, seq int64) error {
	if (e.Kind != AddKind && e.Kind != UpdateKind) || e.ObjectID == nil {
		return nil
	}
	id := *e.ObjectID
	r := tx.Reader()
	var state definitionChangeState
	var definition sql.NullString
	var previous int64
	err := r.QueryRow(`SELECT COALESCE(p.head_seq,0),p.definition,COALESCE(p.change_at,0),COALESCE(p.change_seq,0),
MAX(COALESCE((SELECT MAX(seq) FROM events WHERE object_id=?1 AND kind='`+AddKind+`' AND seq<?2),0),
    COALESCE((SELECT MAX(seq) FROM events WHERE object_id=?1 AND kind='`+UpdateKind+`' AND seq<?2),0))
FROM (SELECT ?1 AS item_id) i LEFT JOIN item_definition_changes p USING(item_id)`, id, seq).Scan(&state.head, &definition, &state.change.AtMS, &state.change.Seq, &previous)
	if err != nil {
		// A writable open without migration can still append to a legacy store.
		if strings.Contains(err.Error(), "no such table: item_definition_changes") {
			return nil
		}
		return err
	}
	if state.head != previous {
		// An older writer or a compacted history left this item unprojected.
		ids, err := json.Marshal([]string{id})
		if err != nil {
			return err
		}
		rows, err := r.Query(definitionHistorySQL, string(ids))
		if err != nil {
			return err
		}
		states := map[string]definitionChangeState{}
		if _, err := foldDefinitionChanges(rows, states); err != nil {
			return err
		}
		state = states[id]
	} else {
		if definition.Valid {
			if err := json.Unmarshal([]byte(definition.String), &state.definition); err != nil {
				return err
			}
		}
		payload := e.Payload
		if payload == nil {
			payload = json.RawMessage(`{}`)
		}
		state.observe(seq, e.At.UnixMilli(), e.Kind, payload)
	}
	args, err := state.args(id)
	if err != nil {
		return err
	}
	_, err = tx.ExecNoWake(saveDefinitionChangeSQL, args...)
	return err
}

const readDefinitionChangesSQL = `SELECT i.value, COALESCE(p.change_at,0), COALESCE(p.change_seq,0), COALESCE(p.head_seq,0),
MAX(COALESCE((SELECT MAX(seq) FROM events WHERE object_id=i.value AND kind='` + AddKind + `'),0),
    COALESCE((SELECT MAX(seq) FROM events WHERE object_id=i.value AND kind='` + UpdateKind + `'),0))
FROM json_each(?) i LEFT JOIN item_definition_changes p ON p.item_id=i.value`

// ReadDefinitionChanges looks up definition boundaries for the given item IDs.
// The indexed heads detect events written without the projection hook.
func ReadDefinitionChanges(r *store.Reader, itemIDs []string) (map[string]DefinitionChange, error) {
	out := map[string]DefinitionChange{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	idsJSON, err := json.Marshal(itemIDs)
	if err != nil {
		return nil, err
	}
	var present bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='item_definition_changes')`).Scan(&present); err != nil {
		return nil, err
	}
	if present {
		rows, err := r.Query(readDefinitionChangesSQL, string(idsJSON))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var missing []string
		for rows.Next() {
			var id string
			var change DefinitionChange
			var head, latest int64
			if err := rows.Scan(&id, &change.AtMS, &change.Seq, &head, &latest); err != nil {
				return nil, err
			}
			if head != latest {
				missing = append(missing, id)
			} else if change.Seq != 0 {
				out[id] = change
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			return out, nil
		}
		idsJSON, err = json.Marshal(missing)
		if err != nil {
			return nil, err
		}
	}
	rows, err := r.Query(definitionHistorySQL, string(idsJSON))
	if err != nil {
		return nil, err
	}
	states := map[string]definitionChangeState{}
	if _, err := foldDefinitionChanges(rows, states); err != nil {
		return nil, err
	}
	for id, state := range states {
		if state.change.Seq != 0 {
			out[id] = state.change
		}
	}
	return out, nil
}

type definitionBool bool

func (b *definitionBool) UnmarshalJSON(raw []byte) error {
	switch string(raw) {
	case "true", "1":
		*b = true
	case "false", "0", "null", "":
		*b = false
	default:
		return fmt.Errorf("invalid boolean %q", raw)
	}
	return nil
}

type definitionCriterion struct {
	ID         string `json:"criterion_id"`
	Text       string `json:"text"`
	ClaimClass string `json:"claim_class"`
	LiveCheck  string `json:"live_check"`
}

type itemDefinition struct {
	Title       string                `json:"title"`
	BodyRef     string                `json:"body_ref"`
	Task        string                `json:"task"`
	DesignDoc   string                `json:"design_doc"`
	Seat        string                `json:"seat"`
	Express     definitionBool        `json:"express"`
	Exclusive   definitionBool        `json:"exclusive"`
	TrunkRepair definitionBool        `json:"trunk_repair"`
	JudgeMode   string                `json:"judge_mode"`
	Workflow    string                `json:"workflow"`
	Prose       string                `json:"prose"`
	BlockedBy   []string              `json:"blocked_by"`
	Criteria    []definitionCriterion `json:"criteria"`
}

func equalItemDefinitions(a, b itemDefinition) bool {
	return a.Title == b.Title && a.BodyRef == b.BodyRef && a.Task == b.Task &&
		a.DesignDoc == b.DesignDoc && a.Seat == b.Seat && a.Express == b.Express &&
		a.Exclusive == b.Exclusive && a.TrunkRepair == b.TrunkRepair &&
		a.JudgeMode == b.JudgeMode && a.Workflow == b.Workflow && a.Prose == b.Prose &&
		slices.Equal(a.BlockedBy, b.BlockedBy) && slices.Equal(a.Criteria, b.Criteria)
}

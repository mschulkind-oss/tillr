// Architecture and invariants: docs/design/tillr-outside-condition-holds.md Section 2 and Section 3
package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The three events an outside condition's waits write (D-OC1). They are listed in
// tools/tillr/eventcontract/contract.json.
const (
	// ConditionWaitAddedKind is appended when an item starts waiting on a condition.
	ConditionWaitAddedKind = "item.condition-wait.added"
	// ConditionWaitDroppedKind is appended when an item stops waiting on a condition.
	ConditionWaitDroppedKind = "item.condition-wait.dropped"
	// ConditionClearedKind is appended once per condition answer, naming every released item.
	ConditionClearedKind = "condition.cleared"
	// ConditionTriagedKind is appended when a condition awaiting triage is confirmed or
	// renamed onto another key (D-OC1, D-OC2).
	ConditionTriagedKind = "condition.triaged"
)

// The record kinds the condition faces answer.
const (
	ConditionWaitRecordKind   = "item.condition-wait"
	ConditionAnswerRecordKind = "condition.answer"
	ConditionTriageRecordKind = "condition.triage"
)

// The triage status of an outside condition: ” is confirmed; the others await a settlement
// by the triage seat, or by whale or owner after escalation (D-OC1).
const (
	ConditionTriagePending        = "pending"
	ConditionTriageEscalatedWhale = "escalated-whale"
	ConditionTriageEscalatedOwner = "escalated-owner"
)

// The four sources of an item_condition_waits row (D-OC2).
const (
	ConditionSourceRequest        = "request"
	ConditionSourcePlan           = "plan"
	ConditionSourceHand           = "hand"
	ConditionSourceWorkerObstacle = "worker-obstacle"
)

// How a condition wait ended, as item.condition-wait.dropped records it.
const (
	ConditionViaAnswer   = "answer"
	ConditionViaProbe    = "probe"
	ConditionViaHand     = "hand"
	ConditionViaPlanSync = "plan-sync"
	// ConditionViaClose is a wait removed because its item reached a terminal state.
	ConditionViaClose = "close"
	// ConditionViaTriageRename is a wait moved onto another key by a triage rename.
	ConditionViaTriageRename = "triage-rename"
)

// maxConditionKeyRunes bounds a condition key (D-OC1).
const maxConditionKeyRunes = 64

const conditionWaitsDDL = `CREATE TABLE IF NOT EXISTS item_condition_waits (
	item_id       TEXT NOT NULL,
	condition_key TEXT NOT NULL,
	reason        TEXT NOT NULL DEFAULT '',
	source        TEXT NOT NULL CHECK (source IN ('request', 'plan', 'hand', 'worker-obstacle')),
	held_run_id   TEXT NOT NULL DEFAULT '',
	created_at    TEXT NOT NULL,
	PRIMARY KEY (item_id, condition_key)
)`

const outsideConditionsDDL = `CREATE TABLE IF NOT EXISTS outside_conditions (
	condition_key     TEXT PRIMARY KEY,
	label             TEXT NOT NULL,
	triage_status     TEXT NOT NULL DEFAULT '',
	probe_declared    INTEGER NOT NULL DEFAULT 0,
	last_probe_status TEXT NOT NULL DEFAULT '',
	last_probe_at     TEXT NOT NULL DEFAULT '',
	last_probe_detail TEXT NOT NULL DEFAULT '',
	cleared_epoch     INTEGER NOT NULL DEFAULT 0,
	cleared_by        TEXT NOT NULL DEFAULT '',
	cleared_reason    TEXT NOT NULL DEFAULT '',
	cleared_at        TEXT NOT NULL DEFAULT '',
	created_at        TEXT NOT NULL
)`

func init() {
	if err := store.RegisterDDL("outside-conditions", outsideConditionsDDL); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("item-condition-waits", conditionWaitsDDL); err != nil {
		panic(err)
	}
	// A store created before oc5 gains the column on its next migrated open.
	if err := store.RegisterColumn("outside-conditions", "outside_conditions", "triage_status", "TEXT NOT NULL DEFAULT ''"); err != nil {
		panic(err)
	}
	for _, kind := range []string{ConditionWaitAddedKind, ConditionWaitDroppedKind, ConditionClearedKind, ConditionTriagedKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
}

var conditionKeyShape = regexp.MustCompile(`^[a-z0-9][a-z0-9 _./:-]*$`)

// NormalizeConditionKey turns a condition name into its canonical key and display label
// (D-OC1). The label is the name with outer whitespace trimmed and inner runs of spaces
// collapsed to one; the key is that label lowercased. A key is 1..64 runes matching
// ^[a-z0-9][a-z0-9 _./:-]*$, with no `#`, `*`, newline or tab, and never the reserved
// `item:` prefix, so it cannot collide with an item waiter or a `<doc>#<OQ>` reference.
func NormalizeConditionKey(raw string) (key, label string, err error) {
	if strings.ContainsAny(raw, "\r\n\t") {
		return "", "", Usagef("a condition name must not contain a newline or a tab")
	}
	if strings.ContainsAny(raw, "#*") {
		return "", "", Usagef("a condition name must not contain `#` or `*`: %q", raw)
	}
	label = strings.Join(strings.Fields(strings.ReplaceAll(raw, " ", " ")), " ")
	if label == "" {
		return "", "", Usagef("a condition name must not be empty")
	}
	if n := utf8.RuneCountInString(label); n > maxConditionKeyRunes {
		return "", "", Usagef("a condition name is at most %d characters, got %d", maxConditionKeyRunes, n)
	}
	key = lowerASCII(label)
	if strings.HasPrefix(key, "item:") {
		return "", "", Usagef("a condition name must not start with the reserved prefix `item:`: %q", raw)
	}
	if !conditionKeyShape.MatchString(key) {
		return "", "", Usagef("a condition name is lowercase ASCII letters, digits, spaces and _ . / : -, starting with a letter or digit: %q", raw)
	}
	return key, label, nil
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// ConditionWait is one active row of item_condition_waits.
type ConditionWait struct {
	ItemID       string
	ConditionKey string
	Label        string
	Reason       string
	Source       string
	HeldRunID    string
	CreatedAt    string
}

// ReadConditionWaits returns every active condition wait, grouped by item and ordered by
// condition key within an item. A store without the tables answers empty.
func ReadConditionWaits(r *store.Reader) (map[string][]ConditionWait, error) {
	out := map[string][]ConditionWait{}
	have, err := hasConditionTables(r)
	if err != nil || !have {
		return out, err
	}
	rows, err := r.Query(`SELECT w.item_id, w.condition_key, COALESCE(c.label, w.condition_key), w.reason, w.source, w.held_run_id, w.created_at
		FROM item_condition_waits w LEFT JOIN outside_conditions c USING(condition_key)
		ORDER BY w.item_id, w.condition_key`)
	if err != nil {
		return nil, Internalf("reading condition waits: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var w ConditionWait
		if err := rows.Scan(&w.ItemID, &w.ConditionKey, &w.Label, &w.Reason, &w.Source, &w.HeldRunID, &w.CreatedAt); err != nil {
			return nil, Internalf("reading condition waits: %v", err)
		}
		out[w.ItemID] = append(out[w.ItemID], w)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading condition waits: %v", err)
	}
	return out, nil
}

// ActiveConditionKeys lists the condition keys at least one item waits on, sorted.
func ActiveConditionKeys(r *store.Reader) ([]string, error) {
	have, err := hasConditionTables(r)
	if err != nil || !have {
		return nil, err
	}
	rows, err := r.Query(`SELECT DISTINCT condition_key FROM item_condition_waits ORDER BY condition_key`)
	if err != nil {
		return nil, Internalf("reading active conditions: %v", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, Internalf("reading active conditions: %v", err)
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func hasConditionTables(r *store.Reader) (bool, error) {
	var n int
	if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('item_condition_waits','outside_conditions')`).Scan(&n); err != nil {
		return false, Internalf("checking the condition tables: %v", err)
	}
	return n == 2, nil
}

// WaitConditionRequest is one item's wait on one outside condition.
type WaitConditionRequest struct {
	ItemID    string
	Condition string
	// Label is the display label to record for the condition; empty derives it from Condition.
	Label  string
	Reason string
	// Source is one of the ConditionSource* values; empty means hand.
	Source string
	// HeldRunID is the finished run a worker obstacle stopped on, if any.
	HeldRunID string
	// TriageStatus is '' (a confirmed condition) or one of the ConditionTriage* statuses
	// for a worker-proposed key that is not yet confirmed.
	TriageStatus string
	By           string
	At           time.Time
}

// validTriageStatus reports whether s is a status a wait may request.
func validTriageStatus(s string) bool {
	switch s {
	case "", ConditionTriagePending, ConditionTriageEscalatedWhale, ConditionTriageEscalatedOwner:
		return true
	}
	return false
}

// resolveTriageStatus applies the triage rules of one wait to its key: cur is the stored
// status, want the requested one, and waiters the number of active waits on the key
// (counting the item being written, if it already waits). A key nobody waits on takes the
// requested status. A confirmed wait clears an untriaged key. A confirmed key stays
// confirmed, and an untriaged key keeps its status when another untriaged wait arrives.
func resolveTriageStatus(cur, want string, waiters int) string {
	switch {
	case waiters == 0:
		return want
	case want == "":
		return ""
	case cur == "":
		return ""
	default:
		return cur
	}
}

// WaitCondition records, in the caller's transaction, that an open item waits on a named
// outside condition. The item stays in its ready state: a wait never writes
// items.state = 'blocked', so one item can wait on two conditions at once. A hand wait
// on an item that is `blocked` re-points it: the item returns to ready and its latest
// finished run is recorded as held_run_id, so the answer acquits that run.
func WaitCondition(ctx context.Context, tx *store.Tx, req WaitConditionRequest) (record.Envelope, error) {
	key, label, err := NormalizeConditionKey(req.Condition)
	if err != nil {
		return record.Envelope{}, err
	}
	if declared := strings.TrimSpace(req.Label); declared != "" {
		label = declared
	}
	if !validTriageStatus(req.TriageStatus) {
		return record.Envelope{}, Usagef("unknown triage status %q for condition %q", req.TriageStatus, key)
	}
	source := req.Source
	if source == "" {
		source = ConditionSourceHand
	}
	if source != ConditionSourceRequest && source != ConditionSourcePlan && source != ConditionSourceHand && source != ConditionSourceWorkerObstacle {
		return record.Envelope{}, Usagef("unknown condition wait source %q", source)
	}
	at := req.At
	if at.IsZero() {
		at = time.Now()
	}
	p, _, err := readStoredItem(tx.Reader(), req.ItemID)
	if err != nil {
		if exists, e := itemExists(ctx, tx.Reader(), req.ItemID); e == nil && !exists {
			return record.Envelope{}, Rejectionf("item-missing", req.ItemID, "item %q does not exist", req.ItemID)
		}
		return record.Envelope{}, err
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	if !isOpenState(d, p.State) {
		return record.Envelope{}, Usagef("item %q is %q and no longer open; a terminal item cannot wait on a condition", req.ItemID, p.State)
	}
	lc, ok := d.LifecycleFor(p.Kind)
	if !ok {
		return record.Envelope{}, Rejectionf("kind-unknown", req.ItemID, "item %q has unknown kind %q for definition %q", req.ItemID, p.Kind, d.Name)
	}
	held := req.HeldRunID
	if p.State == lc.Blocked && source == ConditionSourceHand {
		if held == "" {
			held, err = latestFinishedRun(tx, req.ItemID)
			if err != nil {
				return record.Envelope{}, err
			}
		}
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "re-pointed onto outside condition " + key
		}
		by := req.By
		if by == "" {
			by = "owner"
		}
		if _, err := SetStateWithReceipt(ctx, tx, req.ItemID, lc.Ready, at, MoveReceipt{Reason: reason, By: by, conflictRelease: true}); err != nil {
			return record.Envelope{}, err
		}
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	if err := ensureOutsideCondition(tx, key, label, stamp); err != nil {
		return record.Envelope{}, err
	}
	cur, err := readTriageStatus(tx, key)
	if err != nil {
		return record.Envelope{}, err
	}
	waiters, err := countConditionWaiters(tx, key)
	if err != nil {
		return record.Envelope{}, err
	}
	status := resolveTriageStatus(cur, req.TriageStatus, waiters)
	if status != cur {
		if _, err := tx.Exec(`UPDATE outside_conditions SET triage_status = ? WHERE condition_key = ?`, status, key); err != nil {
			return record.Envelope{}, Internalf("recording the triage status: %v", err)
		}
	}
	cleared := cur != "" && status == ""
	var existing string
	err = tx.QueryRow(`SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, req.ItemID, key).Scan(&existing)
	switch {
	case err == nil:
		if held == "" {
			held = existing
		}
		if _, err := tx.Exec(`UPDATE item_condition_waits SET reason = ?, source = ?, held_run_id = ? WHERE item_id = ? AND condition_key = ?`,
			req.Reason, source, held, req.ItemID, key); err != nil {
			return record.Envelope{}, Internalf("updating the condition wait: %v", err)
		}
		if err := appendConfirmIfCleared(tx, cleared, key, req.By, req.Reason, at); err != nil {
			return record.Envelope{}, err
		}
		return envelopeOf(ConditionWaitRecordKind, "condition-wait-"+req.ItemID, at, conditionWaitPayload(req.ItemID, key, label, req.Reason, source, held, status, "added"))
	case err != sql.ErrNoRows:
		return record.Envelope{}, Internalf("reading the condition wait: %v", err)
	}
	if held == "" {
		// A later wait keeps the run an earlier one was holding.
		if err := tx.QueryRow(`SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND held_run_id <> '' ORDER BY created_at LIMIT 1`, req.ItemID).Scan(&held); err != nil && err != sql.ErrNoRows {
			return record.Envelope{}, Internalf("reading the held run: %v", err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO item_condition_waits(item_id, condition_key, reason, source, held_run_id, created_at) VALUES(?,?,?,?,?,?)`,
		req.ItemID, key, req.Reason, source, held, stamp); err != nil {
		return record.Envelope{}, Internalf("writing the condition wait: %v", err)
	}
	if err := appendConfirmIfCleared(tx, cleared, key, req.By, req.Reason, at); err != nil {
		return record.Envelope{}, err
	}
	payload := conditionWaitPayload(req.ItemID, key, label, req.Reason, source, held, status, "added")
	payload["by"] = req.By
	if err := appendConditionEvent(tx, ConditionWaitAddedKind, "item", req.ItemID, payload, at); err != nil {
		return record.Envelope{}, err
	}
	return envelopeOf(ConditionWaitRecordKind, "condition-wait-"+req.ItemID, at, payload)
}

// WaitConditions holds each listed item on one condition in the caller's transaction and
// answers one record naming them all.
func WaitConditions(ctx context.Context, tx *store.Tx, ids []string, req WaitConditionRequest) (record.Envelope, error) {
	var done []string
	var last record.Envelope
	for _, id := range ids {
		r := req
		r.ItemID = id
		env, err := WaitCondition(ctx, tx, r)
		if err != nil {
			return record.Envelope{}, err
		}
		last = env
		done = append(done, id)
	}
	if len(done) == 1 {
		return last, nil
	}
	key, label, _ := NormalizeConditionKey(req.Condition)
	return envelopeOf(ConditionWaitRecordKind, "condition-wait-"+key, last.CreatedAt, map[string]any{"condition_key": key, "label": label, "op": "added", "items": done})
}

// DropConditionWaits drops each listed item's wait on one condition in the caller's
// transaction and answers one record naming them all.
func DropConditionWaits(ctx context.Context, tx *store.Tx, ids []string, req DropConditionWaitRequest) (record.Envelope, error) {
	var done []string
	var last record.Envelope
	for _, id := range ids {
		r := req
		r.ItemID = id
		env, err := DropConditionWait(ctx, tx, r)
		if err != nil {
			return record.Envelope{}, err
		}
		last = env
		done = append(done, id)
	}
	if len(done) == 1 {
		return last, nil
	}
	key, _, _ := NormalizeConditionKey(req.Condition)
	return envelopeOf(ConditionWaitRecordKind, "condition-wait-"+key, last.CreatedAt, map[string]any{"condition_key": key, "op": "dropped", "items": done})
}

func conditionWaitPayload(id, key, label, reason, source, held, triage, op string) map[string]any {
	return map[string]any{"item_id": id, "condition_key": key, "label": label, "reason": reason, "source": source, "held_run_id": held, "triage_status": triage, "op": op}
}

// DropConditionWaitRequest removes one item's wait on one condition.
type DropConditionWaitRequest struct {
	ItemID    string
	Condition string
	Via       string // defaults to hand
	By        string
	Reason    string
	At        time.Time
}

// DropConditionWait removes one item's wait on a condition without answering it. When
// that was the item's last wait and it held a run, the run is acquitted by the same
// item.wait-released event an answer writes. It refuses an item that has no such wait.
func DropConditionWait(ctx context.Context, tx *store.Tx, req DropConditionWaitRequest) (record.Envelope, error) {
	key, _, err := NormalizeConditionKey(req.Condition)
	if err != nil {
		return record.Envelope{}, err
	}
	at := req.At
	if at.IsZero() {
		at = time.Now()
	}
	via := req.Via
	if via == "" {
		via = ConditionViaHand
	}
	var held string
	if err := tx.QueryRow(`SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, req.ItemID, key).Scan(&held); err != nil {
		if err == sql.ErrNoRows {
			return record.Envelope{}, Usagef("item %q does not wait on condition %q", req.ItemID, key)
		}
		return record.Envelope{}, Internalf("reading the condition wait: %v", err)
	}
	released, err := removeConditionWait(tx, req.ItemID, key, held, via, req.By, req.Reason, 0, at)
	if err != nil {
		return record.Envelope{}, err
	}
	return envelopeOf(ConditionWaitRecordKind, "condition-wait-"+req.ItemID, at,
		map[string]any{"item_id": req.ItemID, "condition_key": key, "op": "dropped", "via": via, "released": released})
}

// removeConditionWait deletes one wait, appends its dropped event and, when it was the
// item's last wait, writes the run acquittal. It reports whether the item left every hold.
func removeConditionWait(tx *store.Tx, id, key, held, via, by, reason string, epoch int64, at time.Time) (bool, error) {
	if _, err := tx.Exec(`DELETE FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, id, key); err != nil {
		return false, Internalf("deleting the condition wait: %v", err)
	}
	var remainingForCondition int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM item_condition_waits WHERE condition_key = ?`, key).Scan(&remainingForCondition); err != nil {
		return false, Internalf("counting the remaining waiters for %s: %v", key, err)
	}
	if err := appendConditionEvent(tx, ConditionWaitDroppedKind, "item", id,
		map[string]any{"condition_key": key, "via": via, "cleared_epoch": epoch, "by": by, "reason": reason, "remaining_waiters": remainingForCondition}, at); err != nil {
		return false, err
	}
	var remaining int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM item_condition_waits WHERE item_id = ?`, id).Scan(&remaining); err != nil {
		return false, Internalf("counting the remaining condition waits: %v", err)
	}
	if remaining > 0 {
		if held != "" {
			// The run stays held until the item's last wait clears.
			if _, err := tx.Exec(`UPDATE item_condition_waits SET held_run_id = ? WHERE item_id = ? AND held_run_id = ''`, held, id); err != nil {
				return false, Internalf("carrying the held run: %v", err)
			}
		}
		return false, nil
	}
	if held == "" {
		return true, nil
	}
	body, err := json.Marshal(struct {
		Blocker string `json:"blocker"`
		RunID   string `json:"run_id,omitempty"`
		Reason  string `json:"reason"`
	}{Blocker: "condition:" + key, RunID: held, Reason: reason})
	if err != nil {
		return false, Internalf("encoding the wait release: %v", err)
	}
	itemID := id
	if _, err := tx.Append(event.Event{Kind: WaitReleasedKind, ObjectType: "item", ObjectID: &itemID, Payload: body, At: at}); err != nil {
		return false, Internalf("appending the wait release: %v", err)
	}
	return true, nil
}

// AnswerConditionRequest is one clearing fact for a condition.
type AnswerConditionRequest struct {
	Condition string
	By        string
	Why       string
	// Via is `answer` (default) or `probe`.
	Via string
	At  time.Time
}

// AnswerCondition clears one outside condition for every item waiting on it, in the
// caller's transaction (D-OC3): it advances cleared_epoch, appends one condition.cleared
// event naming every released item, deletes the waits, and writes item.wait-released for
// each item whose last wait that was. It runs no per-item retry, state change or
// dependency edit. A key no item waits on is refused with exit 2, and the refusal lists
// the keys that are active, so a typo never succeeds silently.
func AnswerCondition(ctx context.Context, tx *store.Tx, req AnswerConditionRequest) (record.Envelope, error) {
	key, label, err := NormalizeConditionKey(req.Condition)
	if err != nil {
		return record.Envelope{}, err
	}
	if strings.TrimSpace(req.By) == "" || strings.TrimSpace(req.Why) == "" {
		return record.Envelope{}, Usagef("answering a condition needs a non-empty --by and --why naming what changed")
	}
	at := req.At
	if at.IsZero() {
		at = time.Now()
	}
	via := req.Via
	if via == "" {
		via = ConditionViaAnswer
	}
	have, err := hasConditionTables(tx.Reader())
	if err != nil {
		return record.Envelope{}, err
	}
	type waiter struct{ id, held string }
	var waiters []waiter
	if have {
		rows, err := tx.Query(`SELECT item_id, held_run_id FROM item_condition_waits WHERE condition_key = ? ORDER BY item_id`, key)
		if err != nil {
			return record.Envelope{}, Internalf("reading the condition waits: %v", err)
		}
		for rows.Next() {
			var w waiter
			if err := rows.Scan(&w.id, &w.held); err != nil {
				rows.Close()
				return record.Envelope{}, Internalf("reading the condition waits: %v", err)
			}
			waiters = append(waiters, w)
		}
		if err := rows.Close(); err != nil {
			return record.Envelope{}, Internalf("reading the condition waits: %v", err)
		}
	}
	if len(waiters) == 0 {
		active, err := ActiveConditionKeys(tx.Reader())
		if err != nil {
			return record.Envelope{}, err
		}
		list := "none"
		if len(active) > 0 {
			quoted := make([]string, len(active))
			for i, k := range active {
				quoted[i] = fmt.Sprintf("%q", k)
			}
			list = strings.Join(quoted, ", ")
		}
		return record.Envelope{}, Usagef("no item waits on condition %q; active conditions: %s", key, list)
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	if err := ensureOutsideCondition(tx, key, label, stamp); err != nil {
		return record.Envelope{}, err
	}
	if _, err := tx.Exec(`UPDATE outside_conditions SET cleared_epoch = cleared_epoch + 1, cleared_by = ?, cleared_reason = ?, cleared_at = ?, triage_status = '' WHERE condition_key = ?`,
		req.By, req.Why, stamp, key); err != nil {
		return record.Envelope{}, Internalf("recording the clearing fact: %v", err)
	}
	var epoch int64
	var storedLabel string
	if err := tx.QueryRow(`SELECT cleared_epoch, label FROM outside_conditions WHERE condition_key = ?`, key).Scan(&epoch, &storedLabel); err != nil {
		return record.Envelope{}, Internalf("reading the cleared epoch: %v", err)
	}
	released := make([]string, 0, len(waiters))
	for _, w := range waiters {
		released = append(released, w.id)
	}
	payload := map[string]any{"condition_key": key, "label": storedLabel, "cleared_epoch": epoch, "via": via, "by": req.By, "reason": req.Why, "released_items": released}
	if err := appendConditionEvent(tx, ConditionClearedKind, "condition", key, payload, at); err != nil {
		return record.Envelope{}, err
	}
	for _, w := range waiters {
		if _, err := removeConditionWait(tx, w.id, key, w.held, via, req.By, req.Why, epoch, at); err != nil {
			return record.Envelope{}, err
		}
	}
	return envelopeOf(ConditionAnswerRecordKind, "condition-"+key, at, payload)
}

// TriageConditionRequest settles one condition awaiting triage: it is confirmed, or every
// wait on it moves onto RenameTo.
type TriageConditionRequest struct {
	Condition string
	// RenameTo is the key to move every wait onto. Empty, or the same key, confirms Condition.
	RenameTo string
	By       string
	Why      string
	At       time.Time
}

// TriageCondition settles a condition whose triage status is not ” (D-OC2, OQ-OC1). A
// confirm sets the key's status to ” and keeps its waits. A rename moves every wait onto
// the target key, carrying each held run, without removeConditionWait, so the held runs
// are not acquitted. It refuses a key that is unknown or already confirmed with exit 2 and
// lists the keys that await triage.
func TriageCondition(ctx context.Context, tx *store.Tx, req TriageConditionRequest) (record.Envelope, error) {
	fromKey, _, err := NormalizeConditionKey(req.Condition)
	if err != nil {
		return record.Envelope{}, err
	}
	if strings.TrimSpace(req.By) == "" || strings.TrimSpace(req.Why) == "" {
		return record.Envelope{}, Usagef("triaging a condition needs a non-empty --by and --why")
	}
	toKey, toLabel := fromKey, ""
	if strings.TrimSpace(req.RenameTo) != "" {
		if toKey, toLabel, err = NormalizeConditionKey(req.RenameTo); err != nil {
			return record.Envelope{}, err
		}
	}
	at := req.At
	if at.IsZero() {
		at = time.Now()
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	fromStatus, err := readTriageStatus(tx, fromKey)
	if err != nil {
		return record.Envelope{}, err
	}
	if fromStatus == "" {
		untriaged, err := untriagedConditionKeys(tx)
		if err != nil {
			return record.Envelope{}, err
		}
		list := "none"
		if len(untriaged) > 0 {
			list = strings.Join(quoteAll(untriaged), ", ")
		}
		return record.Envelope{}, Usagef("condition %q is not awaiting triage; untriaged conditions: %s", fromKey, list)
	}
	fromProbe, err := probeDeclared(tx, fromKey)
	if err != nil {
		return record.Envelope{}, err
	}
	if toKey == fromKey {
		if _, err := tx.Exec(`UPDATE outside_conditions SET triage_status = '' WHERE condition_key = ?`, fromKey); err != nil {
			return record.Envelope{}, Internalf("confirming the condition: %v", err)
		}
		items, err := conditionWaiterIDs(tx, fromKey)
		if err != nil {
			return record.Envelope{}, err
		}
		payload := triagedPayload(fromKey, fromKey, "confirm", fromProbe, req.By, req.Why, items)
		if err := appendConditionEvent(tx, ConditionTriagedKind, "condition", fromKey, payload, at); err != nil {
			return record.Envelope{}, err
		}
		return envelopeOf(ConditionTriageRecordKind, "condition-triage-"+fromKey, at, payload)
	}

	if err := ensureOutsideCondition(tx, toKey, toLabel, stamp); err != nil {
		return record.Envelope{}, err
	}
	toStatus, err := readTriageStatus(tx, toKey)
	if err != nil {
		return record.Envelope{}, err
	}
	toProbe, err := probeDeclared(tx, toKey)
	if err != nil {
		return record.Envelope{}, err
	}
	var toLabelStored string
	if err := tx.QueryRow(`SELECT label FROM outside_conditions WHERE condition_key = ?`, toKey).Scan(&toLabelStored); err != nil {
		return record.Envelope{}, Internalf("reading the label of %s: %v", toKey, err)
	}
	if _, err := tx.Exec(`UPDATE outside_conditions SET triage_status = '' WHERE condition_key = ?`, toKey); err != nil {
		return record.Envelope{}, Internalf("confirming the rename target: %v", err)
	}

	type moved struct{ id, reason, source, held, created string }
	rows, err := tx.Query(`SELECT item_id, reason, source, held_run_id, created_at FROM item_condition_waits WHERE condition_key = ? ORDER BY item_id`, fromKey)
	if err != nil {
		return record.Envelope{}, Internalf("reading the waits to rename: %v", err)
	}
	var waits []moved
	for rows.Next() {
		var m moved
		if err := rows.Scan(&m.id, &m.reason, &m.source, &m.held, &m.created); err != nil {
			rows.Close()
			return record.Envelope{}, Internalf("reading the waits to rename: %v", err)
		}
		waits = append(waits, m)
	}
	if err := rows.Close(); err != nil {
		return record.Envelope{}, Internalf("reading the waits to rename: %v", err)
	}
	movedIDs := make([]string, 0, len(waits))
	for _, m := range waits {
		if _, err := tx.Exec(`DELETE FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, m.id, fromKey); err != nil {
			return record.Envelope{}, Internalf("moving the condition wait: %v", err)
		}
		var remaining int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM item_condition_waits WHERE condition_key = ?`, fromKey).Scan(&remaining); err != nil {
			return record.Envelope{}, Internalf("counting the remaining waiters for %s: %v", fromKey, err)
		}
		if err := appendConditionEvent(tx, ConditionWaitDroppedKind, "item", m.id,
			map[string]any{"condition_key": fromKey, "via": ConditionViaTriageRename, "cleared_epoch": 0, "by": req.By, "reason": req.Why, "remaining_waiters": remaining}, at); err != nil {
			return record.Envelope{}, err
		}
		held, err := mergeWaitOntoKey(tx, m.id, toKey, m.reason, m.source, m.held, m.created)
		if err != nil {
			return record.Envelope{}, err
		}
		added := conditionWaitPayload(m.id, toKey, toLabelStored, m.reason, m.source, held, "", "added")
		added["by"] = req.By
		if err := appendConditionEvent(tx, ConditionWaitAddedKind, "item", m.id, added, at); err != nil {
			return record.Envelope{}, err
		}
		movedIDs = append(movedIDs, m.id)
	}
	// Drop the source key's row when nothing ever cleared it; otherwise it keeps its history
	// and only leaves the triage queue.
	if _, err := tx.Exec(`DELETE FROM outside_conditions WHERE condition_key = ? AND cleared_epoch = 0`, fromKey); err != nil {
		return record.Envelope{}, Internalf("removing the renamed condition: %v", err)
	}
	if _, err := tx.Exec(`UPDATE outside_conditions SET triage_status = '' WHERE condition_key = ?`, fromKey); err != nil {
		return record.Envelope{}, Internalf("clearing the renamed condition: %v", err)
	}
	payload := triagedPayload(fromKey, toKey, "rename", fromProbe, req.By, req.Why, movedIDs)
	if err := appendConditionEvent(tx, ConditionTriagedKind, "condition", fromKey, payload, at); err != nil {
		return record.Envelope{}, err
	}
	if toStatus != "" {
		targetItems, err := conditionWaiterIDs(tx, toKey)
		if err != nil {
			return record.Envelope{}, err
		}
		confirm := triagedPayload(toKey, toKey, "confirm", toProbe, req.By, req.Why, targetItems)
		if err := appendConditionEvent(tx, ConditionTriagedKind, "condition", toKey, confirm, at); err != nil {
			return record.Envelope{}, err
		}
	}
	return envelopeOf(ConditionTriageRecordKind, "condition-triage-"+fromKey, at, payload)
}

// mergeWaitOntoKey writes one item's wait on key, or, when the item already waits there,
// keeps that row and adopts the moved held run only if the row has none. It returns the
// held run the row now carries.
func mergeWaitOntoKey(tx *store.Tx, id, key, reason, source, held, created string) (string, error) {
	var existing string
	err := tx.QueryRow(`SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, id, key).Scan(&existing)
	switch {
	case err == sql.ErrNoRows:
		if _, err := tx.Exec(`INSERT INTO item_condition_waits(item_id, condition_key, reason, source, held_run_id, created_at) VALUES(?,?,?,?,?,?)`,
			id, key, reason, source, held, created); err != nil {
			return "", Internalf("writing the moved condition wait: %v", err)
		}
		return held, nil
	case err != nil:
		return "", Internalf("reading the merged condition wait: %v", err)
	}
	if existing == "" && held != "" {
		if _, err := tx.Exec(`UPDATE item_condition_waits SET held_run_id = ? WHERE item_id = ? AND condition_key = ?`, held, id, key); err != nil {
			return "", Internalf("carrying the held run onto the merged wait: %v", err)
		}
		return held, nil
	}
	return existing, nil
}

func triagedPayload(from, to, action string, probe int, by, why string, items []string) map[string]any {
	if items == nil {
		items = []string{}
	}
	return map[string]any{"condition_key": from, "target_key": to, "action": action, "probe_declared": probe, "by": by, "reason": why, "items": items}
}

// readTriageStatus returns a key's stored triage status, or ” for a key with no row.
func readTriageStatus(tx *store.Tx, key string) (string, error) {
	var status string
	err := tx.QueryRow(`SELECT triage_status FROM outside_conditions WHERE condition_key = ?`, key).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", Internalf("reading the triage status of %s: %v", key, err)
	}
	return status, nil
}

func probeDeclared(tx *store.Tx, key string) (int, error) {
	var probe int
	err := tx.QueryRow(`SELECT probe_declared FROM outside_conditions WHERE condition_key = ?`, key).Scan(&probe)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, Internalf("reading the probe flag of %s: %v", key, err)
	}
	return probe, nil
}

func countConditionWaiters(tx *store.Tx, key string) (int, error) {
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM item_condition_waits WHERE condition_key = ?`, key).Scan(&n); err != nil {
		return 0, Internalf("counting the waiters for %s: %v", key, err)
	}
	return n, nil
}

func conditionWaiterIDs(tx *store.Tx, key string) ([]string, error) {
	rows, err := tx.Query(`SELECT item_id FROM item_condition_waits WHERE condition_key = ? ORDER BY item_id`, key)
	if err != nil {
		return nil, Internalf("reading the waiters for %s: %v", key, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, Internalf("reading the waiters for %s: %v", key, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, Internalf("reading the waiters for %s: %v", key, err)
	}
	return ids, nil
}

// untriagedConditionKeys lists the keys whose triage status is not ”, in key order.
func untriagedConditionKeys(tx *store.Tx) ([]string, error) {
	rows, err := tx.Query(`SELECT condition_key FROM outside_conditions WHERE triage_status <> '' ORDER BY condition_key`)
	if err != nil {
		return nil, Internalf("reading the untriaged conditions: %v", err)
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return nil, Internalf("reading the untriaged conditions: %v", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return nil, Internalf("reading the untriaged conditions: %v", err)
	}
	return keys, nil
}

func quoteAll(keys []string) []string {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = fmt.Sprintf("%q", k)
	}
	return quoted
}

// appendConfirmIfCleared writes the confirm event for a wait that cleared an untriaged key.
func appendConfirmIfCleared(tx *store.Tx, cleared bool, key, by, why string, at time.Time) error {
	if !cleared {
		return nil
	}
	items, err := conditionWaiterIDs(tx, key)
	if err != nil {
		return err
	}
	probe, err := probeDeclared(tx, key)
	if err != nil {
		return err
	}
	return appendConditionEvent(tx, ConditionTriagedKind, "condition", key, triagedPayload(key, key, "confirm", probe, by, why, items), at)
}

// clearConditionWaitsOnTerminal deletes every condition wait of an item that reached a
// terminal state, so a closed item never lingers in a condition group or keeps a probe
// polling. Its run, if any, is not acquitted: the item is finished.
func clearConditionWaitsOnTerminal(r *store.Reader, tx *store.Tx, id string, at time.Time) error {
	have, err := hasConditionTables(r)
	if err != nil || !have {
		return err
	}
	rows, err := tx.Query(`SELECT condition_key FROM item_condition_waits WHERE item_id = ? ORDER BY condition_key`, id)
	if err != nil {
		return Internalf("reading the condition waits of %s: %v", id, err)
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return Internalf("reading the condition waits of %s: %v", id, err)
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return Internalf("reading the condition waits of %s: %v", id, err)
	}
	for _, k := range keys {
		if _, err := tx.Exec(`DELETE FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, id, k); err != nil {
			return Internalf("deleting the condition wait: %v", err)
		}
		var remainingForCondition int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM item_condition_waits WHERE condition_key = ?`, k).Scan(&remainingForCondition); err != nil {
			return Internalf("counting the remaining waiters for %s: %v", k, err)
		}
		if err := appendConditionEvent(tx, ConditionWaitDroppedKind, "item", id,
			map[string]any{"condition_key": k, "via": ConditionViaClose, "cleared_epoch": 0, "by": "", "reason": "item reached a terminal state", "remaining_waiters": remainingForCondition}, at); err != nil {
			return err
		}
	}
	return nil
}

// ConditionRef is one condition a companion-plan task declares.
type ConditionRef struct {
	Key    string
	Label  string
	Reason string
}

// SyncPlanConditions replaces the plan-sourced condition waits of each listed item with
// the ones its plan declares, and leaves request, hand and worker-obstacle rows alone. It
// is idempotent: an unchanged declaration writes nothing. Items that are not open are
// skipped.
func SyncPlanConditions(ctx context.Context, tx *store.Tx, declared map[string][]ConditionRef, at time.Time) error {
	ids := make([]string, 0, len(declared))
	for id := range declared {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		exists, err := itemExists(ctx, tx.Reader(), id)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		p, _, err := readStoredItem(tx.Reader(), id)
		if err != nil {
			return err
		}
		d, err := itemDefinition(tx.Reader())
		if err != nil {
			return err
		}
		if !isOpenState(d, p.State) {
			continue
		}
		want := map[string]ConditionRef{}
		for _, ref := range declared[id] {
			want[ref.Key] = ref
		}
		current := map[string]string{}
		rows, err := tx.Query(`SELECT condition_key, reason FROM item_condition_waits WHERE item_id = ? AND source = 'plan'`, id)
		if err != nil {
			return Internalf("reading the plan condition waits of %s: %v", id, err)
		}
		for rows.Next() {
			var k, reason string
			if err := rows.Scan(&k, &reason); err != nil {
				rows.Close()
				return Internalf("reading the plan condition waits of %s: %v", id, err)
			}
			current[k] = reason
		}
		if err := rows.Close(); err != nil {
			return Internalf("reading the plan condition waits of %s: %v", id, err)
		}
		var stale []string
		for k := range current {
			if _, keep := want[k]; !keep {
				stale = append(stale, k)
			}
		}
		sort.Strings(stale)
		for _, k := range stale {
			var held string
			if err := tx.QueryRow(`SELECT held_run_id FROM item_condition_waits WHERE item_id = ? AND condition_key = ?`, id, k).Scan(&held); err != nil {
				return Internalf("reading the condition wait: %v", err)
			}
			if _, err := removeConditionWait(tx, id, k, held, ConditionViaPlanSync, "tillr-item/sync", "the companion plan no longer declares this condition", 0, at); err != nil {
				return err
			}
		}
		keys := make([]string, 0, len(want))
		for k := range want {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ref := want[k]
			if reason, had := current[k]; had && reason == ref.Reason {
				continue
			}
			var otherSource string
			err := tx.QueryRow(`SELECT source FROM item_condition_waits WHERE item_id = ? AND condition_key = ? AND source <> 'plan'`, id, k).Scan(&otherSource)
			if err == nil {
				continue // another channel already holds this wait
			}
			if err != sql.ErrNoRows {
				return Internalf("reading the condition wait: %v", err)
			}
			if _, err := WaitCondition(ctx, tx, WaitConditionRequest{ItemID: id, Condition: ref.Label, Reason: ref.Reason, Source: ConditionSourcePlan, By: "tillr-item/sync", At: at}); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureOutsideCondition(tx *store.Tx, key, label, stamp string) error {
	if _, err := tx.Exec(`INSERT INTO outside_conditions(condition_key, label, created_at) VALUES(?,?,?) ON CONFLICT(condition_key) DO NOTHING`, key, label, stamp); err != nil {
		return Internalf("recording the outside condition: %v", err)
	}
	return nil
}

func latestFinishedRun(tx *store.Tx, itemID string) (string, error) {
	has, err := hasReaderTable(tx.Reader(), "runs")
	if err != nil || !has {
		return "", err
	}
	var run string
	err = tx.QueryRow(`SELECT run_id FROM runs WHERE item_id=? AND state IN (?, ?, ?, ?, ?, ?, ?)
		ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, runStateExited, runStateFailedToStart, runStateTimedOut,
		runMachineSucceeded, runMachineFailed, runMachineInterrupted, runMachineCancelled).Scan(&run)
	if err != nil && err != sql.ErrNoRows {
		return "", Internalf("reading the latest finished run of %s: %v", itemID, err)
	}
	return run, nil
}

func appendConditionEvent(tx *store.Tx, kind, objectType, objectID string, payload map[string]any, at time.Time) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return Internalf("encoding the %s event: %v", kind, err)
	}
	id := objectID
	if _, err := tx.Append(event.Event{Kind: kind, ObjectType: objectType, ObjectID: &id, Payload: body, At: at}); err != nil {
		return Internalf("appending the %s event: %v", kind, err)
	}
	return nil
}

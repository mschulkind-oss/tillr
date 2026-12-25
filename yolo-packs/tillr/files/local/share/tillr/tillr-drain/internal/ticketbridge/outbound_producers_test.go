package ticketbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// wantProducerKey recomputes tillr:<action>:<digest32> over the NUL-delimited tuple without
// calling outboundKey, so a producer that drifts from the D-ETB14 shape fails here.
func wantProducerKey(action string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(action))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return "tillr:" + action + ":" + hex.EncodeToString(h.Sum(nil))[:32]
}

// outboxRow is one external_ticket_outbox row as a producer wrote it.
type outboxRow struct {
	Operation string
	Column    string // idempotency_key column
	Payload   map[string]any
}

func readOutbox(t *testing.T, st *store.Store) []outboxRow {
	t.Helper()
	var rows []outboxRow
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		q, err := r.Query(`SELECT operation, idempotency_key, payload_json FROM external_ticket_outbox ORDER BY outbox_id ASC`)
		if err != nil {
			return err
		}
		defer q.Close()
		for q.Next() {
			var op, idem, raw string
			if err := q.Scan(&op, &idem, &raw); err != nil {
				return err
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(raw), &payload); err != nil {
				return err
			}
			rows = append(rows, outboxRow{Operation: op, Column: idem, Payload: payload})
		}
		return q.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestOutboundProducersQueueRedactedCommentsAndHashedKeys drives the four drain producers
// (in-progress, needs-info, resolved, wontfix) and reads the rows they actually write.
func TestOutboundProducersQueueRedactedCommentsAndHashedKeys(t *testing.T) {
	t.Parallel()
	repo, st := openTestStore(t)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	itemID := seedInboundItem(t, st, "fb", "T-201", now)
	link := "link-" + itemID
	writeBridgeTOML(t, repo, true)

	const landedSHA = "feedface0123456789abcdef0123456789abcdef"
	const holdKey = "hold-7"
	question := "Which port should item-read-api bind, given fixer-main-0e2800fd8912 and rewrite-item-retry?"
	reason := "  Superseded by item-read-api, fixer-main-0e2800fd8912 and rewrite-item-retry.  "
	trimmedReason := strings.TrimSpace(reason)

	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueInProgress(tx, repo, itemID, now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueNeedsInfo(tx, itemID, question, holdKey, now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			VALUES ('land-producers', ?, 'run-1', 'v-1', 'landed', 'aaa', 'bbb', 'aaa', ?, 1)`, itemID, landedSHA); err != nil {
			return err
		}
		return EnqueueResolved(tx, itemID, "", now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueWontfix(tx, itemID, reason, now)
	}); err != nil {
		t.Fatal(err)
	}

	rows := readOutbox(t, st)
	if len(rows) != 4 {
		t.Fatalf("got %d outbox rows, want 4: %+v", len(rows), rows)
	}

	type want struct {
		status  string
		comment string // empty means the producer writes no comment
		key     string
	}
	wants := []want{
		{
			status: "in_progress",
			key:    wantProducerKey("in-progress", "fb", "T-201", link, "dispatch"),
		},
		{
			status:  "needs_info",
			comment: "Needs info:\n\nWhich port should <internal-id> bind, given <internal-id> and <internal-id>?",
			key:     wantProducerKey("needs-info", "fb", "T-201", link, holdKey),
		},
		{
			status:  "resolved",
			comment: "Landed on trunk in commit `" + landedSHA + "`.",
			key:     wantProducerKey("resolved", "fb", "T-201", link, landedSHA),
		},
		{
			status:  "wontfix",
			comment: "Closed in tillr without landing: Superseded by <internal-id>, <internal-id> and <internal-id>.",
			key:     wantProducerKey("wontfix", "fb", "T-201", link, trimmedReason),
		},
	}
	internal := regexp.MustCompile(`(?i)item-|fixer-main-|rewrite-item-`)
	for i, w := range wants {
		row := rows[i]
		if row.Operation != "update" {
			t.Fatalf("row %d operation = %q, want update", i, row.Operation)
		}
		if got, _ := row.Payload["status"].(string); got != w.status {
			t.Fatalf("row %d status = %q, want %q", i, got, w.status)
		}
		if row.Column != w.key {
			t.Fatalf("row %d idempotency_key column = %q, want %q", i, row.Column, w.key)
		}
		if got, _ := row.Payload["idempotency_key"].(string); got != w.key {
			t.Fatalf("row %d payload idempotency_key = %q, want %q", i, got, w.key)
		}
		if internal.MatchString(row.Column) {
			t.Fatalf("row %d key %q carries an internal id", i, row.Column)
		}
		comment, hasComment := row.Payload["comment"].(string)
		if w.comment == "" {
			if hasComment {
				t.Fatalf("row %d (%s) unexpectedly carries comment %q", i, w.status, comment)
			}
			continue
		}
		if !hasComment || comment != w.comment {
			t.Fatalf("row %d (%s) comment = %q, want %q", i, w.status, comment, w.comment)
		}
		if strings.Contains(comment, itemID) || internal.MatchString(comment) {
			t.Fatalf("row %d (%s) comment leaks an internal id: %q", i, w.status, comment)
		}
	}
}

// TestNeedsInfoAndWontfixRedactionIsPerCall pins that redaction runs on each producer's own
// prose: a bare item ID in a question never reaches the queued comment unchanged.
func TestNeedsInfoAndWontfixRedactionIsPerCall(t *testing.T) {
	t.Parallel()
	repo, st := openTestStore(t)
	now := time.Date(2026, 12, 25, 9, 30, 0, 0, time.UTC)
	itemID := seedInboundItem(t, st, "fb", "T-202", now)
	writeBridgeTOML(t, repo, false)

	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		return EnqueueNeedsInfo(tx, itemID, "Is item-fresh-probe blocking?", "h1", now)
	}); err != nil {
		t.Fatal(err)
	}
	rows := readOutbox(t, st)
	if len(rows) != 1 {
		t.Fatalf("needs-info rows = %d, want 1", len(rows))
	}
	if got, _ := rows[0].Payload["comment"].(string); got != "Needs info:\n\nIs <internal-id> blocking?" {
		t.Fatalf("needs-info comment = %q", got)
	}
}

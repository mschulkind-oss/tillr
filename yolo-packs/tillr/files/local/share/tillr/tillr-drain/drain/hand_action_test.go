package drain

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// clearedFaultPayload raises one fault on item-a, clears it as by, and answers the
// payload of the clearing event.
func clearedFaultPayload(t *testing.T, by string) map[string]any {
	t.Helper()
	f, l := passFixture(t, "item-a")
	var seq int64
	fixtureWrite(t, f, func(tx *store.Tx) error {
		var err error
		seq, err = l.appendItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ReasonStageFailed, Detail: "boom"})
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := ClearItemFaultHoldBy(tx, "item-a", seq, l.cfg.Now().UTC(), by)
		return err
	})
	var out map[string]any
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, "drain.item-fault-cleared").Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal([]byte(raw), &out)
	})
	return out
}

func TestClearFaultRecordsWhoClearedItAndTheOperatorHandAction(t *testing.T) {
	op := clearedFaultPayload(t, "operator")
	if op["by"] != "operator" || op["hand_action"] != float64(4) || op["reason"] != ReasonStageFailed {
		t.Fatalf("operator clearing: %v", op)
	}
	other := clearedFaultPayload(t, "design-seat")
	if other["by"] != "design-seat" {
		t.Fatalf("clearing does not name who cleared it: %v", other)
	}
	if _, has := other["hand_action"]; has {
		t.Fatalf("a clearing by another actor records a hand action: %v", other)
	}
}

func TestRetryHandActionRecordedOnTheAuthorization(t *testing.T) {
	f, l, _ := legacyUnreadReader(t)
	var latest string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT run_id FROM runs WHERE item_id='item-a' ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`).Scan(&latest)
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := AuthorizeRetry(context.Background(), tx, RetryRequest{ItemID: "item-a", RunID: latest, By: "operator", Why: "reader answer unread", At: l.cfg.Now()})
		return err
	})
	var payload map[string]any
	fixtureRead(t, f, func(r *store.Reader) error {
		var raw string
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, verifyTriageResetKind).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal([]byte(raw), &payload)
	})
	if payload["by"] != "operator" || payload["hand_action"] != float64(1) {
		t.Fatalf("operator retry: %v", payload)
	}
}

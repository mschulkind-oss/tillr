package item_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// wantCloseKey recomputes tillr:<action>:<digest32> over the NUL-delimited tuple without
// calling the package's outboundKey helper.
func wantCloseKey(action string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(action))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return "tillr:" + action + ":" + hex.EncodeToString(h.Sum(nil))[:32]
}

// TestCloseQueuesRedactedWontfixForLinkedItem closes a linked item with a reason naming
// item-*, fixer-main-* and rewrite-item-* IDs, and reads the wontfix row item.Close queues.
func TestCloseQueuesRedactedWontfixForLinkedItem(t *testing.T) {
	s := syncStore(t)
	defer s.Close()
	runSync(t, s, "", doc("docs/api.md", proseBlock))
	eocLink(t, s, "item-read-api")

	const reason = "  Superseded by item-read-api, fixer-main-0e2800fd8912 and rewrite-item-retry.  "
	trimmed := strings.TrimSpace(reason)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, "item-read-api", reason, "owner", syncAt.Add(3*time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	key := wantCloseKey("wontfix", "eoc-bridge", "EXT-42", "link-item-read-api", trimmed)
	if n := count(t, s, `SELECT COUNT(*) FROM external_ticket_outbox WHERE idempotency_key=?`, key); n != 1 {
		t.Fatalf("wontfix rows for key %q = %d, want 1", key, n)
	}
	if got := column(t, s, `SELECT json_extract(payload_json,'$.status') FROM external_ticket_outbox WHERE idempotency_key=?`, key); got != "wontfix" {
		t.Fatalf("status = %q, want wontfix", got)
	}
	want := "Closed in tillr without landing: Superseded by <internal-id>, <internal-id> and <internal-id>."
	if got := column(t, s, `SELECT json_extract(payload_json,'$.comment') FROM external_ticket_outbox WHERE idempotency_key=?`, key); got != want {
		t.Fatalf("wontfix comment = %q, want %q", got, want)
	}
	if got := column(t, s, `SELECT idempotency_key FROM external_ticket_outbox WHERE idempotency_key=?`, key); got != key {
		t.Fatalf("idempotency_key column = %q, want %q", got, key)
	}
	var payload struct {
		IdempotencyKey string `json:"idempotency_key"`
	}
	raw := column(t, s, `SELECT payload_json FROM external_ticket_outbox WHERE idempotency_key=?`, key)
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.IdempotencyKey != key {
		t.Fatalf("payload idempotency_key = %q, want %q", payload.IdempotencyKey, key)
	}
}

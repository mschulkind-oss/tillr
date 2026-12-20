package drain

import (
	"context"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTicketBridgeClosedRoutesEnqueueWontfixWithoutDelivery(t *testing.T) {
	for _, tc := range []struct {
		name, route, reason string
	}{
		{"closed feature", "owner_judgment", "feature declined by owner"},
		{"canonical bug no change", "canonical_bug", "no_change: already fixed on trunk"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := passFixture(t, "item-a")
			seedTicketLinkForDrainTest(t, f, "item-a", "fb", "FB-STATUS-"+tc.route)
			now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`
					INSERT INTO external_ticket_triage(
						bridge_name,external_id,link_id,item_id,route,ticket_kind,reason,next_actor,route_version,claim_token,created_at,updated_at
					) VALUES('fb',?,?,'item-a',?, 'bug', ?, 'owner',1,'claim',?,?)`,
					"FB-STATUS-"+tc.route, "link-item-a", tc.route, tc.reason, now.UnixMilli(), now.UnixMilli()); err != nil {
					return err
				}
				_, err := item.Close(context.Background(), tx, "item-a", tc.reason, "owner", now)
				return err
			})

			statuses, payloads := readOutboxStatusesAndPayloads(t, f, "item-a")
			if len(statuses) != 1 || statuses[0] != "wontfix" {
				t.Fatalf("outbox statuses = %v, want [wontfix]", statuses)
			}
			if comment, _ := payloads[0]["comment"].(string); comment == "" {
				t.Fatal("wontfix payload missing recorded reason")
			}
			var state, itemState string
			fixtureRead(t, f, func(r *store.Reader) error {
				if err := r.QueryRow(`SELECT state FROM external_ticket_outbox WHERE item_id='item-a'`).Scan(&state); err != nil {
					return err
				}
				return r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&itemState)
			})
			if state != "pending" || itemState != "closed" {
				t.Fatalf("pending/closed states = %q/%q", state, itemState)
			}
		})
	}
}

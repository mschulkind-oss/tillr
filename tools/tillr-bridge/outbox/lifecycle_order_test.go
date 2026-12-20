package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestOutboxDeliversLifecycleTransitionsInOrderPerLink(t *testing.T) {
	st := openTestStore(t)
	seedOutboxUpdate(t, st, "fb", "T-ORDER", "item-1", "link-1", contract.StatusTriaged, "order-1", 1000)
	seedOutboxUpdate(t, st, "fb", "T-ORDER", "item-1", "link-1", contract.StatusInProgress, "order-2", 2000)
	seedOutboxUpdate(t, st, "fb", "T-ORDER", "item-1", "link-1", contract.StatusNeedsInfo, "order-3", 3000)
	seedOutboxUpdate(t, st, "fb", "T-ORDER", "item-1", "link-1", contract.StatusResolved, "order-4", 4000)
	client := &fakeOutboxClient{}
	d, err := New(Options{Store: st, Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"}, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := d.DrainOnce(context.Background())
	if err != nil || result.Sent != 4 {
		t.Fatalf("DrainOnce = %+v, %v", result, err)
	}
	var got []string
	for _, call := range client.updateCalls {
		got = append(got, call.Status)
	}
	want := []string{contract.StatusTriaged, contract.StatusInProgress, contract.StatusNeedsInfo, contract.StatusResolved}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delivery order = %v, want %v", got, want)
	}
}

func TestOutboxRejectsTransitionOrderInversion(t *testing.T) {
	st := openTestStore(t)
	seedOutboxUpdate(t, st, "fb", "T-INVERT", "item-1", "link-1", contract.StatusInProgress, "invert-1", 1000)
	seedOutboxUpdate(t, st, "fb", "T-INVERT", "item-1", "link-1", contract.StatusTriaged, "invert-2", 2000)
	client := &fakeOutboxClient{}
	d, err := New(Options{Store: st, Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"}, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := d.DrainOnce(context.Background())
	if err != nil || result.Sent != 1 || result.Dead != 1 {
		t.Fatalf("DrainOnce = %+v, %v", result, err)
	}
	if len(client.updateCalls) != 1 || client.updateCalls[0].Status != contract.StatusInProgress {
		t.Fatalf("adapter calls = %+v", client.updateCalls)
	}
}

func TestOutboxRetryPreservesPayloadAndIdempotencyKey(t *testing.T) {
	st := openTestStore(t)
	seedOutboxUpdate(t, st, "fb", "T-RETRY", "item-1", "link-1", contract.StatusNeedsInfo, "retry-key", 1000)
	attempts := 0
	client := &fakeOutboxClient{updateFn: func(req contract.UpdateRequest) (contract.UpdateResult, error) {
		attempts++
		if attempts == 1 {
			return contract.UpdateResult{}, &supervisor.AdapterExitError{ExitCode: contract.ExitExternal}
		}
		return contract.UpdateResult{ExternalID: req.ExternalID}, nil
	}}
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	d, err := New(Options{Store: st, Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound", MaxOutboxAttempts: 3}, Client: client,
		Now: func() time.Time { return now }, Backoff: func(int) time.Duration { return time.Second }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	if _, err := d.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(client.updateCalls) != 2 {
		t.Fatalf("attempt calls = %d, want retry in the same drain", len(client.updateCalls))
	}
	if !reflect.DeepEqual(client.updateCalls[0], client.updateCalls[1]) {
		t.Fatalf("retry payload changed: first=%+v retry=%+v", client.updateCalls[0], client.updateCalls[1])
	}
}

func TestOutboxMigratesInstalledDeclinedPayloadAtDeliveryBoundary(t *testing.T) {
	st := openTestStore(t)
	payload, err := json.Marshal(map[string]any{"external_id": "T-OLD", "status": "declined", "comment": "old close", "idempotency_key": "old-key"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO external_ticket_outbox(link_id,item_id,bridge_name,external_id,operation,payload_json,idempotency_key,created_at) VALUES('link-old','item-old','fb','T-OLD','update',?,'old-key',1000)`, string(payload))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	client := &fakeOutboxClient{}
	d, err := New(Options{Store: st, Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"}, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DrainOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(client.updateCalls) != 1 || client.updateCalls[0].Status != contract.StatusWontfix {
		t.Fatalf("migrated calls = %+v", client.updateCalls)
	}
}

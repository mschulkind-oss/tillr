package outbox

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/settings"
)

func TestOutboxNeedsInfoAnswerClosesWontfixWithoutResolved(t *testing.T) {
	st := openTestStore(t)
	seedOutboxUpdate(t, st, "fb", "T-ANSWER", "item-answer", "link-answer", contract.StatusNeedsInfo, "answer-needs-info", 1000)
	seedOutboxUpdate(t, st, "fb", "T-ANSWER", "item-answer", "link-answer", contract.StatusWontfix, "answer-wontfix", 2000)
	client := &fakeOutboxClient{}
	d, err := New(Options{Store: st, Bridge: settings.TicketBridge{Name: "fb", Mode: "outbound"}, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := d.DrainOnce(context.Background())
	if err != nil || result.Sent != 2 {
		t.Fatalf("DrainOnce = %+v, %v", result, err)
	}
	if len(client.updateCalls) != 2 || client.updateCalls[0].Status != contract.StatusNeedsInfo || client.updateCalls[1].Status != contract.StatusWontfix {
		t.Fatalf("answer transitions = %+v", client.updateCalls)
	}
	for _, call := range client.updateCalls {
		if call.Status == contract.StatusResolved {
			t.Fatal("answer emitted resolved without a landed implementation")
		}
	}
}

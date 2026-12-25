package drain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// TestPolicyBaselineBackendCapHoldsAdHocAndAtomicClaims sets a backend cap only in the
// policy file's backend_caps, with nothing stored, and checks that the ad-hoc slot check
// and the atomic claim both hold the second claim on that backend.
func TestPolicyBaselineBackendCapHoldsAdHocAndAtomicClaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	f, l, _ := workflowLoopFixture(t, "")
	l.cfg.Policy.BackendCaps = map[string]int{"fixture": 1}

	ok, hold, err := l.tryAcquireAdHocCapSlot(ctx, "run-adhoc-1", "lane-adhoc-1", "item-adhoc-1", "fixture", "", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("first ad-hoc slot on the baseline-capped backend refused: hold=%q", hold)
	}
	ok, hold, err = l.tryAcquireAdHocCapSlot(ctx, "run-adhoc-2", "lane-adhoc-2", "item-adhoc-2", "fixture", "", "triage", "")
	if err != nil {
		t.Fatal(err)
	}
	if ok || !strings.Contains(hold, "backend cap fixture (1/1)") {
		t.Fatalf("second ad-hoc slot: ok=%v hold=%q, want refused at backend cap fixture (1/1)", ok, hold)
	}

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	claim := Decision{ItemID: "item-claim-1", RunRequest: &run.Request{RunID: "run-claim-1", Backend: "fixture", Seat: "build"}}
	var capHold string
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var cErr error
		_, capHold, _, cErr = l.checkAtomicBackendSeatCaps(rd, time.Now(), nil, nil, nil, claim)
		return cErr
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(capHold, "fixture") {
		t.Fatalf("atomic claim capHold = %q, want a hold naming backend fixture", capHold)
	}
}

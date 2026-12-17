package planner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/amendment"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A design-seat run that exited normal-exit and recorded an amendment, with no landing or
// refusal, completed its outcome. The answered-run set is read from the store exactly as the
// planner reads it, so the path from the recorded amendment to the hold decision is covered.
// The item must not be held as run-link-missing: it is not a retry, so it is eligible for
// immediate re-dispatch.
func TestNormalExitAmendedDesignRunIsNotHeldRunLinkMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const designRun = "run-design-amend"
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var itemID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Amend the request for the design seat."),
			Title:       "Amended design run",
			Criteria:    []string{"first criterion", "second criterion"},
			Workflow:    "single-worker@v1",
			Seat:        "build",
			FiledBy:     "whale",
			Destination: item.Destination{To: "last"},
			At:          now,
		})
		if err != nil {
			return err
		}
		itemID = res.ID
		_, err = item.RecordAmendment(ctx, tx, item.AmendmentInput{
			ItemID:      itemID,
			DesignRunID: designRun,
			Statement:   []byte(`{"reasons":[{"flaw":"F1","evidence":"criterion is ambiguous"}],"scope":["Amend the request"],"criteria":{"c5":{"action":"keep"},"c6":{"action":"keep"}}}`),
			At:          now.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("setup WriteTx: %v", err)
	}

	var recorded map[string]bool
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		recorded, err = amendment.ReadAnsweredRewriteRunsForItems(r, []string{itemID})
		return err
	}); err != nil {
		t.Fatalf("ReadAnsweredRewriteRunsForItems: %v", err)
	}
	if !recorded[designRun] {
		t.Fatalf("the recorded amendment's run is not named as answered: %v", recorded)
	}

	planFor := func(answered map[string]bool) *planner {
		return &planner{
			Latest:         map[string]string{itemID: designRun},
			LatestFinished: map[string]string{itemID: designRun},
			Priors: map[string][]policyPkg.PriorRun{itemID: {{
				RunID:    designRun,
				Finished: true,
				State:    run.StateExited,
				EndCause: run.EndNormalExit,
				Node:     "design",
			}}},
			History:             runHistory{Known: map[string]bool{itemID: true}, Endings: map[string]RefusalPayload{}},
			answeredRewriteRuns: answered,
		}
	}

	answered := planFor(recorded)
	if answered.mayBeARetry(itemID) {
		t.Fatal("a design run that recorded an amendment is treated as a retry; the item would be held")
	}

	// Control: the same normal-exit run with no recorded answer is a retry candidate and holds
	// as run-link-missing, which is the defect this reproduces when the answer is not read.
	unrecorded := planFor(nil)
	if !unrecorded.mayBeARetry(itemID) {
		t.Fatal("control: a normal-exit run with no recorded answer should be a retry candidate")
	}
	if got := unrecorded.retryHoldReason(itemID); !strings.HasPrefix(got, drainmodel.ReasonRunLinkMissing+":") {
		t.Fatalf("control hold reason = %q, want run-link-missing", got)
	}
}

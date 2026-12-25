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

// A design answer that landed and whose conflict has since closed is still a completed
// settlement. Once the conflict closes, its row leaves the answered status, but the answering
// design run and its recorded answer stay on the row. The answered-run set must keep that run,
// or the build item is held as run-link-missing and the suggested retry refuses it because the
// conflict is closed: the deadlock this reproduces. A closed conflict with no recorded answer
// is not a settlement, and its run stays a retry candidate.
func TestClosedConflictWithLandedDesignAnswerIsNotHeldRunLinkMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		buildRun    = "run-build-blocked"
		designRun   = "run-design-answer"
		checkRun    = "run-design-check"
		unansweredR = "run-design-unanswered"
	)
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var itemID string
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		res, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Build the blocked change once the design answer lands."),
			Title:       "Closed conflict with landed design answer",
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
		base := item.Conflict{
			ConflictID:  "conflict-closed-answer",
			ItemID:      itemID,
			RunID:       buildRun,
			Text:        "requires a design answer",
			WaitingOn:   "design",
			DesignRunID: designRun,
			AnswerHead:  "c0d3b6a28e5",
			Status:      "answered",
		}
		if err := item.RecordConflict(tx, base, now.Add(time.Minute)); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome)
VALUES (?,2,'answer',?,'passed'), (?,2,'check',?,'passed'), (?,3,'check',?,'passed')`,
			itemID, designRun, itemID, checkRun, itemID, unansweredR); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq)
VALUES ('land-check',?,?,'v','landed','base',?,'trunk-before','trunk-after',1)`, itemID, checkRun, base.AnswerHead); err != nil {
			return err
		}
		closed := base
		closed.Status = "closed"
		closed.WaitingOn = "build"
		return item.RecordConflict(tx, closed, now.Add(2*time.Minute))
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
		t.Fatalf("a closed conflict with a landed design answer is not a settled run: %v", recorded)
	}

	// A recorded gate pass prevents the generic passed-node exemption.
	planFor := func(latest string, answered map[string]bool) *planner {
		return &planner{
			Latest:         map[string]string{itemID: latest},
			LatestFinished: map[string]string{itemID: latest},
			Priors: map[string][]policyPkg.PriorRun{itemID: {{
				RunID:       latest,
				Finished:    true,
				State:       run.StateExited,
				EndCause:    run.EndNormalExit,
				Node:        "check",
				NodeOutcome: "passed",
			}}},
			History:             runHistory{Known: map[string]bool{itemID: true}, GateResults: map[string]string{latest: "pass"}},
			answeredRewriteRuns: answered,
		}
	}

	for _, latest := range []string{designRun, checkRun} {
		if planFor(latest, recorded).mayBeARetry(itemID) {
			t.Errorf("closed conflict's settled run %s would be held as a retry", latest)
		}
	}

	// A later passed check from another attempt was not part of this settlement.
	control := planFor(unansweredR, recorded)
	if !control.mayBeARetry(itemID) {
		t.Fatal("control: a run with no recorded settlement should be a retry candidate")
	}
	if got := control.retryHoldReason(itemID); !strings.HasPrefix(got, drainmodel.ReasonRunLinkMissing+":") {
		t.Fatalf("control hold reason = %q, want run-link-missing", got)
	}
}

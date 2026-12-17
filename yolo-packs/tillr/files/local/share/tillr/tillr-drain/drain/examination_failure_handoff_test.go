package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// A settlement failure held as an item fault records its underlying error string in both the
// fault detail and the run's handoff.jsonl, so the hold is never silent. An error whose message
// is empty is still named by its type.
func TestExaminationSettleFailureRecordsErrorCauseInHandoffAndFault(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		cause error
		want  string
	}{
		{name: "message", cause: Externalf("the settle step could not read the candidate record"), want: "the settle step could not read the candidate record"},
		{name: "empty message", cause: errors.New(""), want: "*errors.errorString with an empty error message"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRefusalLoopFixtureWithLanes(t, 1, "item-a")
			loop := f.loop(t, &recordingSteps{}, noopStager{})
			const runID = "run-item-a-a1"
			d := Decision{
				ItemID:     "item-a",
				LaneID:     "lane-1",
				RunRequest: &run.Request{ItemID: "item-a", RunID: runID, LaneID: "lane-1"},
			}
			if err := loop.holdExaminationFailure(context.Background(), d, &pendingWork{Decision: d}, ActionSettle, tc.cause); err != nil {
				t.Fatalf("holdExaminationFailure = %v, want the failure held without escaping", err)
			}

			fault, held := faultOf(t, f, "item-a")
			if !held || fault.Reason != ReasonSettleFailed {
				t.Fatalf("fault = (%v, %+v), want %s", held, fault, ReasonSettleFailed)
			}
			if strings.TrimSpace(fault.Detail) == "" || !strings.Contains(fault.Detail, tc.want) {
				t.Fatalf("fault detail %q does not carry the error cause %q", fault.Detail, tc.want)
			}

			raw, err := os.ReadFile(filepath.Join(RunDir(f.root, runID), handoffTimingFile))
			if err != nil {
				t.Fatalf("reading handoff.jsonl: %v", err)
			}
			var rec struct {
				Phase  string `json:"phase"`
				Step   string `json:"step"`
				Reason string `json:"reason"`
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &rec); err != nil {
				t.Fatalf("decoding handoff.jsonl record %q: %v", raw, err)
			}
			if rec.Phase != "hold_examination_failure" || rec.Step != ActionSettle || rec.Reason != ReasonSettleFailed {
				t.Fatalf("handoff record = %+v, want hold_examination_failure for %s", rec, ReasonSettleFailed)
			}
			if strings.TrimSpace(rec.Error) == "" || !strings.Contains(rec.Error, tc.want) {
				t.Fatalf("handoff error %q does not carry the error cause %q", rec.Error, tc.want)
			}
			if rec.Detail != fault.Detail {
				t.Fatalf("handoff detail %q != fault detail %q", rec.Detail, fault.Detail)
			}
		})
	}
}

package planner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr/store"
)

// TestParkedLandResumeIsTheReturnedRunAttempt pins that a returned run which parked on an
// answered, undelivered land call is recognised as parked, so its resume is named after the
// returned run's attempt, not a new ordinal.
func TestParkedLandResumeIsTheReturnedRunAttempt(t *testing.T) {
	t.Parallel()
	const item = "item-land-resume"
	returned := drainmodel.AttemptRunID(item, 3)
	offers := map[string]string{"call-land": returned}
	parked := parkedLandRunsFor(offers, map[string]bool{"call-land": true}, map[string]bool{})
	p := &planner{History: runHistory{parkedLandRuns: parked}}
	if attempt, ok := p.parkedLandAttempt(item, ReturnedEnding{RunID: returned}); !ok || attempt != 3 {
		t.Fatalf("returned run %s parked attempt = (%d, %v), want (3, true)", returned, attempt, ok)
	}
	resumed := drainmodel.ResumedRunID(item, returned)
	if got := drainmodel.AttemptFromRunID(item, resumed); got != 3 {
		t.Fatalf("resumed run %s has attempt %d, want the returned run's attempt 3", resumed, got)
	}
}

// TestNonLandResumeOpensFreshAttempt pins that a resume which is not a parked land call
// (no land call offered, or one already delivered or closed) is not parked, and that its
// dispatch still opens a fresh attempt ordinal from nextAttempt.
func TestNonLandResumeOpensFreshAttempt(t *testing.T) {
	t.Parallel()
	const item = "item-land-resume"
	returned := drainmodel.AttemptRunID(item, 3)
	cases := map[string]struct {
		offers   map[string]string
		answered map[string]bool
		settled  map[string]bool
	}{
		"no land call":    {offers: map[string]string{}, answered: map[string]bool{}, settled: map[string]bool{}},
		"unanswered land": {offers: map[string]string{"call-land": returned}, answered: map[string]bool{}, settled: map[string]bool{}},
		"delivered land":  {offers: map[string]string{"call-land": returned}, answered: map[string]bool{"call-land": true}, settled: map[string]bool{"call-land": true}},
	}
	for name, c := range cases {
		parked := parkedLandRunsFor(c.offers, c.answered, c.settled)
		p := &planner{
			History: runHistory{parkedLandRuns: parked},
			Priors: map[string][]policyPkg.PriorRun{item: {
				{RunID: drainmodel.AttemptRunID(item, 1)},
				{RunID: drainmodel.AttemptRunID(item, 2)},
				{RunID: returned},
			}},
		}
		if attempt, ok := p.parkedLandAttempt(item, ReturnedEnding{RunID: returned}); ok {
			t.Fatalf("%s: returned run %s parked attempt = %d, want no parked call", name, returned, attempt)
		}
		if got := p.nextAttempt(item); got != 4 {
			t.Fatalf("%s: resumed-worker dispatch attempt = %d, want a fresh attempt 4", name, got)
		}
	}
}

// A verifier return resumes the writer session that owns the open land call. Its attempt
// must come from that writer session, not from counting the verifier as a fresh attempt.
func TestParkedLandResumeUsesWriterSessionAttempt(t *testing.T) {
	t.Parallel()
	const item = "item-land-verifier-return"
	writer := drainmodel.AttemptRunID(item, 3) + "-n1"
	verifier := drainmodel.AttemptRunID(item, 3) + "-n2"
	p := &planner{History: runHistory{parkedLandRuns: map[string]bool{writer: true}}}
	returned := ReturnedEnding{
		RunID: verifier,
		WorkerSession: &flowgraph.WorkerSession{
			RunID: writer, Attempt: 3,
		},
	}
	if attempt, ok := p.parkedLandAttempt(item, returned); !ok || attempt != 3 {
		t.Fatalf("verifier return parked attempt = (%d, %v), want writer attempt (3, true)", attempt, ok)
	}
}

// TestFoldParkedLandRunsReadsStore pins that the land-call status query runs against a real
// store and that an offer with no recorded answer parks nothing.
func TestFoldParkedLandRunsReadsStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	history := runHistory{parkedLandRuns: map[string]bool{}}
	offers := map[string]string{"call-unanswered": drainmodel.AttemptRunID("item-land-resume", 3)}
	if err := st.ReadTx(ctx, func(r *store.Reader) error {
		return foldParkedLandRuns(r, &history, offers)
	}); err != nil {
		t.Fatalf("foldParkedLandRuns: %v", err)
	}
	if len(history.parkedLandRuns) != 0 {
		t.Fatalf("an unanswered land call parked a run: %v", history.parkedLandRuns)
	}
}

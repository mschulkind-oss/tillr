package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr/store"
)

// cutoffSplitFixture ranks item-m2 inside the v0.9 cutoff and item-post behind it, then sets the
// cutoff. item-post is therefore held behind the cutoff, and item-m2 sits above it.
func cutoffSplitFixture(t *testing.T) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l := passFixture(t, "item-m2", "item-post")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id WHEN 'item-m2' THEN 'am' WHEN 'item-post' THEN 'b' ELSE '' END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m2' THEN 'v0.9: Reliable local storage'
				WHEN 'item-post' THEN 'v1.0: Offline client'
				ELSE '' END`)
		return err
	})
	if _, _, err := SetReleaseCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetReleaseCutoff(v0.9): %v", err)
	}
	return f, l
}

// whySummaryAt reads the why summary of the fixture store.
func whySummaryAt(t *testing.T, f refusalLoopFixture, l *Loop) WhySummary {
	t.Helper()
	s := openFixture(t, f.storePath)
	defer s.Close()
	var summary WhySummary
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		answer, err := Why(r, Pass{}, l.cfg.Policy, nil)
		summary = answer.Summary
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

// Cutoff stalled: item-m2 above the cutoff has no lane, so it is stuck; item-post is below.
func TestWhySplitsSummaryStalledAboveCutoff(t *testing.T) {
	f, l := cutoffSplitFixture(t)
	summary := whySummaryAt(t, f, l)
	if summary.AboveCutoff == nil || summary.BelowCutoff == nil {
		t.Fatalf("summary split missing with cutoff active: above=%+v below=%+v", summary.AboveCutoff, summary.BelowCutoff)
	}
	if summary.AboveCutoff.StuckHeld != 1 || summary.AboveCutoff.Running != 0 || summary.AboveCutoff.Ready != 0 {
		t.Fatalf("above cutoff = %+v, want one stuck hold and nothing running or ready", summary.AboveCutoff)
	}
	if summary.BelowCutoff.Held != 1 {
		t.Fatalf("below cutoff = %+v, want held 1", summary.BelowCutoff)
	}
	if got := summary.AboveCutoff.Banner(); !strings.Contains(got, "Cutoff NOT reached: 1 items stuck in holds above cutoff") {
		t.Fatalf("banner = %q", got)
	}
	if !strings.Contains(summary.String(), "cutoff split: above cutoff [running 0, ready 0, stuck 1, blocked 0]; below cutoff [held 1]") {
		t.Fatalf("text summary lacks split: %q", summary.String())
	}
}

// Cutoff reached: with a lane idle, item-m2 above the cutoff is dispatchable, so nothing is stuck.
func TestWhySplitsSummaryReachedAboveCutoff(t *testing.T) {
	f, l := cutoffSplitFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','idle')`)
		return err
	})
	summary := whySummaryAt(t, f, l)
	if summary.AboveCutoff == nil || summary.BelowCutoff == nil {
		t.Fatalf("summary split missing with cutoff active")
	}
	if summary.AboveCutoff.StuckHeld != 0 {
		t.Fatalf("above cutoff = %+v, want no stuck holds", summary.AboveCutoff)
	}
	if summary.AboveCutoff.Running+summary.AboveCutoff.Ready != 1 {
		t.Fatalf("above cutoff = %+v, want item-m2 running or ready", summary.AboveCutoff)
	}
	if summary.BelowCutoff.Held != 1 {
		t.Fatalf("below cutoff = %+v, want held 1", summary.BelowCutoff)
	}
	if strings.Contains(summary.String(), "Cutoff NOT reached") {
		t.Fatalf("banner printed with cutoff reached: %q", summary.String())
	}
	if banner := (cutoffsplit.AboveCounts{}).Banner(); banner != "" {
		t.Fatalf("zero stuck banner = %q, want none", banner)
	}
}

// No cutoff: the split is absent from the summary and its text.
func TestWhySummaryOmitsSplitWithoutCutoff(t *testing.T) {
	f, l := passFixture(t, "item-m2")
	summary := whySummaryAt(t, f, l)
	if summary.AboveCutoff != nil || summary.BelowCutoff != nil {
		t.Fatalf("split without cutoff: above=%+v below=%+v", summary.AboveCutoff, summary.BelowCutoff)
	}
	if strings.Contains(summary.String(), "cutoff split") {
		t.Fatalf("text summary has split without cutoff: %q", summary.String())
	}
}

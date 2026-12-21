package drain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyBehindCutoffMarkerKeepsOtherHoldReason(t *testing.T) {
	row := WhyRow{Reason: "question-owner", Why: "waiting for an answer"}
	markWhyRowBehindCutoff(&row)
	if !row.BehindCutoff || !strings.Contains(row.Reason, "question-owner") || !strings.Contains(row.Reason, "[behind-cutoff]") {
		t.Fatalf("marked row = %+v", row)
	}
	if !strings.Contains(row.TableReason(), "[behind-cutoff]") || !strings.Contains(row.Why, "waiting for an answer") {
		t.Fatalf("marked presentation = %+v", row)
	}
}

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
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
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

// whySummaryJSONAt marshals the why summary of the fixture store and decodes its top-level keys.
func whySummaryJSONAt(t *testing.T, f refusalLoopFixture, l *Loop) map[string]json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(whySummaryAt(t, f, l))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Cutoff stalled: the --json summary carries the Cutoff NOT reached banner, the same text as the
// text summary's banner line.
func TestWhySummaryJSONCarriesCutoffBannerWhenStalled(t *testing.T) {
	f, l := cutoffSplitFixture(t)
	got := whySummaryJSONAt(t, f, l)
	var banner string
	if err := json.Unmarshal(got["cutoff_banner"], &banner); err != nil {
		t.Fatalf("--json summary has no cutoff_banner: %v", err)
	}
	want := "Cutoff NOT reached: 1 items stuck in holds above cutoff"
	if banner != want {
		t.Fatalf("cutoff_banner = %q, want %q", banner, want)
	}
	if !strings.Contains(whySummaryAt(t, f, l).String(), want) {
		t.Fatalf("text summary lacks the banner %q", want)
	}
}

// Cutoff reached: the --json summary has no cutoff_banner.
func TestWhySummaryJSONOmitsCutoffBannerWhenReached(t *testing.T) {
	f, l := cutoffSplitFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','idle')`)
		return err
	})
	got := whySummaryJSONAt(t, f, l)
	if _, ok := got["cutoff_banner"]; ok {
		t.Fatalf("--json summary carries cutoff_banner with cutoff reached: %s", got["cutoff_banner"])
	}
	if _, ok := got["above_cutoff"]; !ok {
		t.Fatal("--json summary lost above_cutoff with cutoff reached")
	}
}

// No cutoff: the --json summary has neither the split nor a cutoff_banner.
func TestWhySummaryJSONOmitsCutoffBannerWithoutCutoff(t *testing.T) {
	f, l := passFixture(t, "item-m2")
	got := whySummaryJSONAt(t, f, l)
	for _, key := range []string{"above_cutoff", "below_cutoff", "cutoff_banner"} {
		if _, ok := got[key]; ok {
			t.Fatalf("--json summary carries %q without a cutoff: %s", key, got[key])
		}
	}
}

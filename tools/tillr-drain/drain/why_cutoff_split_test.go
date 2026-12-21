package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/cutoffsplit"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-item/item"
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

// stalledCutoffSplitFixture adds a genuine blocker to the above-cutoff item. A missing lane is
// capacity pressure, not a stuck hold, so stalled-summary tests must not use it as the blocker.
func stalledCutoffSplitFixture(t *testing.T) (refusalLoopFixture, *Loop) {
	t.Helper()
	f, l := cutoffSplitFixture(t)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return item.RecordConflict(tx, item.Conflict{
			ConflictID: "conflict-item-m2",
			ItemID:     "item-m2",
			RunID:      "run-item-m2-a1",
			Status:     "whale",
			WaitingOn:  "whale",
			Text:       "needs a coordinated decision",
		}, l.cfg.Now())
	})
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

// Cutoff stalled: item-m2 above the cutoff has a genuine hold; item-post is below.
func TestWhySplitsSummaryStalledAboveCutoff(t *testing.T) {
	f, l := stalledCutoffSplitFixture(t)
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
	if !strings.Contains(summary.String(), "cutoff split: above cutoff [running 0, ready 0, capacity wait 0, stuck 1, blocked 0]; below cutoff [held 1]") {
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
	f, l := stalledCutoffSplitFixture(t)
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

func TestObserveCutoffStalledReusesPassSnapshotFor650Items(t *testing.T) {
	const itemCount = 650
	ids := make([]string, itemCount)
	for i := range ids {
		ids[i] = fmt.Sprintf("item-cutoff-%03d", i)
	}
	f := newRefusalLoopFixtureWithLanes(t, 1, ids...)
	l := f.loop(t, &recordingSteps{}, &itemContentStager{})
	l.cfg.TmpUsagePath = t.TempDir()
	l.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}
	holdWALKeeper(t, f.storePath)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for i, id := range ids {
			milestone := "v0.9: Reliable local storage"
			if i >= itemCount/2 {
				milestone = "v1.0: Offline client"
			}
			if _, err := tx.Exec(`UPDATE items SET rank = ?, roadmap_milestone = ? WHERE item_id = ?`,
				fmt.Sprintf("%04d", i), milestone, id); err != nil {
				return err
			}
		}
		return nil
	})
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
	}
	plans := mustPlan(t, l)
	if len(plans) != itemCount {
		t.Fatalf("planned items = %d, want %d", len(plans), itemCount)
	}
	if plans[0].cutoffSnapshot == nil {
		t.Fatal("pass did not retain cutoff membership for the observer")
	}
	for i := range plans {
		plans[i].decision.Action = ActionHold
		plans[i].decision.Reason = ReasonConflictWhale
		plans[i].decision.From = "held"
	}
	// Removing state.db after planning proves the observer uses the pass snapshot rather
	// than reopening the store and rescanning membership or dispatch declines.
	if err := os.Rename(f.storePath, f.storePath+".planned"); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := l.observeCutoffStalled(context.Background(), plans, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("observeCutoffStalled took %s with 650 snapshot plans, want well under 250ms", elapsed)
	}
	sample, ok := latestCutoffStalledSample(t, context.Background(), f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("latest cutoff sample = (%+v, %v), want stalled", sample, ok)
	}
	var fact storelog.CutoffStalledFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.Cutoff != "v0.9" || fact.StuckHeld != itemCount/2 || fact.BelowHeld != itemCount/2 {
		t.Fatalf("cutoff snapshot fact = %+v, want 325 items on each side of v0.9", fact)
	}
}

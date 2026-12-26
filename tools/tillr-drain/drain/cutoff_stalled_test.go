package drain

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/store"
)

// cutoffStalledFixture ranks item-m2 inside the v0.9 cutoff and item-post behind it, then sets
// the cutoff, so a stuck hold on item-m2 is above the cutoff and item-post is held behind it.
func cutoffStalledFixture(t *testing.T) (refusalLoopFixture, *Loop) {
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
	seedMilestoneIDs(t, f.storePath)
	if _, _, err := SetCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetCutoff(v0.9): %v", err)
	}
	return f, l
}

// latestCutoffStalledSample reads the newest drain.cutoff-stalled sample from telemetry.db.
func latestCutoffStalledSample(t *testing.T, ctx context.Context, storePath string) (telemetrydb.Sample, bool) {
	t.Helper()
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadWindow(ctx, 0, math.MaxInt64, storelog.CutoffStalledKind, storelog.CutoffStalledClearedKind)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) == 0 {
		return telemetrydb.Sample{}, false
	}
	return samples[len(samples)-1], true
}

// TestObserveCutoffStalledWhenStuckHoldsRemainAboveCutoff pins the stalled case: nothing runs
// or is ready above the cutoff, a conflict hold sits above it, and the item behind it is held
// by the cutoff. The alert names the stuck item.
func TestObserveCutoffStalledWhenStuckHoldsRemainAboveCutoff(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	plans := []plannedApplication{
		{decision: Decision{ItemID: "item-m2", Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}},
		{decision: Decision{ItemID: "item-post", Action: ActionHold, Reason: ReasonHeldBehindMilestoneCutoff + " v0.9", Position: "queued"}},
	}
	if err := l.observeCutoffStalled(ctx, plans, at); err != nil {
		t.Fatal(err)
	}
	sample, ok := latestCutoffStalledSample(t, ctx, f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("latest cutoff sample = (%+v, %v), want %q", sample, ok, storelog.CutoffStalledKind)
	}
	var fact storelog.CutoffStalledFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.Cutoff != "v0.9" || fact.StuckHeld != 1 || fact.BelowHeld != 1 || fact.Running != 0 || fact.Ready != 0 {
		t.Fatalf("CutoffStalledFact = %+v, want cutoff v0.9, stuck 1, below 1, running 0, ready 0", fact)
	}
	if len(fact.StuckHeldIDs) != 1 || fact.StuckHeldIDs[0] != "item-m2" {
		t.Fatalf("stuck ids = %v, want [item-m2]", fact.StuckHeldIDs)
	}
}

// TestObserveCutoffStalledClearsWhenCutoffReached pins the reached case: an item above the
// cutoff is ready, so the drain is not stalled and the stalled condition clears.
func TestObserveCutoffStalledClearsWhenCutoffReached(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stalled := []plannedApplication{
		{decision: Decision{ItemID: "item-m2", Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}},
	}
	if err := l.observeCutoffStalled(ctx, stalled, at); err != nil {
		t.Fatal(err)
	}
	reached := []plannedApplication{
		{decision: Decision{ItemID: "item-m2", Action: ActionDispatch, Position: "queued"}},
	}
	if err := l.observeCutoffStalled(ctx, reached, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	sample, ok := latestCutoffStalledSample(t, ctx, f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledClearedKind {
		t.Fatalf("latest cutoff sample after reach = (%+v, %v), want %q", sample, ok, storelog.CutoffStalledClearedKind)
	}
}

// TestObserveCutoffStalledSilentWithoutCutoff pins that no cutoff means no sample.
func TestObserveCutoffStalledSilentWithoutCutoff(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-m2")
	plans := []plannedApplication{
		{decision: Decision{ItemID: "item-m2", Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}},
	}
	if err := l.observeCutoffStalled(ctx, plans, time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if _, ok := latestCutoffStalledSample(t, ctx, f.storePath); ok {
		t.Fatal("cutoff-stalled sample written with no milestone cutoff set")
	}
}

// TestWhySummarySplitsAboveAndBelowCutoff pins the why summary split: item-post is held behind
// the cutoff and counts below it, and the above-cutoff half is present only with a cutoff.
func TestWhySummarySplitsAboveAndBelowCutoff(t *testing.T) {
	f, _ := cutoffStalledFixture(t)
	lanes := []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		ans, err := Why(r, Pass{AvailableLanes: &lanes}, nil, nil)
		if err != nil {
			return err
		}
		sum := ans.Summary
		if sum.AboveCutoff == nil || sum.BelowCutoff == nil {
			t.Fatalf("summary has no cutoff split with cutoff v0.9 active: %+v", sum)
		}
		if sum.BelowCutoff.Held != 1 {
			t.Fatalf("below_cutoff.held = %d, want 1 (item-post)", sum.BelowCutoff.Held)
		}
		if sum.AboveCutoff.StuckHeld != 0 && len(sum.AboveCutoff.StuckHeldIDs) != sum.AboveCutoff.StuckHeld {
			t.Fatalf("stuck ids %v do not match stuck count %d", sum.AboveCutoff.StuckHeldIDs, sum.AboveCutoff.StuckHeld)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestWhySummaryJSONCarriesCutoffSplit pins the --json contract: above_cutoff and below_cutoff
// appear only with a cutoff active.
func TestWhySummaryJSONCarriesCutoffSplit(t *testing.T) {
	f, _ := cutoffStalledFixture(t)
	lanes := []string{"lane-1", "lane-2", "lane-3", "lane-4"}
	s := openFixture(t, f.storePath)
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		ans, err := Why(r, Pass{AvailableLanes: &lanes}, nil, nil)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(ans.Summary)
		if err != nil {
			return err
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			return err
		}
		for _, key := range []string{"above_cutoff", "below_cutoff"} {
			if _, ok := got[key]; !ok {
				t.Fatalf("--json summary missing %q: %s", key, raw)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestObserveCutoffStalledRecordsStuckSetChange pins that a stall whose stuck set changes is
// re-recorded, so the latest stalled sample names the items blocking the cutoff now, and a
// stall whose set is unchanged records nothing new.
func TestObserveCutoffStalledRecordsStuckSetChange(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stuck := func(ids ...string) []plannedApplication {
		var plans []plannedApplication
		for _, id := range ids {
			plans = append(plans, plannedApplication{decision: Decision{ItemID: id, Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}})
		}
		return plans
	}
	if err := l.observeCutoffStalled(ctx, stuck("item-m2", "item-n2"), at); err != nil {
		t.Fatal(err)
	}
	if err := l.observeCutoffStalled(ctx, stuck("item-m2", "item-n2"), at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := l.observeCutoffStalled(ctx, stuck("item-n2"), at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	sample, ok := latestCutoffStalledSample(t, ctx, f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("latest cutoff sample = (%+v, %v), want %q", sample, ok, storelog.CutoffStalledKind)
	}
	var fact storelog.CutoffStalledFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if len(fact.StuckHeldIDs) != 1 || fact.StuckHeldIDs[0] != "item-n2" {
		t.Fatalf("stuck ids after the set changed = %v, want [item-n2]", fact.StuckHeldIDs)
	}
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(f.storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	samples, err := r.ReadWindow(ctx, 0, math.MaxInt64, storelog.CutoffStalledKind)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 {
		t.Fatalf("stalled samples = %d, want 2 (first stall, then the changed set; the unchanged repeat adds none)", len(samples))
	}
}

// TestObserveCutoffStalledKeepsOriginalStallStartWhenBlockersChange pins that blocker churn does
// not restart a continuing stall: each update names the current stuck IDs, but is recorded at the
// original stall start, so the watch rule's ten-minute wait still runs from when the stall began.
func TestObserveCutoffStalledKeepsOriginalStallStartWhenBlockersChange(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stuck := func(ids ...string) []plannedApplication {
		var plans []plannedApplication
		for _, id := range ids {
			plans = append(plans, plannedApplication{decision: Decision{ItemID: id, Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}})
		}
		return plans
	}
	steps := []struct {
		at  time.Duration
		ids []string
	}{
		{0, []string{"item-m2"}},
		{4 * time.Minute, []string{"item-n2"}},
		{8 * time.Minute, []string{"item-o2"}},
		{12 * time.Minute, []string{"item-p2"}},
	}
	for _, s := range steps {
		if err := l.observeCutoffStalled(ctx, stuck(s.ids...), at.Add(s.at)); err != nil {
			t.Fatal(err)
		}
	}
	sample, ok := latestCutoffStalledSample(t, ctx, f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("latest cutoff sample = (%+v, %v), want %q", sample, ok, storelog.CutoffStalledKind)
	}
	if want := at.UnixMilli(); sample.TS != want {
		t.Fatalf("latest stalled sample TS = %d, want original stall start %d (blocker churn restarted the wait)", sample.TS, want)
	}
	var fact storelog.CutoffStalledFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if len(fact.StuckHeldIDs) != 1 || fact.StuckHeldIDs[0] != "item-p2" {
		t.Fatalf("stuck ids after the churn = %v, want [item-p2]", fact.StuckHeldIDs)
	}
}

// TestObserveCutoffStalledRecordsStuckCountChangeWithSameIDs pins that a sixth stuck item, which
// leaves the five reported IDs unchanged, is still recorded so the alert reports the current count.
func TestObserveCutoffStalledRecordsStuckCountChangeWithSameIDs(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stuck := func(ids ...string) []plannedApplication {
		var plans []plannedApplication
		for _, id := range ids {
			plans = append(plans, plannedApplication{decision: Decision{ItemID: id, Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}})
		}
		return plans
	}
	five := []string{"item-a", "item-b", "item-c", "item-d", "item-e"}
	if err := l.observeCutoffStalled(ctx, stuck(five...), at); err != nil {
		t.Fatal(err)
	}
	if err := l.observeCutoffStalled(ctx, stuck(append(five, "item-f")...), at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	sample, ok := latestCutoffStalledSample(t, ctx, f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("latest cutoff sample = (%+v, %v), want %q", sample, ok, storelog.CutoffStalledKind)
	}
	var fact storelog.CutoffStalledFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.StuckHeld != 6 {
		t.Fatalf("stuck count after a sixth stuck item = %d, want 6", fact.StuckHeld)
	}
	if want := at.UnixMilli(); sample.TS != want {
		t.Fatalf("count update TS = %d, want original stall start %d", sample.TS, want)
	}
}

// runningBelowCutoff is a below-cutoff item whose run is live: its decision is a dispatch from
// running, which the loop counts as running wherever the item sits.
func runningBelowCutoff(itemID string) plannedApplication {
	return plannedApplication{decision: Decision{ItemID: itemID, Action: ActionDispatch, From: "running", To: "running", Position: "running"}}
}

// TestObserveCutoffStalledSilentWhileBelowCutoffRunIsLive pins that a running item below the
// cutoff keeps the stall condition clear: stuck holds sit above the cutoff, nothing runs or is
// ready above it, but a below-cutoff run is live, so no stall is recorded.
func TestObserveCutoffStalledSilentWhileBelowCutoffRunIsLive(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	plans := []plannedApplication{
		{decision: Decision{ItemID: "item-m2", Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}},
		runningBelowCutoff("item-post"),
	}
	if err := l.observeCutoffStalled(ctx, plans, at); err != nil {
		t.Fatal(err)
	}
	if sample, ok := latestCutoffStalledSample(t, ctx, f.storePath); ok {
		t.Fatalf("stall recorded while a below-cutoff run is live: %+v", sample)
	}
}

// TestObserveCutoffStalledClearsWhenBelowCutoffRunStartsAndRecordsWhenItEnds pins the transitions:
// an open stall clears when a below-cutoff run starts, and is recorded again once that run ends
// with nothing running or ready anywhere in the loop. The event carries the zero loop counts.
func TestObserveCutoffStalledClearsWhenBelowCutoffRunStartsAndRecordsWhenItEnds(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	stuck := plannedApplication{decision: Decision{ItemID: "item-m2", Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}}
	held := plannedApplication{decision: Decision{ItemID: "item-post", Action: ActionHold, Reason: ReasonHeldBehindMilestoneCutoff + " v0.9", Position: "queued"}}
	if err := l.observeCutoffStalled(ctx, []plannedApplication{stuck, held}, t0); err != nil {
		t.Fatal(err)
	}
	if sample, ok := latestCutoffStalledSample(t, ctx, f.storePath); !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("stall not recorded before run starts: (%+v, %v)", sample, ok)
	}
	if err := l.observeCutoffStalled(ctx, []plannedApplication{stuck, runningBelowCutoff("item-post")}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if sample, ok := latestCutoffStalledSample(t, ctx, f.storePath); !ok || sample.Kind != storelog.CutoffStalledClearedKind {
		t.Fatalf("stall not cleared when below-cutoff run starts: (%+v, %v)", sample, ok)
	}
	if err := l.observeCutoffStalled(ctx, []plannedApplication{stuck, held}, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	sample, ok := latestCutoffStalledSample(t, ctx, f.storePath)
	if !ok || sample.Kind != storelog.CutoffStalledKind {
		t.Fatalf("stall not recorded after below-cutoff run ends: (%+v, %v)", sample, ok)
	}
	var fact storelog.CutoffStalledFact
	if err := json.Unmarshal(sample.Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.LoopRunning != 0 || fact.LoopReady != 0 || fact.StuckHeld != 1 {
		t.Fatalf("CutoffStalledFact = %+v, want loop_running 0, loop_ready 0, stuck 1", fact)
	}
}

// TestObserveCutoffStalledSilentWhileBelowCutoffItemIsReady pins that a ready item below the
// cutoff also keeps the condition clear, since the loop counts ready work on both sides.
func TestObserveCutoffStalledSilentWhileBelowCutoffItemIsReady(t *testing.T) {
	ctx := context.Background()
	f, l := cutoffStalledFixture(t)
	plans := []plannedApplication{
		{decision: Decision{ItemID: "item-m2", Action: ActionHold, Reason: ReasonConflictWhale, Position: "queued"}},
		{decision: Decision{ItemID: "item-post", Action: ActionDispatch, Position: "queued"}},
	}
	if err := l.observeCutoffStalled(ctx, plans, time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if sample, ok := latestCutoffStalledSample(t, ctx, f.storePath); ok {
		t.Fatalf("stall recorded while a below-cutoff item is ready: %+v", sample)
	}
}

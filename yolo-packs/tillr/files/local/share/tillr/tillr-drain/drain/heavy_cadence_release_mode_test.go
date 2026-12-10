package drain

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHeavyCadenceSkipsBetweenThresholdsAndRunsAtThreshold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 60,
			"commit_threshold": 2
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	steps := heavyTestSteps{
		judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			calls.Add(1)
			return []HeavyCheck{{CheckID: "e2e", Result: "pass"}}, nil
		},
	}
	gp, _, err := ReadGatePolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	l := &Loop{
		gatePolicy: gp,
		cfg: LoopConfig{
			Root: root, Store: storePath, LaneRoot: t.TempDir(),
			Lanes: []string{"lane-1"}, Steps: steps, Report: io.Discard,
			Now: func() time.Time { return now },
		},
	}

	// Commit 1: first run ever (LastRunAt is zero) -> interval elapsed -> runs.
	c1 := heavyCommit(t, root, "c1")
	if err := l.startHeavy(ctx, c1); err != nil {
		t.Fatalf("startHeavy c1: %v", err)
	}
	l.heavyState.WG.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls after c1 = %d, want 1", got)
	}

	// Commit 2 (5 min later, 1 commit since c1 < threshold 2): skipped by cadence.
	now = now.Add(5 * time.Minute)
	c2 := heavyCommit(t, root, "c2")
	if err := l.startHeavy(ctx, c2); err != nil {
		t.Fatalf("startHeavy c2: %v", err)
	}
	l.heavyState.WG.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls after c2 = %d, want 1 (cadence should skip)", got)
	}

	// Commit 3 (10 min later, 2 commits since c1 >= threshold 2): runs!
	now = now.Add(5 * time.Minute)
	c3 := heavyCommit(t, root, "c3")
	if err := l.startHeavy(ctx, c3); err != nil {
		t.Fatalf("startHeavy c3: %v", err)
	}
	l.heavyState.WG.Wait()
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls after c3 = %d, want 2 (commit threshold reached)", got)
	}
}

func TestHeavyFailureDecoupledInNormalModeFilesDeduplicatedBestEffortRepair(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 0,
			"commit_threshold": 1,
			"decouple_trunk": true
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	tip := heavyCommit(t, root, "break-e2e")
	steps := heavyTestSteps{
		judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{
				CheckID: "e2e-suite",
				Result:  "fail",
				Detail:  "FAIL: TestEndToEnd (1.2s)",
				Reads:   []string{"tools/tillr-drain/"},
			}}, nil
		},
	}
	gp, _, err := ReadGatePolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	l := &Loop{
		gatePolicy: gp,
		cfg: LoopConfig{
			Root: root, Store: storePath, LaneRoot: t.TempDir(),
			Lanes: []string{"lane-1"}, Steps: steps, Report: io.Discard, Now: time.Now,
		},
	}

	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatalf("startHeavy: %v", err)
	}
	l.heavyState.WG.Wait()

	// Verify: 0 fixer-main-* items, 0 trunk_proofs failed rows, 1 heavy-repair-* item.
	sr, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer sr.Close()
	var fixerCount, repairCount int
	var repairID, repairState string
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&fixerCount); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'heavy-repair-%'`).Scan(&repairCount); err != nil {
			return err
		}
		if repairCount > 0 {
			if err := r.QueryRow(`SELECT item_id, state FROM items WHERE item_id LIKE 'heavy-repair-%' LIMIT 1`).Scan(&repairID, &repairState); err != nil {
				return err
			}
		}
		st, _, hasRow, err := trunkproof.ReadTip(r, tip)
		if err == nil && hasRow && st == trunkproof.StateFailed {
			t.Fatalf("trunkproof marked %s as failed in decoupled normal mode", tip)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fixerCount != 0 {
		t.Fatalf("fixer-main-* count = %d, want 0 in decoupled normal mode", fixerCount)
	}
	if repairCount != 1 || !IsHeavyRepairItem(repairID) || repairState != StateInQueue {
		t.Fatalf("repairCount=%d id=%q state=%q, want 1 in-queue heavy-repair-* item", repairCount, repairID, repairState)
	}

	// Second failure on a new commit for the same check must deduplicate (still 1 active item).
	tip2 := heavyCommit(t, root, "another-landing")
	if err := l.startHeavy(ctx, tip2); err != nil {
		t.Fatalf("startHeavy tip2: %v", err)
	}
	l.heavyState.WG.Wait()

	var repairCountAfter int
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'heavy-repair-%'`).Scan(&repairCountAfter)
	}); err != nil {
		t.Fatal(err)
	}
	if repairCountAfter != 1 {
		t.Fatalf("repairCountAfter = %d, want 1 (deduplicated)", repairCountAfter)
	}
}

func TestReleaseModeHoldsOrdinaryMergesUntilHeavyGateGreen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "unproved")

	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Enable release mode.
	changed, err := SetReleaseMode(ctx, storePath, true)
	if err != nil || !changed {
		t.Fatalf("SetReleaseMode(true): changed=%v err=%v", changed, err)
	}
	st, err := ReadReleaseMode(ctx, storePath)
	if err != nil || !st.Enabled {
		t.Fatalf("ReadReleaseMode: st=%+v err=%v", st, err)
	}

	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 120,
			"commit_threshold": 10
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var heavyCalls atomic.Int32
	steps := heavyTestSteps{
		judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			heavyCalls.Add(1)
			return []HeavyCheck{{CheckID: "e2e", Result: "pass"}}, nil
		},
	}
	gp, _, err := ReadGatePolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	l := &Loop{
		gatePolicy: gp,
		cfg: LoopConfig{
			Root: root, Store: storePath, LaneRoot: t.TempDir(),
			Lanes: []string{"lane-1"}, Steps: steps, Report: io.Discard, Now: time.Now,
		},
	}

	// Ordinary candidate is held by release mode.
	_, _, landErr := l.landCandidate(ctx, Candidate{ItemID: "item-ordinary-1", RunID: "run-1"}, &LoopResult{}, nil)
	if !strings.Contains(landErr.Error(), "release stabilization mode") {
		t.Fatalf("ordinary landCandidate err = %v, want release stabilization mode hold", landErr)
	}

	// Stabilization items are permitted during release mode.
	if !IsReleaseStabilizationItem("fixer-main-abcdef123456") || !IsReleaseStabilizationItem("heavy-repair-e2e") {
		t.Fatalf("expected stabilization items to be permitted")
	}
	if IsReleaseStabilizationItem("item-ordinary-1") {
		t.Fatalf("ordinary item must not be treated as stabilization item")
	}

	// Running heavy proof in release mode bypasses cadence (even with threshold=10, interval=120m)
	// and clears release mode once the heavy gate passes!
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatalf("startHeavy in release mode: %v", err)
	}
	l.heavyState.WG.Wait()
	if got := heavyCalls.Load(); got != 1 {
		t.Fatalf("heavyCalls = %d, want 1 (release mode bypasses cadence)", got)
	}

	// Release mode must now be cleared because heavy gate passed!
	stAfter, err := ReadReleaseMode(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode after green: %v", err)
	}
	if stAfter.Enabled {
		t.Fatalf("release_mode still enabled after green heavy gate")
	}
	if gotGreen, err := heavy.Green(ctx, root); err != nil || gotGreen != tip {
		t.Fatalf("refs/tillr/green = %q, want %q (err=%v)", gotGreen, tip, err)
	}
}

func TestReleaseCutoffHoldsPostCutoffFeaturesAndAllowsFixersDefectsAndAdHoc(t *testing.T) {
	f, l := passFixture(t, "item-m1", "item-m2", "item-post", "item-request-early", "item-exp", "fixer-main-abc123", "defect-xyz")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id
				WHEN 'item-request-early' THEN '001'
				WHEN 'item-m1' THEN 'a'
				WHEN 'item-m2' THEN 'am'
				WHEN 'item-post' THEN 'b'
				WHEN 'fixer-main-abc123' THEN 'z'
				WHEN 'defect-xyz' THEN 'zz'
				ELSE ''
			END,
			express = CASE item_id WHEN 'item-exp' THEN 1 ELSE 0 END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m1' THEN 'v0.9: Reliable local storage'
				WHEN 'item-m2' THEN 'v0.9: Reliable local storage'
				WHEN 'item-post' THEN 'v1.0: Offline client'
				ELSE ''
			END`)
		return err
	})

	// Set cutoff by ## release milestone heading prefix "v0.9" (resolves to item-m2, rank "am").
	if _, _, err := SetReleaseCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetReleaseCutoff(v0.9): %v", err)
	}

	s := openFixture(t, f.storePath)
	defer s.Close()

	// Provide plenty of lanes so every non-held item can dispatch.
	lanes := []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5", "lane-6", "lane-7", "lane-express-1"}
	var ans WhyAnswer
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{AvailableLanes: &lanes}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatalf("Why: %v", err)
	}
	if ans.ReleaseMode == nil || ans.ReleaseMode.Cutoff == nil || ans.ReleaseMode.Cutoff.Target != "v0.9" {
		t.Fatalf("WhyAnswer.ReleaseMode = %+v, want cutoff v0.9", ans.ReleaseMode)
	}

	byID := map[string]WhyRow{}
	for _, row := range ans.Rows {
		byID[row.ItemID] = row
	}
	for _, id := range []string{"item-request-early", "item-m1", "item-m2", "item-exp", "fixer-main-abc123", "defect-xyz"} {
		if row := byID[id]; row.Decision.Action != ActionDispatch {
			t.Fatalf("%s decision = %s (%s), want dispatch", id, row.Decision.Action, row.Reason)
		}
	}
	post := byID["item-post"]
	if post.Decision.Action != ActionHold || post.Reason != "held behind release cutoff v0.9" || post.Class != "parked" {
		t.Fatalf("item-post row = %+v, want hold(held behind release cutoff v0.9) class=parked", post)
	}

	// Clear cutoff -> item-post dispatches normally.
	if _, err := ClearReleaseCutoff(context.Background(), f.storePath); err != nil {
		t.Fatalf("ClearReleaseCutoff: %v", err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{AvailableLanes: &lanes}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatalf("Why after clear: %v", err)
	}
	for _, row := range ans.Rows {
		if row.ItemID == "item-post" && row.Decision.Action != ActionDispatch {
			t.Fatalf("item-post after clear = %s (%s), want dispatch", row.Decision.Action, row.Reason)
		}
	}
}

func TestReleaseCutoffEvaluatesDynamicRanksForMilestoneAndAnchorItem(t *testing.T) {
	f, l := passFixture(t, "item-m1", "item-m2", "item-m3", "item-m4", "item-post")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	const ms09 = "v0.9: Reliable local storage"
	const ms10 = "v1.0: Offline client"

	// Initial state: only item-m1 (a) and item-m2 (am) are in v0.9; item-m3/m4 are not yet in v0.9.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id
				WHEN 'item-m1' THEN 'a'
				WHEN 'item-m2' THEN 'am'
				WHEN 'item-m3' THEN 'c'
				WHEN 'item-m4' THEN ''
				WHEN 'item-post' THEN 'b'
			END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m1' THEN ?
				WHEN 'item-m2' THEN ?
				WHEN 'item-post' THEN ?
				ELSE ''
			END`, ms09, ms09, ms10)
		return err
	})

	// 1. Activate milestone cutoff "v0.9" when its highest rank is "am" (item-m2).
	if _, _, err := SetReleaseCutoff(context.Background(), f.storePath, "v0.9"); err != nil {
		t.Fatalf("SetReleaseCutoff(v0.9): %v", err)
	}

	// Add item-m3 (rank "an" > "am") and unranked item-m4 to v0.9, and re-rank item-m1 to "ao" (> "am").
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id
				WHEN 'item-m1' THEN 'ao'
				WHEN 'item-m2' THEN 'am'
				WHEN 'item-m3' THEN 'an'
				WHEN 'item-m4' THEN ''
				WHEN 'item-post' THEN 'b'
			END,
			roadmap_milestone = CASE item_id
				WHEN 'item-m1' THEN ?
				WHEN 'item-m2' THEN ?
				WHEN 'item-m3' THEN ?
				WHEN 'item-m4' THEN ?
				WHEN 'item-post' THEN ?
			END`, ms09, ms09, ms09, ms09, ms10)
		return err
	})

	s := openFixture(t, f.storePath)
	defer s.Close()
	lanes := []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5"}

	var ans WhyAnswer
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{AvailableLanes: &lanes}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatalf("Why (milestone dynamic): %v", err)
	}
	if ans.ReleaseMode == nil || ans.ReleaseMode.Cutoff == nil || ans.ReleaseMode.Cutoff.Rank != "ao" || ans.ReleaseMode.Cutoff.ItemID != "item-m1" {
		t.Fatalf("dynamic milestone cutoff = %+v, want rank=ao item_id=item-m1", ans.ReleaseMode)
	}
	byID := map[string]WhyRow{}
	for _, row := range ans.Rows {
		byID[row.ItemID] = row
	}
	for _, id := range []string{"item-m1", "item-m2", "item-m3", "item-m4"} {
		if row := byID[id]; row.Decision.Action != ActionDispatch {
			t.Fatalf("%s decision = %s (%s), want dispatch inside active milestone v0.9", id, row.Decision.Action, row.Reason)
		}
	}
	if post := byID["item-post"]; post.Decision.Action != ActionHold || post.Reason != "held behind release cutoff v0.9" {
		t.Fatalf("item-post = %+v, want hold(held behind release cutoff v0.9)", post)
	}

	// 2. Activate item cutoff on item-m2 (currently rank "am"), then re-rank item-m2 -> "aq"
	//    and item-m3 -> "ap" (between old "am" and new "aq").
	if _, _, err := SetReleaseCutoff(context.Background(), f.storePath, "item-m2"); err != nil {
		t.Fatalf("SetReleaseCutoff(item-m2): %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET
			rank = CASE item_id
				WHEN 'item-m2' THEN 'aq'
				WHEN 'item-m3' THEN 'ap'
				ELSE rank
			END`)
		return err
	})
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{AvailableLanes: &lanes}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatalf("Why (item dynamic): %v", err)
	}
	if ans.ReleaseMode == nil || ans.ReleaseMode.Cutoff == nil || ans.ReleaseMode.Cutoff.Rank != "aq" {
		t.Fatalf("dynamic item cutoff = %+v, want rank=aq", ans.ReleaseMode)
	}
	byID = map[string]WhyRow{}
	for _, row := range ans.Rows {
		byID[row.ItemID] = row
	}
	for _, id := range []string{"item-m1", "item-m2", "item-m3"} {
		if row := byID[id]; row.Decision.Action != ActionDispatch {
			t.Fatalf("%s decision = %s (%s), want dispatch before/at re-ranked anchor item-m2 (aq)", id, row.Decision.Action, row.Reason)
		}
	}
	if post := byID["item-post"]; post.Decision.Action != ActionHold || post.Reason != "held behind release cutoff item-m2" {
		t.Fatalf("item-post = %+v, want hold(held behind release cutoff item-m2)", post)
	}
}

func TestHeavyCadenceSkipsBackToBackRerunAfterInFlightCompletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 60,
			"commit_threshold": 2
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	steps := heavyTestSteps{
		judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			if calls.Add(1) == 1 {
				close(entered)
				<-release
			}
			return []HeavyCheck{{CheckID: "e2e", Result: "pass"}}, nil
		},
	}
	gp, _, err := ReadGatePolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	l := &Loop{
		gatePolicy: gp,
		cfg: LoopConfig{
			Root: root, Store: storePath, LaneRoot: t.TempDir(),
			Lanes: []string{"lane-1"}, Steps: steps, Report: io.Discard,
			Now: func() time.Time { return now },
		},
	}

	c1 := heavyCommit(t, root, "c1")
	if err := l.startHeavy(ctx, c1); err != nil {
		t.Fatalf("startHeavy c1: %v", err)
	}
	<-entered

	// Ordinary landing c2 arrives while c1 is in-flight (5m elapsed, 1 commit < threshold 2).
	// startHeavy updates Wanted=c2 because c1 has not completed and recorded cadence yet.
	now = now.Add(5 * time.Minute)
	c2 := heavyCommit(t, root, "c2")
	if err := l.startHeavy(ctx, c2); err != nil {
		t.Fatalf("startHeavy c2: %v", err)
	}

	// Let c1 finish; startHeavy's post-run loop must re-check heavyCadenceDue and skip c2.
	close(release)
	l.heavyState.WG.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1 (post-run loop must skip back-to-back rerun when cadence is not due)", got)
	}
}

func TestHeavyCadenceSkipsBackToBackRerunInDetachedLoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 60,
			"commit_threshold": 2
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	c1 := heavyCommit(t, root, "c1")
	c2 := heavyCommit(t, root, "c2")

	dir, err := heavyrun.HeavyDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	done := heavyrun.HeavyProofDone{
		Attempt: heavyrun.HeavyAttempt{
			PendingTip: c1,
			HeavyOutcome: heavy.HeavyOutcome{
				Runs: []HeavyRun{{
					BaseSHA: base,
					TipSHA:  c1,
					Result:  "green",
					Checks:  []HeavyCheck{{CheckID: "e2e", Result: "pass"}},
				}},
			},
		},
		FinishedAtMS: now.UnixMilli(),
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavyrun.HeavyAttemptDoneFile, done); err != nil {
		t.Fatal(err)
	}

	gp, _, err := ReadGatePolicy(root)
	if err != nil {
		t.Fatal(err)
	}
	var reportBuf strings.Builder
	l := &Loop{
		gatePolicy: gp,
		cfg: LoopConfig{
			Root: root, Store: storePath, LaneRoot: t.TempDir(),
			Lanes: []string{"lane-1"}, Report: &reportBuf,
			Now: func() time.Time { return now },
		},
	}
	l.heavyState.Running = true
	l.heavyState.Wanted = c2

	l.runDetachedHeavyLoop(ctx, &ProcessSteps{})

	if l.heavyState.Running {
		t.Fatal("heavyState.Running = true, want false after detached loop exits on cadence")
	}
	if l.heavyState.Attempted != c1 {
		t.Fatalf("heavyState.Attempted = %q, want %q", l.heavyState.Attempted, c1)
	}
	if green := heavyGit(t, root, "rev-parse", GreenRef); green != c1 {
		t.Fatalf("refs/tillr/green = %s, want %s", green, c1)
	}
	if strings.Contains(reportBuf.String(), "heavy runner fault") {
		t.Fatalf("unexpected fault in detached loop (tried to rerun c2): %s", reportBuf.String())
	}
}

func TestDecoupledHeavyTrunkObstacleDoesNotHoldHighPriorityItemAndFilesHeavyRepair(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, red []string) (refusalLoopFixture, *Loop, *pendingWork, *obstacleSteps) {
		t.Helper()
		steps := &obstacleSteps{red: red, known: true}
		f, l, work := obstacleFixture(t, steps, "item-a")
		checksDir := filepath.Join(f.root, "tools", "gate", "checks")
		if err := os.MkdirAll(checksDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(checksDir, "heavy-e2e.json"), `{"id":"heavy-e2e","scope":"tree","tier":"heavy","command":["true"],"reads":["pkg/red/..."]}`)
		writeForkFile(t, filepath.Join(checksDir, "pre-gate-unit.json"), `{"id":"pre-gate-unit","scope":"change","tier":"fast","command":["true"]}`)
		if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config", "tillr", "gate-policy.json"), `{
			"landing_strategy": "after-merge",
			"heavy_cadence": {"interval_minutes": 120, "commit_threshold": 30, "decouple_trunk": true}
		}`)
		gp, _, err := ReadGatePolicy(f.root)
		if err != nil {
			t.Fatal(err)
		}
		l.gatePolicy = gp
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE items SET rank='001', allowed_paths='["pkg/red/fix.go"]' WHERE item_id='item-a'`); err != nil {
				return err
			}
			return nil
		})
		return f, l, work, steps
	}

	countPrefix := func(t *testing.T, f refusalLoopFixture, prefix string) int {
		t.Helper()
		var count int
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE ?`, prefix+"%").Scan(&count)
		})
		return count
	}

	t.Run("normal_decoupled_mode_files_dedup_heavy_repair_and_never_holds", func(t *testing.T) {
		f, l, work, steps := setup(t, []string{"heavy-e2e"})
		if !l.decoupleHeavyFailures(ctx) {
			t.Fatal("decoupleHeavyFailures = false, want true in normal mode")
		}
		heavyReport := "OBSTACLE: trunk\nCHECKS: heavy-e2e\nBASE: " + work.BaseSHA + "\nRESULT: blocked\n"
		settleReport(t, f, l, work, heavyReport)

		if p := refusalOf(t, f, work.Decision.RunRequest.RunID); p.Step != RefusalNoOp {
			t.Fatalf("refusal step = %q, want %q", p.Step, RefusalNoOp)
		}
		if d := planFor(t, l, "item-a"); d.Action == ActionHold && (d.Reason == ReasonObstacleTrunk || d.Reason == ReasonTrunkBroken) {
			t.Fatalf("high-priority item held in normal decoupled mode: %+v", d)
		}
		if len(steps.revs) != 0 {
			t.Fatalf("ReplayTrunkChecks called %v in normal decoupled mode, want none", steps.revs)
		}
		if got := countPrefix(t, f, HeavyRepairPrefix); got != 1 {
			t.Fatalf("heavy-repair-* count = %d, want 1", got)
		}
		if got := countPrefix(t, f, TrunkFixerPrefix); got != 0 {
			t.Fatalf("fixer-main-* count = %d, want 0", got)
		}

		// Re-claim and report the same heavy obstacle again -> deduplicates heavy-repair-* (count remains 1).
		p2 := decisionFor(t, l, "item-a")
		ok, work2, err := l.applyPlan(ctx, p2, work.BaseSHA, l.cfg.Now())
		if err != nil || !ok {
			t.Fatalf("second claim: ok=%v err=%v", ok, err)
		}
		seedRunRecordFiles(t, f.root, l.laneDirPath(work2.Decision.LaneID), work2.Decision.RunRequest.RunID, "", work.BaseSHA)
		settleReport(t, f, l, work2, heavyReport)
		if got := countPrefix(t, f, HeavyRepairPrefix); got != 1 {
			t.Fatalf("heavy-repair-* count after duplicate report = %d, want 1 (deduplicated)", got)
		}
	})

	t.Run("pre_gate_check_keeps_existing_behavior", func(t *testing.T) {
		f, l, work, steps := setup(t, []string{"pre-gate-unit"})
		settleReport(t, f, l, work, "OBSTACLE: trunk\nCHECKS: pre-gate-unit\nBASE: "+work.BaseSHA+"\nRESULT: blocked\n")
		if got := countPrefix(t, f, HeavyRepairPrefix); got != 0 {
			t.Fatalf("pre-gate check should not file heavy-repair-*: count=%d", got)
		}
		if len(steps.revs) == 0 {
			t.Fatal("pre-gate check did not replay trunk checks")
		}
	})

	t.Run("release_mode_blocks_and_files_fixer_main", func(t *testing.T) {
		f, l, work, steps := setup(t, []string{"heavy-e2e"})
		if _, err := SetReleaseMode(ctx, f.storePath, true); err != nil {
			t.Fatal(err)
		}
		if l.decoupleHeavyFailures(ctx) {
			t.Fatal("decoupleHeavyFailures = true in release mode, want false")
		}
		settleReport(t, f, l, work, "OBSTACLE: trunk\nCHECKS: heavy-e2e\nBASE: "+work.BaseSHA+"\nRESULT: blocked\n")
		if len(steps.revs) == 0 {
			t.Fatal("release mode did not replay trunk checks")
		}
		if got := countPrefix(t, f, TrunkFixerPrefix); got == 0 {
			t.Fatal("release mode did not file fixer-main-*")
		}
		if p := refusalOf(t, f, work.Decision.RunRequest.RunID); p.Step != RefusalTrunkAlreadyRed || !IsTrunkFixer(p.FixerItem) {
			t.Fatalf("release mode refusal = %+v, want RefusalTrunkAlreadyRed with fixer-main-*", p)
		}
	})
}

func TestReleaseTrunkObstacleHoldsClearsStaleHeavyOnlyHoldsInNormalMode(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	l := f.loop(t, &obstacleSteps{recordingSteps: &recordingSteps{}}, &itemContentStager{})
	base := commitBlock(t, f.root, "item-a", "- **c1:** the only version")
	runGit(t, f.root, "update-ref", GreenRef, base)

	checksDir := filepath.Join(f.root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checksDir, "heavy-e2e.json"), `{"id":"heavy-e2e","scope":"tree","tier":"heavy"}`)
	writeForkFile(t, filepath.Join(checksDir, "go-tool-unit.json"), `{"id":"go-tool-unit","scope":"tree","tier":"rolling"}`)
	if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config", "tillr", "gate-policy.json"), `{
		"landing_strategy": "after-merge",
		"heavy_cadence": {"interval_minutes": 120, "commit_threshold": 30, "decouple_trunk": true}
	}`)
	gp, _, err := ReadGatePolicy(f.root)
	if err != nil {
		t.Fatal(err)
	}
	l.gatePolicy = gp

	at := l.cfg.Now().UTC()
	recordHold := func(itemID string, checks []string) {
		hold := obstacles.NewHold(itemID, "run-"+itemID, ObstacleTrunk, map[string]string{"CHECKS": strings.Join(checks, ", "), "BASE": base}, checks, base, nil)
		body, err := json.Marshal(hold)
		if err != nil {
			t.Fatal(err)
		}
		fixtureWrite(t, f, func(tx *store.Tx) error {
			id := itemID
			_, err := tx.Append(event.Event{
				Kind:       obstacles.HeldKind,
				ObjectType: "item",
				ObjectID:   &id,
				Payload:    body,
				At:         at,
			})
			return err
		})
	}

	// item-a has only heavy post-merge checks; item-b has a mixed heavy + rolling hold.
	recordHold("item-a", []string{"heavy-e2e"})
	recordHold("item-b", []string{"heavy-e2e", "go-tool-unit"})

	// In release mode (decoupleHeavyFailures == false) with no proofs, neither hold is cleared.
	if _, err := SetReleaseMode(ctx, f.storePath, true); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseTrunkObstacleHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if d := planFor(t, l, "item-a"); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("release mode cleared item-a hold unexpectedly: %+v", d)
	}
	if d := planFor(t, l, "item-b"); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("release mode cleared item-b hold unexpectedly: %+v", d)
	}

	// In normal decoupled mode (decoupleHeavyFailures == true) even with no proofs,
	// item-a (all heavy) is cleared, while item-b (mixed) remains held.
	if _, err := SetReleaseMode(ctx, f.storePath, false); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseTrunkObstacleHolds(ctx); err != nil {
		t.Fatal(err)
	}
	if d := planFor(t, l, "item-a"); d.Action == ActionHold && d.Reason == ReasonObstacleTrunk {
		t.Fatalf("normal mode did not clear stale heavy-only obstacle-trunk hold on item-a: %+v", d)
	}
	if d := planFor(t, l, "item-b"); d.Action != ActionHold || d.Reason != ReasonObstacleTrunk {
		t.Fatalf("normal mode cleared mixed-check hold on item-b: %+v", d)
	}
}

func TestReleaseModeHoldsGatedOrdinaryCandidatesInPlannerAndWhyAndClearsOnGreen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-ordinary-gated", "item-ordinary-ungated", "fixer-main-abc123", "heavy-repair-e2e")
	base := commitBlock(t, f.root, "item-ordinary-gated", "- **c1:** ordinary")
	runGit(t, f.root, "update-ref", GreenRef, base)

	steps := heavyTestSteps{
		judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			return []HeavyCheck{{CheckID: "e2e", Result: "pass"}}, nil
		},
	}
	l := f.loop(t, steps, &itemContentStager{})
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4"}

	now := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		type candSpec struct {
			itemID string
			runID  string
			laneID string
			gated  bool
		}
		specs := []candSpec{
			{itemID: "item-ordinary-gated", runID: "run-ord-gated", laneID: "lane-1", gated: true},
			{itemID: "item-ordinary-ungated", runID: "run-ord-ungated", laneID: "lane-2", gated: false},
			{itemID: "fixer-main-abc123", runID: "run-fixer", laneID: "lane-3", gated: true},
			{itemID: "heavy-repair-e2e", runID: "run-repair", laneID: "lane-4", gated: true},
		}
		for _, tc := range specs {
			c := Candidate{
				ItemID:  tc.itemID,
				RunID:   tc.runID,
				LaneID:  tc.laneID,
				BaseSHA: base,
				HeadSHA: base,
				Request: &run.Request{
					RunID:   tc.runID,
					ItemID:  tc.itemID,
					LaneID:  tc.laneID,
					Backend: "fixture",
				},
			}
			work := pendingWork{
				Decision: Decision{
					Action:     ActionDispatch,
					ItemID:     tc.itemID,
					LaneID:     tc.laneID,
					RunRequest: c.Request,
				},
				BaseSHA:   base,
				Candidate: &c,
			}
			if err := appendEffect(tx, dispatchStartedKind, tc.runID, work, now); err != nil {
				return err
			}
			if tc.gated {
				if err := appendEffect(tx, candidateGatedKind, tc.runID, c, now); err != nil {
					return err
				}
			} else {
				if err := appendEffect(tx, candidateReadyKind, tc.runID, c, now); err != nil {
					return err
				}
			}
		}
		return nil
	})

	if _, err := SetReleaseMode(ctx, f.storePath, true); err != nil {
		t.Fatalf("SetReleaseMode(true): %v", err)
	}

	s := openFixture(t, f.storePath)
	defer s.Close()

	runWhy := func() WhyAnswer {
		var ans WhyAnswer
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			ans, err = Why(r, Pass{AvailableLanes: &l.cfg.Lanes}, l.cfg.Policy, nil)
			return err
		}); err != nil {
			t.Fatalf("Why: %v", err)
		}
		return ans
	}

	ans := runWhy()
	if ans.ReleaseMode == nil || !ans.ReleaseMode.Enabled {
		t.Fatalf("WhyAnswer.ReleaseMode = %+v, want enabled=true", ans.ReleaseMode)
	}
	byID := map[string]WhyRow{}
	for _, row := range ans.Rows {
		byID[row.ItemID] = row
	}

	// Gated ordinary candidate is held with ReasonReleaseMode and holdrules["release-mode"] presentation.
	ordGated := byID["item-ordinary-gated"]
	wantRule := holdrules.Rules[ReasonReleaseMode]
	if ordGated.Decision.Action != ActionHold || ordGated.Reason != ReasonReleaseMode {
		t.Fatalf("item-ordinary-gated decision = %s (%s), want hold(%s)", ordGated.Decision.Action, ordGated.Reason, ReasonReleaseMode)
	}
	if ordGated.Class != wantRule.Class || ordGated.Where != wantRule.Where || ordGated.Mover != "drain; "+wantRule.Mover {
		t.Fatalf("item-ordinary-gated presentation = (%q, %q, %q), want (%q, %q, %q)",
			ordGated.Class, ordGated.Where, ordGated.Mover, wantRule.Class, wantRule.Where, "drain; "+wantRule.Mover)
	}

	// Ungated ordinary candidate and gated stabilization items proceed normally (ActionJudge).
	for _, id := range []string{"item-ordinary-ungated", "fixer-main-abc123", "heavy-repair-e2e"} {
		row := byID[id]
		if row.Decision.Action != ActionJudge {
			t.Fatalf("%s decision = %s (%s), want judge", id, row.Decision.Action, row.Reason)
		}
	}

	// Heavy proof passes -> release_mode auto-clears on green -> gated ordinary candidate proceeds to judge.
	tip := heavyCommit(t, f.root, "green-tip")
	if err := l.startHeavy(ctx, tip); err != nil {
		t.Fatalf("startHeavy: %v", err)
	}
	l.heavyState.WG.Wait()

	ansAfter := runWhy()
	if ansAfter.ReleaseMode != nil && ansAfter.ReleaseMode.Enabled {
		t.Fatalf("WhyAnswer.ReleaseMode still enabled after green heavy gate: %+v", ansAfter.ReleaseMode)
	}
	for _, row := range ansAfter.Rows {
		if row.ItemID == "item-ordinary-gated" && row.Decision.Action != ActionJudge {
			t.Fatalf("item-ordinary-gated after green = %s (%s), want judge", row.Decision.Action, row.Reason)
		}
	}
}

func TestReleaseModeUnjudgedHeavyWatermarkTriggersProofAndAllowsRequestAndInterruptLandings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-ordinary-1", "item-request-2049d4f40f", "item-interrupt-urgent", "item-express-1", "item-comment-src", "fixer-main-abc123", "heavy-repair-e2e")
	base := commitBlock(t, f.root, "item-ordinary-1", "- **c1:** base")
	runGit(t, f.root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, f.root, "unjudged-tip")

	if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "config", "tillr", "gate-policy.json"), []byte(`{
		"landing_strategy": "after-merge",
		"heavy_cadence": {
			"interval_minutes": 120,
			"commit_threshold": 30
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	gp, _, err := ReadGatePolicy(f.root)
	if err != nil {
		t.Fatal(err)
	}

	var heavyCalls atomic.Int32
	steps := heavyTestSteps{
		judge: func(context.Context, string, string) ([]HeavyCheck, error) {
			heavyCalls.Add(1)
			return []HeavyCheck{{CheckID: "e2e", Result: "pass"}}, nil
		},
	}
	l := f.loop(t, steps, &itemContentStager{})
	l.gatePolicy = gp
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3", "lane-4", "lane-5", "lane-6", "lane-7"}

	now := l.cfg.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET express = 1 WHERE item_id = 'item-express-1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = 'item-comment-src'`, item.IntakeSourceComment); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET intake_source = ? WHERE item_id = 'item-request-2049d4f40f'`, item.IntakeSourceRequest); err != nil {
			return err
		}
		type spec struct {
			itemID, runID, laneID, source string
		}
		specs := []spec{
			{"item-ordinary-1", "run-ord-1", "lane-1", ""},
			{"item-request-2049d4f40f", "run-req-1", "lane-2", item.IntakeSourceRequest},
			{"item-interrupt-urgent", "run-int-1", "lane-3", ""},
			{"item-express-1", "run-exp-1", "lane-4", ""},
			{"item-comment-src", "run-cmt-1", "lane-5", item.IntakeSourceComment},
			{"fixer-main-abc123", "run-fix-1", "lane-6", ""},
			{"heavy-repair-e2e", "run-rep-1", "lane-7", ""},
		}
		for _, tc := range specs {
			c := Candidate{
				ItemID:       tc.itemID,
				IntakeSource: tc.source,
				RunID:        tc.runID,
				LaneID:       tc.laneID,
				BaseSHA:      base,
				HeadSHA:      base,
				Request: &run.Request{
					RunID:   tc.runID,
					ItemID:  tc.itemID,
					LaneID:  tc.laneID,
					Backend: "fixture",
				},
			}
			work := pendingWork{
				Decision: Decision{
					Action:       ActionDispatch,
					ItemID:       tc.itemID,
					IntakeSource: tc.source,
					LaneID:       tc.laneID,
					RunRequest:   c.Request,
				},
				BaseSHA:   base,
				Candidate: &c,
			}
			if err := appendEffect(tx, dispatchStartedKind, tc.runID, work, now); err != nil {
				return err
			}
			if err := appendEffect(tx, candidateGatedKind, tc.runID, c, now); err != nil {
				return err
			}
		}
		return nil
	})

	if _, err := SetReleaseMode(ctx, f.storePath, true); err != nil {
		t.Fatalf("SetReleaseMode(true): %v", err)
	}

	status, err := ReadHeavyStatusForBranch(ctx, f.root, f.storePath, l.trunkRef())
	if err != nil {
		t.Fatalf("ReadHeavyStatusForBranch: %v", err)
	}
	if status.Result != "unjudged" || len(status.FailingChecks) != 0 {
		t.Fatalf("heavy status = %+v, want result=unjudged with 0 failing checks", status)
	}

	// Under unjudged heavy watermark with zero failing checks, stabilization, request, and
	// interrupt candidates are eligible to land, while ordinary candidates remain held.
	eligible, err := l.findLandableCandidates(ctx)
	if err != nil {
		t.Fatalf("findLandableCandidates: %v", err)
	}
	gotEligible := map[string]bool{}
	for _, c := range eligible {
		gotEligible[c.ItemID] = true
	}
	for _, want := range []string{"item-request-2049d4f40f", "item-interrupt-urgent", "item-express-1", "item-comment-src", "fixer-main-abc123", "heavy-repair-e2e"} {
		if !gotEligible[want] {
			t.Fatalf("expected %s to be eligible for landing while heavy watermark is unjudged with 0 failures; eligible=%v", want, gotEligible)
		}
	}
	if gotEligible["item-ordinary-1"] {
		t.Fatalf("ordinary item must remain held by release-mode; eligible=%v", gotEligible)
	}

	// landCandidate also holds ordinary items, while not holding request/interrupt items on release-mode.
	_, _, ordErr := l.landCandidate(ctx, Candidate{ItemID: "item-ordinary-1", RunID: "run-ord-1"}, &LoopResult{}, nil)
	if ordErr == nil || !strings.Contains(ordErr.Error(), "release stabilization mode") {
		t.Fatalf("ordinary landCandidate err = %v, want release stabilization mode hold", ordErr)
	}
	if l.releaseModeHoldsLanding(ctx, nil, "item-request-2049d4f40f", item.IntakeSourceRequest) {
		t.Fatalf("request item must not be held by release-mode when heavy watermark is unjudged with 0 failures")
	}
	if l.releaseModeHoldsLanding(ctx, nil, "item-interrupt-urgent", "") {
		t.Fatalf("interrupt item must not be held by release-mode when heavy watermark is unjudged with 0 failures")
	}

	// When heavy.json reports a failing check (red), request/interrupt items ARE held by release-mode.
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	redRaw, _ := json.Marshal(HeavyRun{
		BaseSHA: base,
		TipSHA:  tip,
		Result:  "red",
		Checks:  []HeavyCheck{{CheckID: "e2e", Result: "fail"}},
	})
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), redRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if !l.releaseModeHoldsLanding(ctx, nil, "item-request-2049d4f40f", item.IntakeSourceRequest) {
		t.Fatalf("request item must be held by release-mode when heavy check is red")
	}
	if !l.releaseModeHoldsLanding(ctx, nil, "item-interrupt-urgent", "") {
		t.Fatalf("interrupt item must be held by release-mode when heavy check is red")
	}
	if l.releaseModeHoldsLanding(ctx, nil, "fixer-main-abc123", "") {
		t.Fatalf("stabilization fixer must still be allowed when heavy check is red")
	}
	if err := os.Remove(filepath.Join(dir, "heavy.json")); err != nil {
		t.Fatal(err)
	}

	// Even if heavyState.Attempted already equals tip, maybeRolling immediately triggers
	// the missing heavy proof when release-mode is enabled and heavy.result == "unjudged".
	l.heavyState.Attempted = tip
	if err := l.maybeRolling(ctx, tip, false, &LoopResult{}); err != nil {
		t.Fatalf("maybeRolling in release-mode with unjudged watermark: %v", err)
	}
	l.heavyState.WG.Wait()
	if got := heavyCalls.Load(); got != 1 {
		t.Fatalf("heavyCalls = %d, want 1 (missing heavy proof immediately scheduled)", got)
	}
	stAfter, err := ReadReleaseMode(ctx, f.storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode after proof: %v", err)
	}
	if stAfter.Enabled {
		t.Fatalf("release_mode still enabled after scheduled heavy proof passed")
	}

	// If refs/tillr/green is already at tip while heavy.json is absent (unjudged, 0 failures),
	// maybeRolling clears release-mode instead of stalling indefinitely.
	if err := os.Remove(filepath.Join(dir, "heavy.json")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := SetReleaseMode(ctx, f.storePath, true); err != nil {
		t.Fatalf("SetReleaseMode(true) at green tip: %v", err)
	}
	if err := l.maybeRolling(ctx, tip, false, &LoopResult{}); err != nil {
		t.Fatalf("maybeRolling at green tip with unjudged heavy.json: %v", err)
	}
	stGreenTip, err := ReadReleaseMode(ctx, f.storePath)
	if err != nil {
		t.Fatalf("ReadReleaseMode at green tip: %v", err)
	}
	if stGreenTip.Enabled {
		t.Fatalf("release_mode still enabled at already-green tip with unjudged heavy.json")
	}
}

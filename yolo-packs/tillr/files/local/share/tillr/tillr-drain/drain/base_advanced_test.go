package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestValidateLandingOfferAndSettleBaseEmitBaseAdvanced(t *testing.T) {
	ctx := context.Background()
	f, l, _, cand, stagedBase, _ := ordinaryCandidateFixture(t)
	laneDir := l.laneDirPath(cand.LaneID)
	worktree := l.laneTarget(cand.LaneID)
	durableDir := run.DurableDir(laneDir, cand.RunID)
	origHead := cand.HeadSHA

	// Snapshot before the in-run rebase so we can verify CompareRunObserved is clean.
	before, err := l.snapshot(ctx, []string{worktree}, nil)
	if err != nil {
		t.Fatalf("snapshot before: %v", err)
	}

	// Advance main on a non-conflicting path.
	writeForkFile(t, filepath.Join(f.root, "trunk-advance.txt"), "ok\n")
	runGit(t, f.root, "add", "trunk-advance.txt")
	runGit(t, f.root, "commit", "-qm", "trunk advance")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, _, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: stagedBase,
		TargetSHA:     targetSHA,
	}); err != nil {
		t.Fatal(err)
	}

	// Perform in-run tillr-run lane-rebase.
	res, err := run.LaneRebase(ctx, run.LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: stagedBase,
	})
	if err != nil {
		t.Fatalf("LaneRebase: %v", err)
	}
	if res.Status != "rebased" || res.EffectiveBaseSHA != targetSHA {
		t.Fatalf("unexpected LaneRebase result: %+v", res)
	}
	newHead := runGit(t, worktree, "rev-parse", "HEAD")

	// CompareRunObserved must not convict or observe outside writes.
	after, err := l.snapshot(ctx, []string{worktree}, nil, before)
	if err != nil {
		t.Fatalf("snapshot after: %v", err)
	}
	violations, observed, err := CompareRunObserved(before, after)
	if err != nil || len(violations) > 0 || len(observed) > 0 {
		t.Fatalf("CompareRunObserved = (%v, %v, %v), want clean", violations, observed, err)
	}

	// Seed session ID so validateLandingOffer succeeds.
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(RunDir(f.root, cand.RunID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, cand.RunID), endingCapabilityFile), []byte("call-suspends\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := Decision{
		ItemID: cand.ItemID,
		LaneID: cand.LaneID,
		RunRequest: &run.Request{
			ItemID:  cand.ItemID,
			RunID:   cand.RunID,
			Command: []string{"pi"},
		},
	}
	rec := run.Record{RunID: cand.RunID}
	offer := landingOffer{
		CallID: "call-ba-1",
		Commit: newHead,
		Base:   targetSHA,
	}
	if _, err := l.validateLandingOffer(ctx, d, rec, targetSHA, offer); err != nil {
		t.Fatalf("validateLandingOffer: %v", err)
	}

	if got := l.laneFile(cand.LaneID, BaseSHAFile); got != targetSHA {
		t.Fatalf("BaseSHAFile = %s, want %s", got, targetSHA)
	}
	if got := l.laneFile(cand.LaneID, ItemBaseSHAFile); got != targetSHA {
		t.Fatalf("ItemBaseSHAFile = %s, want %s", got, targetSHA)
	}
	if got := l.settleBase(cand.LaneID, targetSHA); got != targetSHA {
		t.Fatalf("settleBase = %s, want %s", got, targetSHA)
	}

	// Verify drain.base-advanced event was emitted in the store.
	db, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	var rawPayload []byte
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*), COALESCE(MAX(payload), '') FROM events WHERE kind=? AND object_id=?`, baseAdvancedKind, cand.RunID).Scan(&count, &rawPayload)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("drain.base-advanced count = %d, want 1", count)
	}
	var ev baseAdvancedEvent
	if err := json.Unmarshal(rawPayload, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.PreviousBaseSHA != stagedBase || ev.EffectiveBaseSHA != targetSHA || ev.RebasedFromHead != origHead {
		t.Fatalf("unexpected drain.base-advanced payload: %+v", ev)
	}

	// Calling settleRebasedBase again does not emit a duplicate event.
	rebasedFrom, err := l.settleRebasedBase(ctx, cand.LaneID, cand.ItemID, cand.RunID, targetSHA, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if rebasedFrom != origHead {
		t.Fatalf("rebasedFrom = %s, want %s", rebasedFrom, origHead)
	}
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_id=?`, baseAdvancedKind, cand.RunID).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("duplicate drain.base-advanced count = %d, want 1", count)
	}
}

func TestValidateLandingOfferAndSettleBaseWithRefusedLaneStagedBase(t *testing.T) {
	ctx := context.Background()
	f, l, _, cand, itemBase, _ := ordinaryCandidateFixture(t)
	laneDir := l.laneDirPath(cand.LaneID)
	worktree := l.laneTarget(cand.LaneID)
	runID := "run-refused-restage-n2"
	durableDir := run.DurableDir(laneDir, runID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Pin base_sha at the refused lane commit (cand.HeadSHA, off-trunk) while item_base_sha
	// remains at the item's trunk base.
	refusedStagedBase := cand.HeadSHA
	if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(refusedStagedBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(itemBase+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add another commit in the lane on top of the refused commit.
	writeForkFile(t, filepath.Join(worktree, "followup.txt"), "fixed\n")
	runGit(t, worktree, "add", "followup.txt")
	runGit(t, worktree, "commit", "-qm", "fixup after refusal")
	origHead := runGit(t, worktree, "rev-parse", "HEAD")

	// Advance main on a non-conflicting path.
	writeForkFile(t, filepath.Join(f.root, "trunk-advance.txt"), "ok\n")
	runGit(t, f.root, "add", "trunk-advance.txt")
	runGit(t, f.root, "commit", "-qm", "trunk advance")
	targetSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, _, err := trunkgreen.WriteMonotonic(ctx, f.root, laneDir, trunkgreen.Status{
		State:         trunkgreen.StateGreenAdvanced,
		StagedBaseSHA: refusedStagedBase,
		TargetSHA:     targetSHA,
	}); err != nil {
		t.Fatal(err)
	}

	// Perform in-run tillr-run lane-rebase with StagedBase set to the refused lane commit.
	res, err := run.LaneRebase(ctx, run.LaneRebaseOptions{
		Worktree:   worktree,
		LaneDir:    laneDir,
		DurableDir: durableDir,
		StagedBase: refusedStagedBase,
	})
	if err != nil {
		t.Fatalf("LaneRebase: %v", err)
	}
	if res.Status != "rebased" || res.EffectiveBaseSHA != targetSHA || res.StagedBaseSHA != refusedStagedBase {
		t.Fatalf("unexpected LaneRebase result: %+v", res)
	}
	newHead := runGit(t, worktree, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(RunDir(f.root, runID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, runID), endingCapabilityFile), []byte("call-suspends\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := Decision{
		ItemID: cand.ItemID,
		LaneID: cand.LaneID,
		RunRequest: &run.Request{
			ItemID:  cand.ItemID,
			RunID:   runID,
			Command: []string{"pi"},
		},
	}
	rec := run.Record{RunID: runID}
	offer := landingOffer{
		CallID: "call-ba-refused",
		Commit: newHead,
		Base:   targetSHA,
	}
	assertLaneBases := func(wantBase, wantItemBase string) {
		t.Helper()
		if got := l.laneFile(cand.LaneID, BaseSHAFile); got != wantBase {
			t.Fatalf("%s = %s, want %s", BaseSHAFile, got, wantBase)
		}
		if got := l.laneFile(cand.LaneID, ItemBaseSHAFile); got != wantItemBase {
			t.Fatalf("%s = %s, want %s", ItemBaseSHAFile, got, wantItemBase)
		}
	}
	assertForgedResultRefused := func() {
		t.Helper()
		// Keep the staged and effective bases intact; forge only the result head.
		path := filepath.Join(durableDir, trunkgreen.RebasedBaseFile)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rb trunkgreen.RebasedBase
		if err := json.Unmarshal(original, &rb); err != nil {
			t.Fatal(err)
		}
		rb.RebasedToHead = refusedStagedBase
		forged, err := json.Marshal(rb)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, forged, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := l.validateLandingOffer(ctx, d, rec, targetSHA, offer); err == nil ||
			!strings.Contains(err.Error(), "rebased_to_head "+refusedStagedBase+" is not an ancestor of HEAD") {
			t.Fatalf("validateLandingOffer with forged result: %v, want off-HEAD refusal", err)
		}
		if err := os.WriteFile(path, original, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	assertForgedResultRefused()
	assertLaneBases(refusedStagedBase, itemBase)
	if _, err := l.validateLandingOffer(ctx, d, rec, targetSHA, offer); err != nil {
		t.Fatalf("validateLandingOffer: %v", err)
	}
	assertLaneBases(targetSHA, targetSHA)

	// Re-verification still checks the result head after settlement replaced the pin.
	assertForgedResultRefused()
	rebasedFrom, err := l.settleRebasedBase(ctx, cand.LaneID, cand.ItemID, runID, targetSHA, time.Now().UTC())
	if err != nil {
		t.Fatalf("idempotent settleRebasedBase: %v", err)
	}
	if rebasedFrom != origHead {
		t.Fatalf("rebasedFrom = %s, want %s", rebasedFrom, origHead)
	}
	assertLaneBases(targetSHA, targetSHA)
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_id=?`, baseAdvancedKind, runID).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("drain.base-advanced count = %d, want 1", count)
		}
		return nil
	})
}

func TestSettleRebasedBaseIgnoresOrphanedTrunkOverlapTarget(t *testing.T) {
	ctx := context.Background()
	f, l, _, cand, stagedBase, _ := ordinaryCandidateFixture(t)
	laneDir := l.laneDirPath(cand.LaneID)
	worktree := l.laneTarget(cand.LaneID)
	durableDir := run.DurableDir(laneDir, cand.RunID)
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origHead := cand.HeadSHA

	// Simulate a pre-replay trunk commit recorded in trunk-overlap.json, then
	// replay/reset main onto a new commit so the overlap target_sha is orphaned.
	writeForkFile(t, filepath.Join(f.root, "pre-replay.txt"), "old\n")
	runGit(t, f.root, "add", "pre-replay.txt")
	runGit(t, f.root, "commit", "-qm", "pre-replay trunk commit")
	orphanedSHA := runGit(t, f.root, "rev-parse", TrunkRef)

	if _, wrote, err := trunkgreen.WriteOverlapMonotonic(ctx, f.root, laneDir, trunkgreen.OverlapStatus{
		TargetSHA:        orphanedSHA,
		OverlappingPaths: []string{"pre-replay.txt"},
	}); err != nil || !wrote {
		t.Fatalf("WriteOverlapMonotonic(orphaned): wrote=%v err=%v", wrote, err)
	}

	// Replay main from stagedBase onto a new commit; orphanedSHA is no longer an ancestor of main.
	runGit(t, f.root, "reset", "--hard", stagedBase)
	writeForkFile(t, filepath.Join(f.root, "replayed.txt"), "new\n")
	runGit(t, f.root, "add", "replayed.txt")
	runGit(t, f.root, "commit", "-qm", "replayed trunk commit")
	replayedMain := runGit(t, f.root, "rev-parse", TrunkRef)

	// Rebase the lane cleanly onto replayedMain and record rebased-base.json.
	runGit(t, worktree, "rebase", "--onto", replayedMain, stagedBase, "HEAD")
	newHead := runGit(t, worktree, "rev-parse", "HEAD")
	rbRaw, err := json.Marshal(trunkgreen.RebasedBase{
		StagedBaseSHA:    stagedBase,
		PreviousBaseSHA:  stagedBase,
		EffectiveBaseSHA: replayedMain,
		RebasedFromHead:  origHead,
		RebasedToHead:    newHead,
		TrunkOverlapSeq:  1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(durableDir, trunkgreen.RebasedBaseFile), rbRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte("11111111-1111-4111-8111-111111111111\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(RunDir(f.root, cand.RunID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(RunDir(f.root, cand.RunID), endingCapabilityFile), []byte("call-suspends\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := Decision{
		ItemID: cand.ItemID,
		LaneID: cand.LaneID,
		RunRequest: &run.Request{
			ItemID:  cand.ItemID,
			RunID:   cand.RunID,
			Command: []string{"pi"},
		},
	}
	rec := run.Record{RunID: cand.RunID}
	offer := landingOffer{
		CallID: "call-ba-orphaned-overlap",
		Commit: newHead,
		Base:   replayedMain,
	}
	if _, err := l.validateLandingOffer(ctx, d, rec, replayedMain, offer); err != nil {
		t.Fatalf("validateLandingOffer with orphaned trunk-overlap.json: %v", err)
	}
	if got := l.laneFile(cand.LaneID, BaseSHAFile); got != replayedMain {
		t.Fatalf("BaseSHAFile = %s, want %s", got, replayedMain)
	}
	if got := l.laneFile(cand.LaneID, ItemBaseSHAFile); got != replayedMain {
		t.Fatalf("ItemBaseSHAFile = %s, want %s", got, replayedMain)
	}
	if _, ok, err := trunkgreen.ReadOverlap(laneDir); err != nil || ok {
		t.Fatalf("expected orphaned trunk-overlap.json removed on settlement, got ok=%v err=%v", ok, err)
	}
}

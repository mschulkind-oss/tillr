package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func writeActiveHeavyCheckDecl(t *testing.T, root, id string, reads []string) {
	t.Helper()
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"id":         id,
		"label":      id,
		"command":    []string{"true"},
		"scope":      "tree",
		"tier":       "heavy",
		"budget_ms":  100,
		"timeout_ms": 1000,
		"reads":      reads,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(checksDir, id+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readGreenJSON(t *testing.T, dir string) heavy.GreenProof {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "green.json"))
	if err != nil {
		t.Fatalf("reading green.json: %v", err)
	}
	var gp heavy.GreenProof
	if err := json.Unmarshal(raw, &gp); err != nil {
		t.Fatalf("unmarshaling green.json: %v", err)
	}
	return gp
}

func TestSettleDetachedHeavyProofAdvancesWatermarksAndGreen(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		return []HeavyCheck{
			{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}},
			{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}},
		}, nil
	})
	writeActiveHeavyCheckDecl(t, h.root, "chk-a", []string{"a/"})
	writeActiveHeavyCheckDecl(t, h.root, "chk-b", []string{"b/"})
	runGit(t, h.root, "add", ".")
	runGit(t, h.root, "commit", "-qm", "chore: declare heavy checks")
	base := runGit(t, h.root, "rev-parse", TrunkRef)
	runGit(t, h.root, "update-ref", heavy.GreenRef, base)

	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed check-watermarks.json at base with chk-b previously red and an open fixer item.
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	h.loop.cfg.Now = func() time.Time { return now }
	seedWM := heavy.CheckWatermarks{
		Version:   heavy.CheckWatermarksVersion,
		UpdatedAt: now.Add(-time.Minute),
		Checks: map[string]heavy.CheckWatermark{
			"chk-a": {CheckID: "chk-a", Status: "green", GreenCommit: base, LastJudgedCommit: base, Reads: []string{"a/"}},
			"chk-b": {CheckID: "chk-b", Status: "red", GreenCommit: base, LastJudgedCommit: base, RedSinceCommit: base, Reads: []string{"b/"}},
		},
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, seedWM); err != nil {
		t.Fatal(err)
	}

	// Advance trunk to tip and simulate an open fixer-main-* item.
	if err := os.MkdirAll(filepath.Join(h.root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	tip := h.land("item-fix", "b/fix.txt", "fixed\n")
	fixerID := TrunkFixerID(base)
	s, err := store.Open(ctx, h.path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := buildFixtureItemEnvelope(fixerID, "fix chk-b", StateInQueue, "the full gate is green at "+shortSHA(base)+" (red: chk-b)", []string{"b/"})
		if err != nil {
			return err
		}
		_, err = item.ApplyFiledWithSource(ctx, tx, env, Utility, item.IntakeSourceGenerated)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	// Run HeavyRunner with DeferSettlement: true (matching heavy_proof_supervisor).
	hold, busy, err := acquireLoopLock(ctx, h.root)
	if err != nil || busy || hold == nil {
		t.Fatalf("acquireLoopLock: busy=%v err=%v", busy, err)
	}
	runner := HeavyRunner{
		Root:            h.root,
		Work:            filepath.Join(h.loop.cfg.LaneRoot, ".rolling", "worktree"),
		Trunk:           TrunkRef,
		Store:           h.path,
		Lock:            hold,
		DeferSettlement: true,
		Now:             func() time.Time { return now },
		Judge: func(jctx context.Context, _ string, _ string) ([]HeavyCheck, error) {
			c1 := HeavyCheck{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}}
			c2 := HeavyCheck{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}
			return []HeavyCheck{c1, c2}, nil
		},
	}
	attempt, err := runner.RunAttempt(ctx, tip)
	hold.Close()
	if err != nil {
		t.Fatalf("RunAttempt (DeferSettlement=true): %v", err)
	}

	// Before settlement, refs/tillr/green must still be at base because settlement was deferred.
	if got, err := heavy.Green(ctx, h.root); err != nil || got != base {
		t.Fatalf("before settlement, refs/tillr/green = %q (err=%v), want %s", got, err, base)
	}

	// Settle the deferred rolling proof.
	done := heavyrun.HeavyProofDone{
		Attempt:      attempt,
		FinishedAtMS: now.UnixMilli(),
	}
	if err := h.loop.settleDetachedHeavyProof(ctx, dir, done); err != nil {
		t.Fatalf("settleDetachedHeavyProof: %v", err)
	}

	// Verify check-watermarks.json, refs/tillr/green, green.json, and green-<tip>.json all advanced to tip.
	active, err := heavy.ReadActiveHeavyDeclarations(h.root)
	if err != nil {
		t.Fatal(err)
	}
	wm, err := heavy.ReadCheckWatermarks(ctx, h.root, dir, h.path, active)
	if err != nil {
		t.Fatalf("ReadCheckWatermarks: %v", err)
	}
	for _, id := range []string{"chk-a", "chk-b"} {
		c := wm.Checks[id]
		if c.Status != "green" || c.GreenCommit != tip {
			t.Fatalf("watermark %s = %+v, want status=green green_commit=%s", id, c, tip)
		}
	}
	if got, err := heavy.Green(ctx, h.root); err != nil || got != tip {
		t.Fatalf("refs/tillr/green after settlement = %q (err=%v), want %s", got, err, tip)
	}
	if gp := readGreenJSON(t, dir); gp.Commit != tip {
		t.Fatalf("green.json commit = %q, want %s", gp.Commit, tip)
	}
	if _, err := os.Stat(filepath.Join(dir, "green-"+tip+".json")); err != nil {
		t.Fatalf("green-%s.json missing: %v", tip, err)
	}
	// Both checks went green on a scheduled proof, so both must clear the
	// drain-repair-refused alert that is keyed on repaired_checks.
	if got := latestRepairClearedCheckIDs(t, h.path); !slices.Equal(got, []string{"chk-a", "chk-b"}) {
		t.Fatalf("latest drain.repair-cleared repaired_checks = %v, want [chk-a chk-b]", got)
	}
}

// latestRepairClearedCheckIDs returns the check IDs carried by the newest
// drain.repair-cleared event in the store at storePath.
func latestRepairClearedCheckIDs(t *testing.T, storePath string) []string {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var raw string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, repairWatermarkClearedKind).Scan(&raw)
	}); err != nil {
		t.Fatalf("read drain.repair-cleared event: %v", err)
	}
	var payload struct {
		RepairedChecks []struct {
			CheckID string `json:"check_id"`
		} `json:"repaired_checks"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode drain.repair-cleared payload %q: %v", raw, err)
	}
	ids := make([]string, 0, len(payload.RepairedChecks))
	for _, c := range payload.RepairedChecks {
		ids = append(ids, c.CheckID)
	}
	return ids
}

func TestSettleDetachedHeavyProofPartialPassDerivesGlobalGreen(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, nil)
	writeActiveHeavyCheckDecl(t, h.root, "chk-a", []string{"a/"})
	writeActiveHeavyCheckDecl(t, h.root, "chk-b", []string{"b/"})
	runGit(t, h.root, "add", ".")
	runGit(t, h.root, "commit", "-qm", "chore: declare heavy checks")
	base := runGit(t, h.root, "rev-parse", TrunkRef)
	runGit(t, h.root, "update-ref", heavy.GreenRef, base)

	if err := os.MkdirAll(filepath.Join(h.root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	mid := h.land("item-mid", "b/ok.txt", "ok\n")
	tip := h.land("item-tip", "b/broken.txt", "broken\n")

	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)
	h.loop.cfg.Now = func() time.Time { return now }

	// chk-a is still at base, chk-b was green at mid.
	seedWM := heavy.CheckWatermarks{
		Version:   heavy.CheckWatermarksVersion,
		UpdatedAt: now.Add(-time.Minute),
		Checks: map[string]heavy.CheckWatermark{
			"chk-a": {CheckID: "chk-a", Status: "green", GreenCommit: base, LastJudgedCommit: base, Reads: []string{"a/"}},
			"chk-b": {CheckID: "chk-b", Status: "green", GreenCommit: mid, LastJudgedCommit: mid, Reads: []string{"b/"}},
		},
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, seedWM); err != nil {
		t.Fatal(err)
	}

	// Detached proof at tip: chk-a passes, chk-b fails -> run.Result is "red",
	// yet oldest green_commit across {chk-a: tip, chk-b: mid} is now mid!
	done := heavyrun.HeavyProofDone{
		Attempt: HeavyAttempt{
			HeavyOutcome: HeavyOutcome{
				Runs: []HeavyRun{{
					BaseSHA: base,
					TipSHA:  tip,
					Result:  "red",
					Checks: []HeavyCheck{
						{CheckID: "chk-a", Result: "pass", Reads: []string{"a/"}},
						{CheckID: "chk-b", Result: "fail", Reads: []string{"b/"}, Detail: "broken"},
					},
				}},
			},
		},
		FinishedAtMS: now.UnixMilli(),
	}
	if err := h.loop.settleDetachedHeavyProof(ctx, dir, done); err != nil {
		t.Fatalf("settleDetachedHeavyProof: %v", err)
	}

	if got, err := heavy.Green(ctx, h.root); err != nil || got != mid {
		t.Fatalf("refs/tillr/green after partial pass settlement = %q (err=%v), want %s", got, err, mid)
	}
	if gp := readGreenJSON(t, dir); gp.Commit != mid {
		t.Fatalf("green.json commit = %q, want %s", gp.Commit, mid)
	}
	// Only chk-a passed at tip; chk-b stayed red, so it must not clear its alert.
	if got := latestRepairClearedCheckIDs(t, h.path); !slices.Equal(got, []string{"chk-a"}) {
		t.Fatalf("latest drain.repair-cleared repaired_checks = %v, want [chk-a]", got)
	}
}

func TestPreDispatchFixerProvedAdvancesWatermarksAndGreen(t *testing.T) {
	f, l, _, red := fixerRoutingFixture(t)
	ctx := context.Background()

	// Declare two active heavy checks: chk-a (a/) and chk-b (b/).
	writeActiveHeavyCheckDecl(t, f.root, "chk-a", []string{"a/"})
	writeActiveHeavyCheckDecl(t, f.root, "chk-b", []string{"b/"})
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "chore: declare heavy checks")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", heavy.GreenRef, base)

	// Commit redCommit touching b/ so chk-b fails there while chk-a is green at redCommit.
	if err := os.MkdirAll(filepath.Join(f.root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "b", "broken.txt"), "broken\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "feat: break chk-b")
	redCommit := runGit(t, f.root, "rev-parse", TrunkRef)

	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := l.cfg.Now().UTC()
	seedWM := heavy.CheckWatermarks{
		Version:   heavy.CheckWatermarksVersion,
		UpdatedAt: now.Add(-time.Minute),
		Checks: map[string]heavy.CheckWatermark{
			"chk-a": {CheckID: "chk-a", Status: "green", GreenCommit: redCommit, LastJudgedCommit: redCommit, Reads: []string{"a/"}},
			"chk-b": {CheckID: "chk-b", Status: "red", GreenCommit: base, LastJudgedCommit: redCommit, RedSinceCommit: redCommit, Reads: []string{"b/"}},
		},
	}
	if err := heavyrun.PublishHeavyJSON(dir, heavy.CheckWatermarksFile, seedWM); err != nil {
		t.Fatal(err)
	}

	// Update existing fixer item to target chk-b at redCommit.
	fixerID := TrunkFixerID(red)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`,
			"the full gate is green at "+shortSHA(redCommit)+" (red: chk-b)", fixerID); err != nil {
			return err
		}
		return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{
			"fixer_item": fixerID,
			"red_sha":    redCommit,
		}, now)
	})

	// Advance HEAD touching b/ (repairing chk-b; a/ is untouched so chk-a carries forward to HEAD).
	writeForkFile(t, filepath.Join(f.root, "b", "broken.txt"), "repaired\n")
	runGit(t, f.root, "commit", "-qam", "fix: repair chk-b")
	head := runGit(t, f.root, "rev-parse", TrunkRef)

	l.cfg.Steps = &predispatchTestSteps{
		Steps: l.cfg.Steps,
		fn: func(ctx context.Context, workDir, checkID, selector string) (HeavyCheck, error) {
			if checkID != "chk-b" {
				t.Fatalf("unexpected checkID %q, want chk-b", checkID)
			}
			return HeavyCheck{CheckID: "chk-b", Result: "pass", Reads: []string{"b/"}}, nil
		},
	}
	spy := &predispatchSpyStager{next: l.cfg.Stage}
	l.cfg.Stage = spy

	d := Decision{
		Action:     ActionDispatch,
		ItemID:     fixerID,
		LaneID:     "lane-1",
		RunRequest: &run.Request{RunID: "run-predispatch-wm-1", ItemID: fixerID, LaneID: "lane-1", Backend: "fixture"},
	}
	staged, err := l.stageDispatches(ctx, []Decision{d}, redCommit, &LoopResult{})
	if err != nil {
		t.Fatalf("stageDispatches: %v", err)
	}
	if len(staged) != 0 || len(spy.staged) != 0 {
		t.Fatalf("expected 0 staged dispatches after pre-dispatch pass, got staged=%d spy=%d", len(staged), len(spy.staged))
	}

	// Verify drain.fixer-proved was recorded.
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		proof, err := fixerProvedProof(r, fixerID)
		if err != nil || proof == nil || proof.Green != head {
			t.Fatalf("fixerProvedProof = %+v, %v; want Green=%s", proof, err, head)
		}
		var recovered string
		if err := r.QueryRow(`SELECT COALESCE(json_extract(payload, '$.repaired_checks[0].check_id'), '')
FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, repairWatermarkClearedKind).Scan(&recovered); err != nil {
			t.Fatalf("read repair recovery event: %v", err)
		}
		if recovered != "chk-b" {
			t.Fatalf("recovered check = %q, want chk-b", recovered)
		}
		var progressTip, progressPhase, progressOutcome string
		if err := r.QueryRow(`SELECT COALESCE(json_extract(payload, '$.tip_sha'), ''),
COALESCE(json_extract(payload, '$.phase'), ''), COALESCE(json_extract(payload, '$.outcome'), '')
FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, HeavyProgressKind).Scan(&progressTip, &progressPhase, &progressOutcome); err != nil {
			t.Fatalf("read watermark-derived progress event: %v", err)
		}
		if progressTip != head || progressPhase != "ended" || progressOutcome != "green" {
			t.Fatalf("progress = (%q, %q, %q), want (%q, ended, green)", progressTip, progressPhase, progressOutcome, head)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify check-watermarks.json, refs/tillr/green, green.json, and green-<head>.json all advanced to head.
	active, err := heavy.ReadActiveHeavyDeclarations(f.root)
	if err != nil {
		t.Fatal(err)
	}
	wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, f.storePath, active)
	if err != nil {
		t.Fatalf("ReadCheckWatermarks: %v", err)
	}
	for _, id := range []string{"chk-a", "chk-b"} {
		c := wm.Checks[id]
		if c.Status != "green" || c.GreenCommit != head {
			t.Fatalf("watermark %s = %+v, want status=green green_commit=%s", id, c, head)
		}
	}
	if got, err := heavy.Green(ctx, f.root); err != nil || got != head {
		t.Fatalf("refs/tillr/green after pre-dispatch fixer-proved = %q (err=%v), want %s", got, err, head)
	}
	if gp := readGreenJSON(t, dir); gp.Commit != head {
		t.Fatalf("green.json commit = %q, want %s", gp.Commit, head)
	}
	if _, err := os.Stat(filepath.Join(dir, "green-"+head+".json")); err != nil {
		t.Fatalf("green-%s.json missing: %v", head, err)
	}
}

func TestSettleDetachedHeavyProofDoesNotBypassRequiredWatermarkFloor(t *testing.T) {
	ctx := context.Background()
	h := newRevertHarness(t, nil)
	base := runGit(t, h.root, "rev-parse", TrunkRef)
	runGit(t, h.root, "update-ref", heavy.GreenRef, base)
	writeActiveHeavyCheckDecl(t, h.root, "chk-a", []string{"a/"})
	runGit(t, h.root, "add", ".")
	runGit(t, h.root, "commit", "-qm", "declare chk-a")
	proved := runGit(t, h.root, "rev-parse", TrunkRef)

	// A full green receipt for the earlier commit cannot prove the new check on trunk.
	writeActiveHeavyCheckDecl(t, h.root, "chk-b", []string{"b/"})
	runGit(t, h.root, "add", ".")
	runGit(t, h.root, "commit", "-qm", "declare chk-b")
	runGit(t, h.root, "checkout", "--detach", proved)
	dir, err := heavyDirectory(ctx, h.root)
	if err != nil {
		t.Fatal(err)
	}
	done := heavyrun.HeavyProofDone{
		Attempt: HeavyAttempt{HeavyOutcome: HeavyOutcome{Runs: []HeavyRun{{
			BaseSHA: base,
			TipSHA:  proved,
			Result:  "green",
			Checks:  []HeavyCheck{{CheckID: "chk-a", Result: "pass"}},
		}}}},
	}
	if err := h.loop.settleDetachedHeavyProof(ctx, dir, done); err != nil {
		t.Fatal(err)
	}
	if got, err := heavy.Green(ctx, h.root); err != nil || got != base {
		t.Fatalf("green ref with chk-b unproved = %q, %v; want %s", got, err, base)
	}
	wm, err := heavy.ReadCheckWatermarks(ctx, h.root, dir, h.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := wm.Checks["chk-a"].GreenCommit; got != proved {
		t.Fatalf("chk-a watermark = %q; want %s", got, proved)
	}
}

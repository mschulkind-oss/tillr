package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkproof"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStaleFixerAutoCancelOnGreenAdvance(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, red := fixerRoutingFixture(t)

	// Also file a second fixer on the same red commit and park it blocked so we verify
	// only queued fixers are auto-cancelled.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "second red")
	red2 := runGit(t, f.root, "rev-parse", TrunkRef)
	blockedFixer, err := l.fileTrunkFixer(ctx, red2, []string{"go-tool/lint"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(red2): %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, blockedFixer, StateBlocked, l.cfg.Now(), item.WaitingOn{
			Waiter: "owner",
			Reason: "conflict-owner",
		})
		return err
	})

	// While refs/tillr/green is at red (not strictly past red), neither fixer is cancelled.
	runGit(t, f.root, "update-ref", GreenRef, red)
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers at red: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer cancelled while green == red: state=%s", got)
	}

	// Advance trunk and refs/tillr/green strictly past red and red2.
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "green tip")
	greenTip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, greenTip)

	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers after green advance: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("stale queued fixer state = %s, want %s", got, StateResolvedElsewhere)
	}
	// The quiet cancellation records the proof event that exempts it from the
	// resolved-elsewhere-after-run alert.
	if n := countStoreEvents(t, f.storePath, FixerProvedKind, queuedFixer); n != 1 {
		t.Fatalf("%s events for cancelled fixer = %d, want 1", FixerProvedKind, n)
	}
	if n := countStoreEvents(t, f.storePath, FixerProvedKind, blockedFixer); n != 0 {
		t.Fatalf("%s events for blocked fixer = %d, want 0", FixerProvedKind, n)
	}
	if got := fixerState(t, f, blockedFixer); got != StateBlocked {
		t.Fatalf("blocked fixer state = %s, want %s (only queued fixers auto-cancel)", got, StateBlocked)
	}
}

func TestSettledFaultHeavyRepairSupersededByNewerEpochRetires(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-declared")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, red)

	if err := heavycadence.FileBestEffortRepairs(ctx, heavycadence.RepairInput{
		Root:      f.root,
		StorePath: f.storePath,
		TrunkRef:  TrunkRef,
		TipSHA:    red,
		Checks: []heavy.HeavyCheck{{
			CheckID: "go-test-tillr-drain",
			Detail:  "still failing",
		}},
		Now: l.cfg.Now().UTC(),
		FinishedFunc: func(d definition.Definition, state string) bool {
			return d.IsFinished(state)
		},
	}); err != nil {
		t.Fatal(err)
	}

	var repairID string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM items WHERE item_id LIKE 'heavy-repair-%' ORDER BY item_id LIMIT 1`).Scan(&repairID)
	})
	if err := l.holdItemFault(ctx, Candidate{ItemID: repairID, RunID: "run-old-heavy"}, ReasonSettleFailed, "settle failed for obsolete heavy repair"); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		newerID := repairID + "-2"
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,seat,rank,express,updated_at) VALUES(?,?, 'in-queue','build','',0,?)`, newerID, newerID, l.cfg.Now().UnixMilli()); err != nil {
			return err
		}
		return appendEffect(tx, item.AddKind, newerID, map[string]any{"item_id": newerID, "state": "in-queue"}, l.cfg.Now().UTC())
	})

	if err := l.cancelStaleQueuedHeavyRepairs(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedHeavyRepairs for settle-failed superseded repair: %v", err)
	}
	if got := fixerState(t, f, repairID); got != StateResolvedElsewhere {
		t.Fatalf("superseded settle-failed heavy repair state = %s, want %s", got, StateResolvedElsewhere)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if _, held := faults[repairID]; held {
			t.Fatalf("superseded heavy repair retained settle-failed fault: %+v", faults[repairID])
		}
		return nil
	})
}

func TestStaleHeavyRepairAutoResolvesAfterGreenAdvancesPastTarget(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-declared")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, red)

	fileRepair := func(tip string) {
		t.Helper()
		if err := heavycadence.FileBestEffortRepairs(ctx, heavycadence.RepairInput{
			Root:      f.root,
			StorePath: f.storePath,
			TrunkRef:  TrunkRef,
			TipSHA:    tip,
			Checks: []heavy.HeavyCheck{{
				CheckID: "go-test-example",
				Detail:  "still failing",
			}},
			Now: l.cfg.Now().UTC(),
			FinishedFunc: func(d definition.Definition, state string) bool {
				return d.IsFinished(state)
			},
		}); err != nil {
			t.Fatalf("FileBestEffortRepairs(%s): %v", shortSHA(tip), err)
		}
	}
	fileRepair(red)

	var repairID string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM items WHERE item_id LIKE 'heavy-repair-%'`).Scan(&repairID)
	})
	if err := l.cancelStaleQueuedHeavyRepairs(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedHeavyRepairs at target: %v", err)
	}
	if got := fixerState(t, f, repairID); got != StateInQueue {
		t.Fatalf("repair at green == target = %s, want %s", got, StateInQueue)
	}

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "green past repair")
	green := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, green)
	if err := l.cancelStaleQueuedHeavyRepairs(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedHeavyRepairs after green advance: %v", err)
	}
	if got := fixerState(t, f, repairID); got != StateResolvedElsewhere {
		t.Fatalf("repair after green advance = %s, want %s", got, StateResolvedElsewhere)
	}
	if n := countStoreEvents(t, f.storePath, FixerProvedKind, repairID); n != 1 {
		t.Fatalf("%s events for resolved repair = %d, want 1", FixerProvedKind, n)
	}

	// The resolved item no longer deduplicates a later red episode for the same check.
	fileRepair(green)
	fixtureRead(t, f, func(r *store.Reader) error {
		var count int
		var nextID, nextState string
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'heavy-repair-%'`).Scan(&count); err != nil {
			return err
		}
		if count != 2 {
			t.Fatalf("heavy repair count after second red = %d, want 2", count)
		}
		if err := r.QueryRow(`SELECT item_id, state FROM items WHERE item_id LIKE 'heavy-repair-%' ORDER BY item_id DESC LIMIT 1`).Scan(&nextID, &nextState); err != nil {
			return err
		}
		if nextID != repairID+"-2" || nextState != StateInQueue {
			t.Fatalf("fresh repair = (%q, %q), want (%q, %q)", nextID, nextState, repairID+"-2", StateInQueue)
		}
		return nil
	})
}

func TestHeavyRepairTargetSHA(t *testing.T) {
	for _, tc := range []struct {
		text string
		want string
	}{
		{"heavy checks pass on trunk (observed failing at 1234567890ab)", "1234567890ab"},
		{"heavy checks pass on trunk (observed failing at 1234567890ab). log: heavy.log", "1234567890ab"},
		{"heavy checks pass on trunk (observed failing at short)", ""},
		{"unrelated criterion", ""},
	} {
		if got := heavyRepairTargetSHA(tc.text); got != tc.want {
			t.Fatalf("heavyRepairTargetSHA(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestStaleFixerAutoCancelOnCleanTrunkAdvance(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, _ := fixerRoutingFixture(t)

	// An unrecorded commit with no landing, no proof, and no green ref advance must NOT
	// cancel the queued fixer (the failure may still be live on trunk).
	runGit(t, f.root, "commit", "--allow-empty", "-qm", "unverified advance")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on unverified advance: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer cancelled on unverified trunk commit: state=%s", got)
	}

	// Once a clean landing is recorded on the newer trunk tip, the stale queued fixer is
	// automatically cancelled.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-clean", "run-clean", tip, 1)
	})
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers after clean landing: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("stale queued fixer state after clean trunk advance = %s, want %s", got, StateResolvedElsewhere)
	}
}

func TestTrunkFixerPassInheritedLandingDoesNotDuplicate(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, _ := fixerRoutingFixture(t)

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "advance with inherited red")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-inherited", "run-inherited", tip, 1)
	})
	if err := appendJudgment(ctx, f.storePath, GateVerdictKind, "run", "run-inherited", map[string]any{
		"verdict_id": "verdict-inherited",
		"result":     "pass-inherited",
	}, l.cfg.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on pass-inherited landing: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer cancelled by pass-inherited landing: state=%s", got)
	}

	got, err := l.fileTrunkFixer(ctx, tip, []string{"go-tool/unit"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer at moved tip: %v", err)
	}
	if got != queuedFixer {
		t.Fatalf("moved-tip fixer = %q, want existing %q", got, queuedFixer)
	}
	var count int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&count)
	})
	if count != 1 {
		t.Fatalf("fixer-main-* rows = %d, want exactly 1 after moved-tip observation", count)
	}
}

func TestStaleFixerAutoCancelSkipsFailedTipAndCurrentTip(t *testing.T) {
	ctx := context.Background()
	f, l, oldFixer, _ := fixerRoutingFixture(t)

	runGit(t, f.root, "commit", "--allow-empty", "-qm", "newer tip")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	tipFixer, err := l.fileTrunkFixer(ctx, tip, []string{"go-tool/lint"}, GateOutcome{SuspectPaths: []string{"base.txt"}})
	if err != nil {
		t.Fatalf("fileTrunkFixer(tip): %v", err)
	}

	// Record a landing at tip, but mark tip as failed in trunk_proofs: neither fixer
	// should be cancelled because the trunk advance is not clean.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, "item-next", "run-next", tip, 1); err != nil {
			return err
		}
		return trunkproof.RecordState(tx, tip, trunkproof.StateFailed, l.cfg.Now().UTC())
	})
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on failed tip: %v", err)
	}
	if got := fixerState(t, f, oldFixer); got != StateInQueue {
		t.Fatalf("oldFixer cancelled despite failed trunk proof at tip: state=%s", got)
	}
	if got := fixerState(t, f, tipFixer); got != StateInQueue {
		t.Fatalf("tipFixer cancelled despite failed trunk proof at tip: state=%s", got)
	}

	// Once tip is proved clean in trunk_proofs, oldFixer (behind tip) is cancelled, while
	// tipFixer (targeting tip itself, not strictly behind it) remains queued.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := trunkproof.RecordState(tx, tip, trunkproof.StateProving, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return trunkproof.RecordState(tx, tip, trunkproof.StateProved, l.cfg.Now().UTC())
	})
	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers on proved tip: %v", err)
	}
	if got := fixerState(t, f, oldFixer); got != StateResolvedElsewhere {
		t.Fatalf("oldFixer state after proved tip = %s, want %s", got, StateResolvedElsewhere)
	}
	if got := fixerState(t, f, tipFixer); got != StateInQueue {
		t.Fatalf("tipFixer targeting current tip was wrongly cancelled: state=%s", got)
	}
}

func TestStaleFixerAutoCancelRefusesWhileDisabledFailedOnMatches(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, red := fixerRoutingFixture(t)

	// Disable a suite/test with failed_on matching red in tillr-disabled-tests.json, then
	// advance trunk cleanly (clean landing, proved tip, and green ref) without re-enabling it.
	writeForkFile(t, f.root+"/tillr-disabled-tests.json", `{"version":1,"disabled":[{"selector":"go-test","source":"trunk-proof","failed_on":"`+red+`"}]}`+"\n")
	runGit(t, f.root, "add", "tillr-disabled-tests.json")
	runGit(t, f.root, "commit", "-qm", "disable failing suite")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, tip)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if err := recordFixtureLanding(tx, "item-clean", "run-clean", tip, 1); err != nil {
			return err
		}
		if err := trunkproof.RecordState(tx, tip, trunkproof.StateProving, l.cfg.Now().UTC()); err != nil {
			return err
		}
		return trunkproof.RecordState(tx, tip, trunkproof.StateProved, l.cfg.Now().UTC())
	})

	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers while disabled: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer cancelled while tillr-disabled-tests.json still disables failed_on=%s: state=%s", red, got)
	}

	// Re-enable the test (remove the entry) and advance trunk/green cleanly: now the stale
	// queued fixer may be auto-cancelled.
	writeForkFile(t, f.root+"/tillr-disabled-tests.json", `{"version":1,"disabled":[]}`+"\n")
	runGit(t, f.root, "add", "tillr-disabled-tests.json")
	runGit(t, f.root, "commit", "-qm", "re-enable suite")
	tip2 := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, tip2)

	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers after re-enable: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("queued fixer state after re-enable = %s, want %s", got, StateResolvedElsewhere)
	}
}

func TestStaleFixerAutoCancelAllowsUnrelatedDisabledEntries(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, red := fixerRoutingFixture(t)

	// Configure a custom disabled_tests path with an entry for a different commit.
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate"), 0o755); err != nil {
		t.Fatalf("mkdir tools/gate: %v", err)
	}
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n")
	writeForkFile(t, filepath.Join(f.root, "tools", "gate", "disabled-tests.json"), `{"version":1,"disabled":[{"selector":"go-test","source":"trunk-proof","failed_on":"0000000000000000000000000000000000000000"}]}`+"\n")
	runGit(t, f.root, "add", ".tillr.toml", "tools/gate/disabled-tests.json")
	runGit(t, f.root, "commit", "-qm", "unrelated disabled entry")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, tip)

	if err := l.cancelStaleQueuedFixers(ctx); err != nil {
		t.Fatalf("cancelStaleQueuedFixers with unrelated disabled entry: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("queued fixer with unrelated disabled entry (red=%s) state = %s, want %s", red, got, StateResolvedElsewhere)
	}
}

func TestResolveProvedFixersRefusesWhileDisabledFailedOnMatches(t *testing.T) {
	ctx := context.Background()
	f, l, queuedFixer, red := fixerRoutingFixture(t)

	// Disable a suite/test with failed_on matching red in tillr-disabled-tests.json, then
	// advance trunk and record both refs/tillr/green and a green proof JSON on the later commit.
	writeForkFile(t, f.root+"/tillr-disabled-tests.json", `{"version":1,"disabled":[{"selector":"go-test","source":"trunk-proof","failed_on":"`+red+`"}]}`+"\n")
	runGit(t, f.root, "add", "tillr-disabled-tests.json")
	runGit(t, f.root, "commit", "-qm", "disable failing suite")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, tip)
	later := l.cfg.Now().UTC().Add(time.Minute)

	// 1. greenSuperseded path (refs/tillr/green without green proof JSON) must refuse.
	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatalf("resolveProvedFixers (greenSuperseded while disabled): %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer resolved via greenSuperseded while tillr-disabled-tests.json still disables failed_on=%s: state=%s", red, got)
	}

	// 2. Recorded green proof JSON path (proofs loop) must also refuse while disabled.
	writeGreenProof(t, l, tip, later, []string{"go-tool/unit"})
	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatalf("resolveProvedFixers (green proof while disabled): %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateInQueue {
		t.Fatalf("queued fixer resolved via green proof while tillr-disabled-tests.json still disables failed_on=%s: state=%s", red, got)
	}

	// 3. Re-enable the test and record a green proof on the new commit: now resolveProvedFixers
	// transitions the fixer to StateResolvedElsewhere.
	writeForkFile(t, f.root+"/tillr-disabled-tests.json", `{"version":1,"disabled":[]}`+"\n")
	runGit(t, f.root, "add", "tillr-disabled-tests.json")
	runGit(t, f.root, "commit", "-qm", "re-enable suite")
	tip2 := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, tip2)
	writeGreenProof(t, l, tip2, later.Add(time.Minute), []string{"go-tool/unit"})

	if err := l.resolveProvedFixers(ctx); err != nil {
		t.Fatalf("resolveProvedFixers after re-enable: %v", err)
	}
	if got := fixerState(t, f, queuedFixer); got != StateResolvedElsewhere {
		t.Fatalf("queued fixer state after re-enable = %s, want %s", got, StateResolvedElsewhere)
	}
}

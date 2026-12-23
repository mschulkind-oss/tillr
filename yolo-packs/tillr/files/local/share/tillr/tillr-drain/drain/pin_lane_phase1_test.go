package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// phase1Setup stages lane-1 from a passFixture and returns the fixture, the loop, the trunk
// tip the stage was taken against, and the lane worktree path.
func phase1Setup(t *testing.T) (refusalLoopFixture, *Loop, string, string) {
	t.Helper()
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	if err := l.stageLanes(ctx); err != nil {
		t.Fatal(err)
	}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("applyPlan: %v/%v", ok, err)
	}
	return f, l, base, l.lanePath("lane-1")
}

// advanceTrunk lands one more commit on the trunk checkout and returns the new tip.
func advanceTrunk(t *testing.T, root, file string) string {
	t.Helper()
	writeForkFile(t, filepath.Join(root, file), "advance "+file+"\n")
	runGit(t, root, "add", file)
	runGit(t, root, "commit", "-qm", "advance "+file)
	return strings.TrimSpace(runGit(t, root, "rev-parse", TrunkRef))
}

func pinRefValue(t *testing.T, root, id string) string {
	t.Helper()
	return strings.TrimSpace(runGit(t, root, "for-each-ref", "--format=%(objectname)", itemPinRef(id)))
}

// A lane directory replaced by a regular file makes stat(<lane>/worktree) fail with ENOTDIR,
// which is not os.ErrNotExist: phase 1 returns that error and the item pin is left alone (R-ISD1).
func TestPhaseOneLaneStatNonAbsenceFailsWithoutPinMutation(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	pin := offTrunkCommit(t, f.root, base, "side-stat.txt", "side stat\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	if err := os.RemoveAll(l.laneDirPath("lane-1")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(l.laneDirPath("lane-1")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.laneDirPath("lane-1"), []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := Decision{ItemID: "item-a", LaneID: "lane-1"}
	if _, err := l.proveCarriedHeads(ctx, d, base); err == nil {
		t.Fatal("phase 1 with a non-absence lane stat error returned no error")
	}
	if got := pinRefValue(t, f.root, "item-a"); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
}

// A lane whose .git stat fails for a reason other than absence (a path component is a regular
// file, so the symlinked .git resolves through ENOTDIR) fails phase 1, and the pin is left alone.
func TestPhaseOneLaneDotGitStatNonAbsenceFailsWithoutPinMutation(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	pin := offTrunkCommit(t, f.root, base, "side-dotgit.txt", "side dotgit\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	if err := os.RemoveAll(l.laneDirPath("lane-1")); err != nil {
		t.Fatal(err)
	}
	wt := l.lanePath("lane-1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "file"), []byte("file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(wt, "file", "x"), filepath.Join(wt, ".git")); err != nil {
		t.Fatal(err)
	}
	d := Decision{ItemID: "item-a", LaneID: "lane-1"}
	if _, err := l.proveCarriedHeads(ctx, d, base); err == nil {
		t.Fatal("phase 1 with a broken .git stat returned no error")
	}
	if got := pinRefValue(t, f.root, "item-a"); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
}

// A lane HEAD that does not resolve to a commit (an unborn branch) fails HEAD^{commit} in phase 1,
// and a stale item pin is left alone.
func TestPhaseOneNonCommitLaneHeadFailsWithoutPinMutation(t *testing.T) {
	ctx := context.Background()
	f, l, _, wt := phase1Setup(t)
	runGit(t, wt, "symbolic-ref", "HEAD", "refs/heads/no-such-branch")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	pin := offTrunkCommit(t, f.root, base, "side-nocommit.txt", "side nocommit\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), pin)
	if _, err := l.proveCarriedHeads(ctx, Decision{ItemID: "item-a", LaneID: "lane-1"}, base); err == nil {
		t.Fatal("phase 1 with an unborn lane HEAD returned no error")
	}
	if got := pinRefValue(t, f.root, "item-a"); got != pin {
		t.Fatalf("item pin moved to %s, want %s", got, pin)
	}
}

// D-ISD4 test group 6: a stale lane worktree HEAD with a blob item pin fails phase 1; the lane
// HEAD is unchanged and the blob pin is intact.
func TestPhaseOneStaleLaneWithBlobPinFailsWithoutMutation(t *testing.T) {
	ctx := context.Background()
	f, l, _, wt := phase1Setup(t)
	headBefore := runGit(t, wt, "rev-parse", "HEAD")
	advanceTrunk(t, f.root, "advance-group6.txt")
	blobFile := filepath.Join(t.TempDir(), "blob.txt")
	if err := os.WriteFile(blobFile, []byte("not a commit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", blobFile))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), blob)
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	if _, err := l.proveCarriedHeads(ctx, Decision{ItemID: "item-a", LaneID: "lane-1"}, trunk); err == nil {
		t.Fatal("phase 1 with a stale lane and a blob pin returned no error")
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != headBefore {
		t.Fatalf("lane HEAD moved to %s, want %s", got, headBefore)
	}
	if got := pinRefValue(t, f.root, "item-a"); got != blob {
		t.Fatalf("blob pin moved to %s, want %s", got, blob)
	}
}

// D-ISD4 test group 8, warm: a stale warm lane is reset in place to the trunk tip while the
// independently proved keep(P) pin survives a post-phase-1 mutation to a blob.
func TestWarmStaleLaneResetKeepsProvedPinAfterPhaseOneMutation(t *testing.T) {
	ctx := context.Background()
	f, l, _, wt := phase1Setup(t)
	trunk := advanceTrunk(t, f.root, "advance-warm.txt")
	keep := trunk
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), keep)
	d := Decision{ItemID: "item-a", LaneID: "lane-1"}
	proof := carriedProof{inScope: true, mainSHA: trunk, pin: PinVerdict{Kind: PinVerdictKeep, SHA: keep}, laneStale: true}

	blobFile := filepath.Join(t.TempDir(), "blob.txt")
	if err := os.WriteFile(blobFile, []byte("moved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", blobFile))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), blob)

	verdict, err := l.applyItemPinAndLane(ctx, d, proof)
	if err != nil {
		t.Fatalf("phase 2 after post-phase-1 mutation: %v", err)
	}
	if verdict.Kind != PinVerdictKeep || verdict.SHA != keep {
		t.Fatalf("verdict = %+v, want keep %s", verdict, keep)
	}
	if got := runGit(t, wt, "rev-parse", "HEAD"); got != trunk {
		t.Fatalf("warm lane HEAD = %s, want reset to %s", got, trunk)
	}
	if got := pinRefValue(t, f.root, "item-a"); got == "" {
		t.Fatal("pin ref was deleted by a keep verdict")
	}
}

// D-ISD4 test group 8, cold: a collected lane keeps P after the stale carried head H is dropped
// and the pin is moved after phase 1. H is dropped, the pin ref is preserved and the restored
// source is P, not the moved pin target.
func TestColdCollectedLaneKeepsProvedPinAfterDroppingStaleHead(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	keep := offTrunkCommit(t, f.root, base, "side-cold-keep.txt", "keep P\n")
	stale := offTrunkCommit(t, f.root, base, "side-cold-stale.txt", "stale H\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), keep)
	d := Decision{ItemID: "item-a", LaneID: "lane-1"}
	proof := carriedProof{inScope: true, mainSHA: base, stale: map[string]bool{stale: true}, pin: PinVerdict{Kind: PinVerdictKeep, SHA: keep}}
	spec := StageSpec{ItemID: "item-a", KeptHeadSHA: stale, KeptItemBaseSHA: base, Continue: true}

	blobFile := filepath.Join(t.TempDir(), "moved.txt")
	if err := os.WriteFile(blobFile, []byte("moved\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	moved := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", blobFile))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), moved)

	dropStaleCarriedHead(&spec, &d, proof)
	if spec.KeptHeadSHA != "" || spec.Continue {
		t.Fatalf("stale head H kept after drop: %+v", spec)
	}
	verdict, err := l.applyItemPinAndLane(ctx, d, proof)
	if err != nil {
		t.Fatalf("cold phase 2 after post-phase-1 mutation: %v", err)
	}
	if verdict.Kind != PinVerdictKeep || verdict.SHA != keep {
		t.Fatalf("verdict = %+v, want keep %s", verdict, keep)
	}
	if got := pinRefValue(t, f.root, "item-a"); got != moved {
		t.Fatalf("pin ref = %s, want it preserved at %s", got, moved)
	}
	restored, err := (&LaneStager{Root: f.root}).restoreSourcePin(ctx, StageSpec{ItemID: "item-a", PinVerdict: verdict})
	if err != nil || restored != keep {
		t.Fatalf("restored source = %q, %v; want the proved P %s", restored, err, keep)
	}
}

// Direct no-verdict proof: an in-scope spec with no verdict proves its existing pin against
// spec.BaseSHA read-only. A pin that predates a landed body_ref update is dropped, a current pin
// is kept as P, and a blob pin is refused before any lane directory is created.
func TestNoVerdictStagerProvesPinBeforeWorktree(t *testing.T) {
	ctx := context.Background()
	f, _ := passFixture(t, "item-a")
	s := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	side := offTrunkCommit(t, f.root, base, "side-nov.txt", "side nov\n")
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), side)
	writeForkFile(t, filepath.Join(f.root, "plan.md"), "<!-- tillr: item id=\"item-a\" paths=\"tools/\" -->\n\nDefinition of item-a.\n")
	runGit(t, f.root, "add", "plan.md")
	runGit(t, f.root, "commit", "-qm", "docs: trunk adds the body source")
	tip := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET body_ref = 'plan.md' WHERE item_id = 'item-a'`)
		return err
	})

	if v, err := s.effectivePinVerdict(ctx, StageSpec{ItemID: "item-a", BaseSHA: tip}); err != nil || v.Kind != PinVerdictDropped {
		t.Fatalf("stale pin verdict = %+v, %v; want dropped", v, err)
	}
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), tip)
	if v, err := s.effectivePinVerdict(ctx, StageSpec{ItemID: "item-a", BaseSHA: tip}); err != nil || v.Kind != PinVerdictKeep || v.SHA != tip {
		t.Fatalf("current pin verdict = %+v, %v; want keep %s", v, err, tip)
	}
	blobFile := filepath.Join(t.TempDir(), "nov-blob.txt")
	if err := os.WriteFile(blobFile, []byte("blob\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := strings.TrimSpace(runGit(t, f.root, "hash-object", "-w", blobFile))
	runGit(t, f.root, "update-ref", itemPinRef("item-a"), blob)
	laneDir := filepath.Join(f.laneRoot, "lane-nov")
	if err := s.Stage(ctx, StageSpec{ItemID: "item-a", LaneID: "lane-nov", BaseSHA: tip}); err == nil {
		t.Fatal("no-verdict Stage with a blob pin returned no error")
	}
	if _, err := os.Stat(laneDir); err == nil {
		t.Fatal("no-verdict Stage created the lane directory before refusing the blob pin")
	}
}

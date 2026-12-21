package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestMechanicalConflictRebaseAdvancesOntoTrunkWithZeroWorkerRuns(t *testing.T) {
	f, l, steps, c, _, report := ordinaryCandidateFixture(t)
	// Set a distinct commit author and message on the candidate to verify preservation.
	runGit(t, c.Worktree, "commit", "--amend", "--author", "Worker Author <worker@example.com>", "-m", "feat: worker original message")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	origHead := c.HeadSHA

	// Advance trunk on an unrelated file.
	writeForkFile(t, filepath.Join(f.root, "unrelated.txt"), "trunk line\n")
	runGit(t, f.root, "add", "unrelated.txt")
	runGit(t, f.root, "commit", "-qm", "chore: advance trunk")
	tip := runGit(t, f.root, "rev-parse", TrunkRef)

	var result LoopResult
	_, landed, err := l.conflictFix(context.Background(), c, LandOutcome{
		Result:        LandSquashConflict,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in stale.txt"},
	}, &result, &PassTiming{})
	if err != nil || !landed {
		t.Fatalf("conflictFix = (landed=%v, err=%v), want (true, nil)\n%s", landed, err, report.String())
	}
	if len(steps.gated) != 1 {
		t.Fatalf("gated = %d, want 1", len(steps.gated))
	}
	if steps.gated[0].BaseSHA != tip {
		t.Fatalf("gated BaseSHA = %s, want %s", steps.gated[0].BaseSHA, tip)
	}
	if steps.gated[0].RebasedFromHead != origHead {
		t.Fatalf("RebasedFromHead = %s, want %s", steps.gated[0].RebasedFromHead, origHead)
	}
	if steps.gated[0].MechanicalRebaseCount != 1 {
		t.Fatalf("mechanicalRebaseCount = %d, want 1", steps.gated[0].MechanicalRebaseCount)
	}
	// Verify author and message were preserved on the worker commit.
	workerHead := steps.gated[0].HeadSHA
	if steps.gated[0].WorkerHeadSHA != "" {
		workerHead = steps.gated[0].WorkerHeadSHA
	}
	author := runGit(t, c.Worktree, "log", "-1", "--format=%an <%ae>", workerHead)
	if author != "Worker Author <worker@example.com>" {
		t.Fatalf("author = %q, want %q", author, "Worker Author <worker@example.com>")
	}
	msg := runGit(t, c.Worktree, "log", "-1", "--format=%s", workerHead)
	if msg != "feat: worker original message" {
		t.Fatalf("msg = %q, want %q", msg, "feat: worker original message")
	}
	// Verify base_sha and item_base_sha updated.
	for _, name := range []string{BaseSHAFile, ItemBaseSHAFile} {
		raw, err := os.ReadFile(filepath.Join(l.laneDirPath(c.LaneID), name))
		if err != nil || strings.TrimSpace(string(raw)) != tip {
			t.Fatalf("%s = %q (%v), want %s", name, raw, err, tip)
		}
	}
	// Verify zero -cfix run.allocate events and candidate.prepared appended.
	s, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var cfixCount, preparedCount int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'run.allocate' AND object_id LIKE '%-cfix'`).Scan(&cfixCount); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = ? AND object_id = ?`, candidatePreparedKind, c.RunID).Scan(&preparedCount)
	}); err != nil {
		t.Fatal(err)
	}
	if cfixCount != 0 {
		t.Fatalf("cfix run.allocate count = %d, want 0", cfixCount)
	}
	if preparedCount == 0 {
		t.Fatalf("expected %s event for %s", candidatePreparedKind, c.RunID)
	}
}

func TestEffectiveBaseAvoidsFalseConflictOnWorkerRebasedCommit(t *testing.T) {
	f, l, _, c, oldBase, _ := ordinaryCandidateFixture(t)

	// Trunk advances twice: t1 modifies shared.txt, t2 modifies other.txt.
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk t1\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "trunk t1")
	t1 := runGit(t, f.root, "rev-parse", TrunkRef)

	writeForkFile(t, filepath.Join(f.root, "other.txt"), "trunk t2\n")
	runGit(t, f.root, "add", "other.txt")
	runGit(t, f.root, "commit", "-qm", "trunk t2")
	t2 := runGit(t, f.root, "rev-parse", TrunkRef)

	// Worker rebased its branch onto t1 (even though recorded c.BaseSHA is still oldBase).
	runGit(t, c.Worktree, "reset", "--hard", t1)
	writeForkFile(t, filepath.Join(c.Worktree, "worker_only.txt"), "worker line\n")
	runGit(t, c.Worktree, "add", "worker_only.txt")
	runGit(t, c.Worktree, "commit", "-qm", "worker rebased onto t1")
	c.HeadSHA = runGit(t, c.Worktree, "rev-parse", "HEAD")
	c.BaseSHA = oldBase

	// Without effectiveBase, merge-tree --merge-base=oldBase t2 c.HeadSHA would conflict on shared.txt?
	// Make t2 also touch shared.txt in a way that conflicts with oldBase..t1 if replayed from oldBase:
	writeForkFile(t, filepath.Join(f.root, "shared.txt"), "trunk t2 overwrote shared\n")
	runGit(t, f.root, "add", "shared.txt")
	runGit(t, f.root, "commit", "-qm", "trunk t2 edits shared")
	t2 = runGit(t, f.root, "rev-parse", TrunkRef)

	// Confirm raw oldBase merge-tree WOULD report a false conflict.
	rawOut := mergeTreeOut(l.cfg.Root, oldBase, t2, c.HeadSHA)
	if !strings.Contains(rawOut, "CONFLICT") {
		t.Fatalf("expected raw oldBase merge-tree to report false conflict, got:\n%s", rawOut)
	}

	// prepareActiveGate uses effectiveBase (t1), so it recognizes the candidate as clean.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	active, conflicts, _, err := l.prepareActiveGate(ctx, c, cancel)
	if err != nil {
		t.Fatalf("prepareActiveGate: %v", err)
	}
	if len(conflicts) > 0 || active == nil {
		t.Fatalf("prepareActiveGate reported false conflicts %v (active=%v)", conflicts, active)
	}
	l.unregisterActiveGate(active)

	// conflictFix also uses effectiveBase (t1) and mechanically advances onto t2 with 0 worker runs.
	var result LoopResult
	_, landed, err := l.conflictFix(context.Background(), c, LandOutcome{
		Result:        LandSquashConflict,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in shared.txt"},
	}, &result, &PassTiming{})
	if err != nil || !landed {
		t.Fatalf("conflictFix = (landed=%v, err=%v), want (true, nil)", landed, err)
	}
}

func TestMechanicalRebasePassBoundExhaustionReturnsToProducer(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, false)
	c.MechanicalRebaseCount = 2

	if _, _, err := l.conflictFix(context.Background(), c, LandOutcome{ConflictPaths: []string{"CONFLICT (content): Merge conflict in shared.txt"}}, &LoopResult{}, &PassTiming{}); err != nil {
		t.Fatal(err)
	}
	if len(stager.specs) != 0 || !conflictReturnRecorded(t, l, c.ItemID) {
		t.Fatalf("pass-bound exhaustion staged %d specs, want 0 and a recorded conflict return", len(stager.specs))
	}
}

func TestGraduationSquashConflictOnMovedTrunkIsRetryableStaleBase(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, true)
	c.ItemID = "item-graduate-design-shared"

	if _, _, err := l.conflictFix(context.Background(), c, LandOutcome{
		Result:        LandSquashConflict,
		ConflictPaths: []string{"CONFLICT (content): Merge conflict in shared.txt"},
	}, &LoopResult{}, &PassTiming{}); err != nil {
		t.Fatal(err)
	}
	if len(stager.specs) != 0 {
		t.Fatalf("stale graduation staged %d repair specs, want 0", len(stager.specs))
	}

	s, err := store.OpenRead(context.Background(), l.cfg.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var stale, conflict int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload, '$.item_id')=?`, "drain.stale-base", c.ItemID).Scan(&stale); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, RefusalKind, c.RunID).Scan(&conflict)
	}); err != nil {
		t.Fatal(err)
	}
	if stale != 1 || conflict != 0 {
		t.Fatalf("stale-base/conflict events = %d/%d, want 1/0", stale, conflict)
	}
}

func TestNonZeroConflictMarkersReturnToProducer(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, true)

	if _, _, err := l.conflictFix(context.Background(), c, LandOutcome{ConflictPaths: []string{"CONFLICT (content): Merge conflict in shared.txt"}}, &LoopResult{}, &PassTiming{}); err != nil {
		t.Fatal(err)
	}
	if len(stager.specs) != 0 || !conflictReturnRecorded(t, l, c.ItemID) {
		t.Fatalf("a real conflict staged %d specs, want 0 and a recorded conflict return", len(stager.specs))
	}
}

// A stale mirror-only report and a clean replay make both repair paths eligible.
// Only the candidate's runtime counts distinguish these cases.
func mirrorRepairLimitFixture(t *testing.T, root string) (string, LandOutcome) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "yolo-packs/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	tip := conflictTestCommit(t, root, "yolo-packs/tillr/pack.json", "{}\n", "add pack manifest")
	return tip, LandOutcome{Result: LandSquashConflict, ConflictPaths: []string{
		"CONFLICT (content): Merge conflict in yolo-packs/tillr/files/local/share/tillr/tillr-drain/shared.go",
	}}
}

func TestConflictFixIndependentRepairLimits(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		mirror, mechanical         int
		wantMirror, wantMechanical int
	}{
		{"mirror first", 0, 0, 1, 0},
		{"last mirror despite exhausted mechanical", 1, 2, 2, 2},
		{"exhausted mirror permits mechanical", 2, 0, 2, 1},
		{"over-limit mirror permits last mechanical", 3, 1, 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, steps, c, _, report := ordinaryCandidateFixture(t)
			tip, outcome := mirrorRepairLimitFixture(t, f.root)
			c.MirrorRepairCount, c.MechanicalRebaseCount = tc.mirror, tc.mechanical
			_, landed, err := l.conflictFix(context.Background(), c, outcome, &LoopResult{}, &PassTiming{})
			if err != nil || !landed || len(steps.gated) != 1 {
				t.Fatalf("conflictFix: landed=%v gates=%d err=%v, want one gate and landing\n%s", landed, len(steps.gated), err, report.String())
			}
			got := steps.gated[0]
			if got.BaseSHA != tip || got.MirrorRepairCount != tc.wantMirror || got.MechanicalRebaseCount != tc.wantMechanical {
				t.Fatalf("gated base/mirror/mechanical = %s/%d/%d, want %s/%d/%d", got.BaseSHA, got.MirrorRepairCount, got.MechanicalRebaseCount, tip, tc.wantMirror, tc.wantMechanical)
			}
		})
	}
}

func TestConflictFixExhaustedRepairsReturnThenRestartOnIdenticalEvidence(t *testing.T) {
	ctx := context.Background()
	f, l := designSeatFixture(t)
	l.cfg.Lanes = []string{"lane-1"}
	steps := &gateBaseRecordingSteps{}
	l.cfg.Steps = steps
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	var outcome LandOutcome
	var evidence string
	for i := range 2 {
		p := mustPlan(t, l)[0]
		d := p.decision
		if i == 1 && (d.Action != ActionDispatch || d.Reason != ReasonReturned || d.Returned == nil || d.Returned.Cause != RefusalConflict || d.Returned.Restart) {
			t.Fatalf("novel conflict should return to producer, got %+v", d)
		}
		if ok, _, err := l.applyPlan(ctx, p, base, l.cfg.Now()); err != nil || !ok {
			t.Fatalf("apply plan: ok=%v err=%v", ok, err)
		}
		wt := l.laneTarget(d.LaneID)
		runGit(t, wt, "reset", "--hard", base)
		head := conflictTestCommit(t, wt, "feature.txt", "worker change\n", "candidate")
		c := conflictTestFinishRun(t, f, l, d, base, head)
		c.MirrorRepairCount, c.MechanicalRebaseCount = 2+i, 2+i
		var tip string
		if i == 0 {
			tip, outcome = mirrorRepairLimitFixture(t, f.root)
		} else {
			tip = conflictTestCommit(t, f.root, "other.txt", "trunk change\n", "advance trunk again")
		}
		_, landed, err := l.conflictFix(ctx, c, outcome, &LoopResult{}, &PassTiming{})
		if err != nil || landed || len(steps.gated) != 0 {
			t.Fatalf("conflictFix: landed=%v gates=%d err=%v, want no repair or landing", landed, len(steps.gated), err)
		}
		if got := runGit(t, f.root, "rev-parse", pinRef(c.RunID)); got != head {
			t.Fatalf("pinned head = %s, want %s", got, head)
		}
		r := refusalOf(t, f, c.RunID)
		if r.Step != RefusalConflict || r.Restart != (i == 1) || r.Evidence == "" || r.Detail != outcome.ConflictPaths[0] {
			t.Fatalf("conflict %d: unexpected refusal %+v", i+1, r)
		}
		if i == 0 {
			evidence = r.Evidence
			if r.HeadSHA != head || r.BaseSHA != base || r.TrunkBefore != tip {
				t.Fatalf("missing producer return evidence: %+v", r)
			}
		} else if r.Evidence != evidence || runGit(t, wt, "rev-parse", "HEAD") != tip {
			t.Fatalf("identical conflict did not restart from %s: %+v", tip, r)
		}
		if err := l.markExamined(ctx, d); err != nil {
			t.Fatal(err)
		}
		base = tip
	}
}

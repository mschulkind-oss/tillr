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
	if result.ConflictFixes != 0 {
		t.Fatalf("ConflictFixes = %d, want 0", result.ConflictFixes)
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
	if result.ConflictFixes != 0 {
		t.Fatalf("ConflictFixes = %d, want 0", result.ConflictFixes)
	}
}

func TestMechanicalRebasePassBoundExhaustionFallsThroughToConflictFix(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, false)
	c.MechanicalRebaseCount = 2
	tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)

	spec := conflictFixStaged(t, l, c, stager)
	if spec.BaseSHA != tip || !spec.Continue {
		t.Fatalf("expected pass-bound exhaustion to fall through to conflictFix resume on %s, got %+v", tip, spec)
	}
}

func TestNonZeroConflictMarkersStillEnterConflictFix(t *testing.T) {
	l, c, _, stager := conflictBaseFixture(t, true)
	tip := runGit(t, l.cfg.Root, "rev-parse", TrunkRef)

	spec := conflictFixStaged(t, l, c, stager)
	if spec.BaseSHA != tip || !spec.Continue || spec.SessionID == "" {
		t.Fatalf("expected real conflict on warm footer session to resume on %s, got %+v", tip, spec)
	}
	if spec.Conflict == nil || len(spec.Conflict.Paths) == 0 || !spec.Conflict.ResetToTrunk {
		t.Fatalf("expected conflict brief paths and ResetToTrunk=true, got %+v", spec.Conflict)
	}
}

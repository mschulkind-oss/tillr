package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/basereplaymemo"
)

// memoEvidenceDir is `<git-common-dir>/tillr-gate/evidence` for the test repository.
func memoEvidenceDir(t *testing.T, root string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		t.Fatalf("git-common-dir: %v", err)
	}
	return filepath.Join(strings.TrimSpace(string(out)), "tillr-gate", "evidence")
}

func writeMemoEvidence(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBaseReplayMemoContradictedRedDropsWithoutRerun(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = root

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true, Red: []string{"unit"}}}
	if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"unit"}); err != nil {
		t.Fatalf("seed red: %v", err)
	}
	ev := memoEvidenceDir(t, root)
	writeMemoEvidence(t, filepath.Join(ev, "by-commit", sha+".json"),
		`{"checks":{"unit":{"fingerprint":"fp1","result":"fail"}}}`)
	writeMemoEvidence(t, filepath.Join(ev, "by-key", "fp1.pass.json"), `{}`)
	writeMemoEvidence(t, filepath.Join(ev, "by-key", "fp1.fail.json"), `{}`)

	out, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r2"}, sha, []string{"unit"})
	if err != nil {
		t.Fatalf("reconciled replay: %v", err)
	}
	if got := step.calls.Load(); got != 1 {
		t.Fatalf("contradicted red re-ran the check: calls = %d, want 1", got)
	}
	if !out.Known || len(out.Red) != 0 {
		t.Fatalf("contradicted red = %+v, want Known green", out)
	}
}

func TestBaseReplayMemoCleanPassSupersedesRed(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = root

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true, Red: []string{"unit"}}}
	if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"unit"}); err != nil {
		t.Fatalf("seed red: %v", err)
	}
	writeMemoEvidence(t, filepath.Join(memoEvidenceDir(t, root), "by-commit", sha+".json"),
		`{"checks":{"unit":{"fingerprint":"fp2","result":"pass"}}}`)

	out, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r2"}, sha, []string{"unit"})
	if err != nil {
		t.Fatalf("superseded replay: %v", err)
	}
	if step.calls.Load() != 1 || !out.Known || len(out.Red) != 0 {
		t.Fatalf("clean pass did not supersede red: calls=%d out=%+v", step.calls.Load(), out)
	}
}

func TestBaseReplayMemoNewerForgetTombstoneForcesRerun(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = root

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true}}
	if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"unit"}); err != nil {
		t.Fatalf("seed green: %v", err)
	}
	writeMemoEvidence(t, filepath.Join(memoEvidenceDir(t, root), "by-commit", sha+".json"),
		`{"checks":{"unit":{"fingerprint":"fp3","result":"pass"}}}`)
	writeMemoEvidence(t, filepath.Join(memoEvidenceDir(t, root), "by-key", "fp3.forget.json"),
		`{"fingerprint":"fp3","time":"2099-01-01T00:00:00Z"}`)

	if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r2"}, sha, []string{"unit"}); err != nil {
		t.Fatalf("forgotten replay: %v", err)
	}
	if got := step.calls.Load(); got != 2 {
		t.Fatalf("newer tombstone did not force a re-run: calls = %d, want 2", got)
	}
}

func TestBaseReplayLeaseTakesOverDeadPIDAndReapsIt(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, storePath := newTestReplayLoop(t)
	loop.cfg.Root = root

	digest := basereplaymemo.RegistryDigest(ctx, root, sha)
	deadKey := basereplaymemo.Key{BaseSHA: sha, CheckID: "unit", Digest: digest}
	const deadPID = 999999999
	acquired, err := basereplaymemo.Acquire(ctx, storePath, deadKey, deadPID, "old", "old-run", time.Now().Add(-2*time.Hour), time.Hour)
	if err != nil || !acquired {
		t.Fatalf("seed stale lease = (%v, %v), want acquired", acquired, err)
	}

	step := &singleFlightReplayStep{outcome: ReplayOutcome{Rev: sha, Known: true}}
	if _, err := loop.runReplay(ctx, step, Candidate{ItemID: "i", RunID: "r"}, sha, []string{"unit"}); err != nil {
		t.Fatalf("replay past stale lease: %v", err)
	}
	if got := step.calls.Load(); got != 1 {
		t.Fatalf("stale lease blocked the replay: calls = %d, want 1", got)
	}

	// A dead owner's lease is reaped by reconcileOrphanedBaseReplays' cleanup.
	if _, err := basereplaymemo.Acquire(ctx, storePath, deadKey, deadPID, "old", "old-run", time.Now(), time.Hour); err != nil {
		t.Fatalf("reseed dead lease: %v", err)
	}
	reaped, err := basereplaymemo.ReapDeadLeases(ctx, storePath)
	if err != nil || reaped != 1 {
		t.Fatalf("ReapDeadLeases = (%d, %v), want 1 reaped", reaped, err)
	}
}

func TestBaseReplayConcurrentPerCheckDedupe(t *testing.T) {
	ctx := context.Background()
	root, sha := memoRepo(t)
	loop, _ := newTestReplayLoop(t)
	loop.cfg.Root = root

	// [A] and [A, B] overlap: A's replay must run once and be shared, B runs once.
	step := &singleFlightReplayStep{
		started: make(chan string, 8),
		release: make(chan struct{}),
		outcome: ReplayOutcome{Rev: sha, Known: true},
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = loop.runReplay(ctx, step, Candidate{ItemID: "i1", RunID: "r1"}, sha, []string{"unit"})
	}()
	<-step.started
	go func() {
		defer wg.Done()
		_, _ = loop.runReplay(ctx, step, Candidate{ItemID: "i2", RunID: "r2"}, sha, []string{"unit", "other"})
	}()
	close(step.release)
	wg.Wait()
	if got := step.calls.Load(); got != 2 {
		t.Fatalf("overlapping subsets replayed a check twice: calls = %d, want 2 (unit once, other once)", got)
	}
}

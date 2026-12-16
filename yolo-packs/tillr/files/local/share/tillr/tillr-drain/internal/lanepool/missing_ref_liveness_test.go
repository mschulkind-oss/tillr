package lanepool

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

// missingRefLivenessFixture is a trunk repo with a lane worktree on tillr/test/lane-1,
// one commit past the initial base. The lane worktree is clean and holds head.
func missingRefLivenessFixture(t *testing.T) (root, laneRoot, storePath, base, head string) {
	t.Helper()
	root, laneRoot, storePath = initGuardRepo(t)
	base = runGitTest(t, root, "rev-parse", "main")
	wt := filepath.Join(laneRoot, "lane-1", "worktree")
	writeTestFile(t, filepath.Join(wt, "work.txt"), "work\n")
	runGitTest(t, wt, "add", "work.txt")
	runGitTest(t, wt, "commit", "-qm", "work")
	head = runGitTest(t, wt, "rev-parse", "HEAD")
	return root, laneRoot, storePath, base, head
}

// separateCheckout clones root into its own repository so the checkout shares no
// common git directory with the trunk host, and returns its path.
func separateCheckout(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	runGitTest(t, filepath.Dir(dir), "clone", "-q", root, dir)
	runGitTest(t, dir, "config", "user.name", "Test")
	runGitTest(t, dir, "config", "user.email", "test@example.com")
	return dir
}

func commitInCheckout(t *testing.T, dir, name string) string {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, name), name+"\n")
	runGitTest(t, dir, "add", name)
	runGitTest(t, dir, "commit", "-qm", name)
	return runGitTest(t, dir, "rev-parse", "HEAD")
}

func TestMissingRefLivenessForkCheckoutOnMainWithUnlandedCommitStaysLive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath, base, _ := missingRefLivenessFixture(t)
	fork := separateCheckout(t, root, "fork")
	head := commitInCheckout(t, fork, "unlanded.txt")
	h := guardHost(root, laneRoot, storePath)

	live, err := h.missingPreservedWorkIsLive(ctx, "lane-1", "run-1", fork, base, preserved.PreservedWork{})
	if err != nil || !live {
		t.Fatalf("missingPreservedWorkIsLive(fork on main, head %s) = %v/%v, want live", head, live, err)
	}
}

func TestMissingRefLivenessForeignBranchFallsBackToRecordedBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath, base, _ := missingRefLivenessFixture(t)
	h := guardHost(root, laneRoot, storePath)

	foreign := separateCheckout(t, root, "foreign")
	runGitTest(t, foreign, "checkout", "-q", "-b", "foreign")
	head := commitInCheckout(t, foreign, "unlanded.txt")
	live, err := h.missingPreservedWorkIsLive(ctx, "lane-1", "run-1", foreign, base, preserved.PreservedWork{})
	if err != nil || !live {
		t.Fatalf("foreign branch with unlanded head %s = %v/%v, want live without error", head, live, err)
	}

	runGitTest(t, foreign, "checkout", "-q", "-B", "foreign", base)
	runGitTest(t, foreign, "merge", "-q", "--ff-only", head)
	live, err = h.missingPreservedWorkIsLive(ctx, "lane-1", "run-1", foreign, head, preserved.PreservedWork{})
	if err != nil || live {
		t.Fatalf("foreign branch with head contained in recorded base = %v/%v, want disposable without error", live, err)
	}
	live, err = h.missingPreservedWorkIsLive(ctx, "lane-1", "run-1", foreign, "", preserved.PreservedWork{})
	if err != nil || !live {
		t.Fatalf("foreign branch without a recorded base = %v/%v, want conservative live", live, err)
	}
}

func TestMissingRefLivenessCandidateLifecycleDecidesLiveness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		kinds []string
		live  bool
	}{
		{"live candidate then lane-released stays live", []string{runhistory.CandidateReadyKind, runhistory.LaneReleasedKind}, true},
		{"discarded candidate reopened by regate stays live", []string{"drain.candidate-discarded", storelog.CandidateRegateKind}, true},
		{"discarded candidate stays disposable", []string{"drain.candidate-discarded"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, laneRoot, storePath, _, head := missingRefLivenessFixture(t)
			runGitTest(t, root, "merge", "-q", "--ff-only", head)
			const runID = "run-1"
			appendRunEvents(t, storePath, runID, tc.kinds...)
			h := guardHost(root, laneRoot, storePath)
			live, err := h.missingPreservedWorkIsLive(ctx, "lane-1", runID, filepath.Join(laneRoot, "lane-1", "worktree"), "", preserved.PreservedWork{})
			if err != nil || live != tc.live {
				t.Fatalf("missingPreservedWorkIsLive = %v/%v, want %v", live, err, tc.live)
			}
		})
	}
}

// appendRunEvents inserts run-scoped events in order. The raw insert lets the test
// record lifecycle kinds the storelog registry does not accept as judgments.
func appendRunEvents(t *testing.T, storePath, runID string, kinds ...string) {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, kind := range kinds {
			if _, err := tx.Exec(`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES (?, 'run', ?, '{}', 1)`, kind, runID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append %v: %v", kinds, err)
	}
}

func TestMissingRefLivenessIgnoresCaretIndexRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root, laneRoot, storePath, _, head := missingRefLivenessFixture(t)
	runGitTest(t, root, "merge", "-q", "--ff-only", head)
	h := guardHost(root, laneRoot, storePath)
	wt := filepath.Join(laneRoot, "lane-1", "worktree")

	old := preserved.PreservedWork{IndexRef: "refs/tillr/preserved/run-1^2"}
	live, err := h.missingPreservedWorkIsLive(ctx, "lane-1", "run-1", wt, "", old)
	if err != nil || live {
		t.Fatalf("caret IndexRef with head contained in trunk = %v/%v, want disposable without error", live, err)
	}
}

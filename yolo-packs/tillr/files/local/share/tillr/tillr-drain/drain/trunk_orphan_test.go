package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// recordTrunkRewriteRow inserts a trunk_rewrites row as an absorbed rewrite would.
func recordTrunkRewriteRow(t *testing.T, f refusalLoopFixture, old, now string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO trunk_rewrites(old_sha,new_sha,recorded_at,evidence) VALUES(?,?,?,?)`, old, now, "2026-12-16T05:24:12Z", "test")
		return err
	})
}

// replacedTrunkAfter makes a commit on the candidate's base that is not on trunk: the tip a
// rewrite replaced. The candidate's fork point with trunk lies on it.
func replacedTrunkAfter(t *testing.T, f refusalLoopFixture, base string) string {
	t.Helper()
	tree := strings.TrimSpace(runGit(t, f.root, "rev-parse", base+"^{tree}"))
	return strings.TrimSpace(runGit(t, f.root, "commit-tree", tree, "-p", base, "-m", "replaced trunk"))
}

// A held candidate a recorded rewrite orphaned names its item, run, recorded candidate and
// pin ref, with a restore path that keeps the pinned commit and does not supersede it.
func TestTrunkOrphanedCandidateNamesPinAndRestorePath(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	recordTrunkRewriteRow(t, f, replacedTrunkAfter(t, f, c.BaseSHA), trunk)
	detail := l.headMismatchDetail(context.Background(), c, "0000000000000000000000000000000000000000")
	for _, want := range []string{"orphaned", c.ItemID, c.RunID, c.HeadSHA, pinRef(c.RunID), "git -C", "switch --detach", "clear-fault", "supersedes"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q does not name %q", detail, want)
		}
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", pinRef(c.RunID))); got != c.HeadSHA {
		t.Fatalf("pin = %s, want candidate %s", got, c.HeadSHA)
	}
}

// Without a recorded trunk rewrite a mismatched candidate is not reported as orphaned.
func TestCandidateWithoutTrunkRewriteIsNotReportedOrphaned(t *testing.T) {
	_, l, c := heldCandidateFixture(t)
	detail := l.headMismatchDetail(context.Background(), c, "0000000000000000000000000000000000000000")
	if strings.Contains(detail, "orphaned") || strings.Contains(detail, "switch --detach") {
		t.Fatalf("detail %q reports an orphan with no recorded rewrite", detail)
	}
}

// A run pin left at a diverged commit moves to the recorded candidate, and the diverged
// commit stays reachable from <pin>-displaced rather than being dropped.
func TestOrphanPinMovesToCandidateAndKeepsDisplacedHead(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	recordTrunkRewriteRow(t, f, replacedTrunkAfter(t, f, c.BaseSHA), trunk)
	earlier := replacedTrunkAfter(t, f, c.BaseSHA)
	pin := pinRef(c.RunID)
	runGit(t, f.root, "update-ref", pin, earlier)
	_ = l.headMismatchDetail(context.Background(), c, "0000000000000000000000000000000000000000")
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", pin)); got != c.HeadSHA {
		t.Fatalf("pin = %s, want candidate %s", got, c.HeadSHA)
	}
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", pin+"-displaced")); got != earlier {
		t.Fatalf("displaced pin = %s, want earlier head %s", got, earlier)
	}
}

// Trunk observation that records a rewrite re-pins a held orphaned candidate whose pin is
// missing, whatever the reason it is held under.
func TestRewriteObservationPinsHeldOrphanedCandidate(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	if err := l.holdItemFault(context.Background(), c, ReasonLandHarnessError, "held"); err != nil {
		t.Fatal(err)
	}
	runGit(t, f.root, "update-ref", "-d", pinRef(c.RunID))
	trunk := strings.TrimSpace(runGit(t, f.root, "rev-parse", TrunkRef))
	recordTrunkRewriteRow(t, f, replacedTrunkAfter(t, f, c.BaseSHA), trunk)
	l.pinOrphanedHeldCandidates(context.Background(), trunk)
	if got := strings.TrimSpace(runGit(t, f.root, "rev-parse", "--verify", pinRef(c.RunID))); got != c.HeadSHA {
		t.Fatalf("pin = %s, want held candidate %s", got, c.HeadSHA)
	}
}

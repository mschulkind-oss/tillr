package drain

import (
	"context"
	"errors"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
)

// stubCompactionScout is a read-only ScoutRunner double for drain-level compaction tests.
type stubCompactionScout struct {
	body  string
	err   error
	calls int
}

func (s *stubCompactionScout) RunScout(_ context.Context, _ contextdag.ScoutRequest) (string, error) {
	s.calls++
	return s.body, s.err
}

func TestScoutReportBodyUnwrapsRunReportAndStripsFooter(t *testing.T) {
	raw := "# run report\n\nheader\n---\nthe digest\nRESULT: ok\n"
	if got := scoutReportBody(raw); got != "the digest" {
		t.Fatalf("scoutReportBody = %q, want the digest body", got)
	}
	if got := scoutReportBody("   \n"); got != "" {
		t.Fatalf("empty report = %q, want empty", got)
	}
}

func TestDrainCompactionRequestsSkipsWhenScoutUnmapped(t *testing.T) {
	root := t.TempDir()
	l := &Loop{cfg: LoopConfig{Root: root, LaneRoot: t.TempDir(), Policy: &Policy{Seats: map[string]string{}}}}
	scout := &stubCompactionScout{body: "x"}
	l.cfg.CompactionScout = scout
	l.drainCompactionRequests(context.Background())
	if scout.calls != 0 {
		t.Fatalf("scout calls = %d, want skip when scout seat is unmapped", scout.calls)
	}
}

func TestDrainCompactionRequestsDrainsQueueWithStubbedScout(t *testing.T) {
	root := t.TempDir()
	store := contextdag.NewStore(root)
	params := map[string]string{"topic": "ops"}
	if _, err := store.EnqueueCompaction(contextdag.CompactionRequest{NodeID: "topic-overview", Params: params, ParamsHash: "h", HeadSHA: "deadbeef", Question: "What changed in ops?", MaxBytes: 4096}); err != nil {
		t.Fatal(err)
	}
	scout := &stubCompactionScout{err: errors.New("scout down")}
	l := &Loop{cfg: LoopConfig{Root: root, LaneRoot: t.TempDir(), Policy: &Policy{Seats: map[string]string{"scout": "fixture"}}, CompactionScout: scout}}
	l.drainCompactionRequests(context.Background())
	if scout.calls == 0 {
		t.Fatal("stubbed scout was not invoked for a queued request")
	}
	if pending, _ := store.PendingCompactions(); len(pending) != 0 {
		t.Fatalf("pending = %+v, want the attempted request removed", pending)
	}
}

func TestCompactionStepIsSingleFlight(t *testing.T) {
	l := &Loop{}
	l.actors.CompactionActive.Store(true)
	l.startCompactionStep(context.Background())
	if !l.actors.CompactionActive.Load() {
		t.Fatal("startCompactionStep cleared an in-flight guard")
	}
}

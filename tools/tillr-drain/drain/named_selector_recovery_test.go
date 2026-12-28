package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	recoverySuite = "go-test-tillr-drain"
	recoveryFirst = "go-test:tools/tillr-drain:example.test/tillr-drain:TestFirst"
	recoveryLast  = "go-test:tools/tillr-drain:example.test/tillr-drain:TestLast"
)

type namedRecoverySteps struct {
	*trunkBranchTestSteps
	judge func(context.Context, string, string) (HeavyCheck, error)
	full  func(string) ([]HeavyCheck, error)
}

func (s *namedRecoverySteps) JudgeRequired(ctx context.Context, work, id, _ string) (HeavyCheck, error) {
	return s.judge(ctx, work, id)
}

func (s *namedRecoverySteps) JudgeHeavy(_ context.Context, _, only string) ([]HeavyCheck, error) {
	return s.full(only)
}

func TestLoopNamedSelectorRecoveryKeepsLandingAndClosesOnTheLastPass(t *testing.T) {
	f, l := passFixture(t, "item-ordinary")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	l.cfg.Report = writerFunc(func(p []byte) (int, error) { t.Log(string(p)); return len(p), nil })
	l.cfg.ExitWhenDrained = false
	l.cfg.NoNotify = true
	l.cfg.StorePollInterval = 25 * time.Millisecond
	l.gatePolicy.LandingStrategy = "after-merge"
	l.gatePolicy.LaneBase = "tip"
	l.gatePolicy.HeavyCadence.DecoupleTrunk = true
	l.gatePolicy.HeavyCadence.IntervalMinutes = 60
	var laterCadence atomic.Bool
	clock := time.Now().UTC()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?, 'drain.heavy-fault', 'commit', 'old-tip', '{"tip_sha":"old-tip","detail":"seeded old fault"}')`, clock.Add(-48*time.Hour).UnixMilli())
		return err
	})
	l.cfg.Now = func() time.Time {
		if laterCadence.Load() {
			return clock.Add(2 * time.Hour)
		}
		return clock
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths = '["change.txt"]' WHERE item_id = 'item-ordinary'`)
		return err
	})

	writeActiveHeavyCheckDecl(t, f.root, recoverySuite, []string{"first.txt", "last.txt", "regression.txt"})
	module := filepath.Join(f.root, "tools", "tillr-drain")
	if err := os.MkdirAll(module, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(module, "go.mod"), "module example.test/tillr-drain\n\ngo 1.26\n")
	writeForkFile(t, filepath.Join(module, "recovery_test.go"), `package recovery
import "testing"
func TestFirst(t *testing.T) {}
func TestLast(t *testing.T) {}
`)
	runGit(t, f.root, "add", "tools/gate/checks", "tools/tillr-drain")
	runGit(t, f.root, "commit", "-qm", "declare required suite")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	l.recordWatermarkProofAndDerive(ctx, base, []string{recoverySuite})
	red := commitHeavyReproofPath(t, f.root, "first.txt", "red\n")
	dir, err := heavyDirectory(ctx, f.root)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := l.acquireHeavySettlementLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checks := []HeavyCheck{
		{CheckID: recoveryFirst, ParentCheckID: recoverySuite, Result: "fail", Reads: []string{"first.txt"}},
		{CheckID: recoveryLast, ParentCheckID: recoverySuite, Result: "fail", Reads: []string{"last.txt"}},
	}
	err = (HeavyRunner{Root: f.root, Lock: hold}).RecordCheckWatermarks(ctx, red, append([]HeavyCheck{{CheckID: recoverySuite, Result: "fail"}}, checks...))
	hold.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := heavyrun.PublishHeavy(dir, HeavyRun{TipSHA: red, Result: "red", Checks: checks}); err != nil {
		t.Fatal(err)
	}
	heavycadence.RecordRun(ctx, f.root, red, "red", clock)
	firstTip := commitHeavyReproofPath(t, f.root, "first.txt", "fixed\n")
	runGit(t, laneWorktree(f, "lane-1"), "reset", "--hard", firstTip)

	type request struct{ selector, commit string }
	requests := make(chan request, 12)
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	releaseLast := make(chan struct{})
	landed := make(chan string, 1)
	var firstCalls, fullCalls atomic.Int32
	process := &ProcessSteps{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath}
	l.cfg.Steps = &namedRecoverySteps{
		trunkBranchTestSteps: &trunkBranchTestSteps{t: t, root: f.root, store: f.storePath, laneRoot: f.laneRoot, trunkBranch: TrunkRef,
			onLanded: func(_ Candidate, sha string) { landed <- sha }},
		judge: func(ctx context.Context, work, id string) (HeavyCheck, error) {
			commit, err := heavy.GitOutput(ctx, work, "rev-parse", "HEAD")
			if err != nil {
				return HeavyCheck{}, err
			}
			requests <- request{id, commit}
			var release <-chan struct{}
			switch id {
			case recoveryFirst:
				if firstCalls.Add(1) == 1 {
					close(firstStarted)
				}
				release = releaseFirst
			case recoveryLast:
				release = releaseLast
			default:
				return HeavyCheck{}, fmt.Errorf("unexpected exact request: %s", id)
			}
			select {
			case <-release:
				return process.JudgeRequired(ctx, work, id, "")
			case <-ctx.Done():
				return HeavyCheck{}, ctx.Err()
			}
		},
		full: func(only string) ([]HeavyCheck, error) {
			fullCalls.Add(1)
			return []HeavyCheck{{CheckID: recoverySuite, Result: "fail"}}, nil
		},
	}
	// Don't start the ordinary build until the first selector is already in
	// flight. The actual loop must settle the landing before it finishes.
	l.cfg.Stage = &recoveryStager{Stager: l.cfg.Stage, ready: firstStarted}
	done := make(chan error, 1)
	go func() { _, err := l.Run(ctx); done <- err }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Loop.Run: %v", err)
			}
		case <-time.After(hangGuard):
			t.Error("loop did not stop after cancellation")
		}
	})
	wantRequest := func(id, commit string) {
		t.Helper()
		select {
		case got := <-requests:
			if got != (request{id, commit}) {
				t.Fatalf("child request = %+v, want %s on %s", got, id, commit)
			}
		case <-ctx.Done():
			t.Fatalf("missing exact request %s", id)
		}
	}
	wantRequest(recoveryFirst, firstTip)
	select {
	case <-landed:
	case unexpected := <-requests:
		t.Fatalf("unexpected selector before ordinary landing: %+v", unexpected)
	case <-ctx.Done():
		t.Fatal("ordinary lane did not land while exact proof was blocked")
	}
	waitFor := func(what string, predicate func() bool) {
		t.Helper()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for !predicate() {
			select {
			case <-tick.C:
			case <-ctx.Done():
				t.Fatalf("waiting for %s", what)
			}
		}
	}
	waitFor("ordinary lane settlement", func() bool { return itemStateOf(t, f.storePath, "item-ordinary") == StateLanded })
	close(releaseFirst)
	waitFor("first pass on its original tree", func() bool {
		wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
		return err == nil && wm.Checks[recoveryFirst].GreenCommit == firstTip
	})
	lastTip := commitHeavyReproofPath(t, f.root, "last.txt", "fixed\n")
	wantRequest(recoveryLast, lastTip)
	if green, _ := heavy.Green(ctx, f.root); green != base || fullCalls.Load() != 0 {
		t.Fatalf("before the last pass: green=%s, full calls=%d", green, fullCalls.Load())
	}
	close(releaseLast)
	waitFor("ordinary green", func() bool { green, _ := heavy.Green(ctx, f.root); return green == lastTip })
	wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
	if err != nil || wm.Checks[recoverySuite].Status != "green" || wm.Checks[recoverySuite].GreenCommit != lastTip || fullCalls.Load() != 0 || firstCalls.Load() != 1 {
		t.Fatalf("at closure: parent=%+v, full calls=%d, first calls=%d, err=%v", wm.Checks[recoverySuite], fullCalls.Load(), firstCalls.Load(), err)
	}
	status, err := heavy.ReadStatusForBranch(ctx, f.root, f.storePath, TrunkRef)
	if err != nil || status.Result != "green" {
		t.Fatalf("green status = %+v, %v", status, err)
	}
	var cleared int
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.heavy-fault-cleared'`).Scan(&cleared)
	})
	if cleared != 1 {
		t.Fatalf("heavy fault clear events = %d, want one after named-selector closure", cleared)
	}
	regression := commitHeavyReproofPath(t, f.root, "regression.txt", "bad\n")
	laterCadence.Store(true)
	waitFor("ordinary periodic regression", func() bool {
		run := readHeavyReproofReceipt(t, dir)
		return run.TipSHA == regression && run.Result == "red"
	})
	waitFor("red parent watermark", func() bool {
		wm, err := heavy.ReadCheckWatermarks(ctx, f.root, dir, "", nil)
		return err == nil && wm.Checks[recoverySuite].Status == "red"
	})
	if fullCalls.Load() != 1 {
		t.Fatalf("periodic suite calls = %d, want one", fullCalls.Load())
	}
}

type recoveryStager struct {
	Stager
	ready <-chan struct{}
}

func (s *recoveryStager) Stage(ctx context.Context, spec StageSpec) error {
	select {
	case <-s.ready:
		return s.Stager.Stage(ctx, spec)
	case <-ctx.Done():
		return ctx.Err()
	}
}

package drain

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type heavyTestSteps struct {
	Steps
	judge func(context.Context, string, string) ([]HeavyCheck, error)
}

func (s heavyTestSteps) JudgeHeavy(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
	return s.judge(ctx, dir, only)
}

func (s heavyTestSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if s.Steps == nil {
		return GateOutcome{Outcome: GatePassed}, nil
	}
	return s.Steps.Gate(ctx, c)
}

func (s heavyTestSteps) Land(ctx context.Context, c Candidate) (LandOutcome, error) {
	if s.Steps == nil {
		return LandOutcome{Result: LandLanded}, nil
	}
	return s.Steps.Land(ctx, c)
}
func TestHeavyLandingTriggersDoNotReadOrWriteRollingWatermark(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "one")
	s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO rolling_state (id,watermark_sha,landings_since) VALUES(1,'not-a-commit',99)`); err != nil {
			return err
		}
		return recordFixtureLanding(tx, "item-one", "run-one", tip, 0)
	}); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard}}
	if err := l.maybeRolling(context.Background(), tip, false, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	<-entered
	for _, value := range []string{"two", "three", "four"} {
		tip = heavyCommit(t, root, value)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			return recordFixtureLanding(tx, "item-"+value, "run-"+value, tip, 0)
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.bumpLandings(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	l.heavyState.WG.Wait()
	if calls.Load() != 2 {
		t.Fatalf("runs=%d", calls.Load())
	}
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != tip {
		t.Fatalf("green=%s", got)
	}
	var watermark string
	var count int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT watermark_sha,landings_since FROM rolling_state WHERE id=1`).Scan(&watermark, &count)
	}); err != nil {
		t.Fatal(err)
	}
	if watermark != "not-a-commit" || count != 99 {
		t.Fatalf("retired row changed: %s %d", watermark, count)
	}
}
func TestHeavyLoopSelfHealsDeadSupervisorCleanupMarker(t *testing.T) {
	ctx := context.Background()
	newLoop := func(t *testing.T) (*Loop, string, string) {
		t.Helper()
		root, tip := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, tip)
		storePath := filepath.Join(scratchUnderDurable(t), "store.db")
		s, err := store.InitFixture(ctx, storePath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		l := &Loop{
			gatePolicy: GatePolicy{LandingStrategy: "after-merge"},
			cfg: LoopConfig{
				Root: root, Store: storePath, LaneRoot: scratchUnderDurable(t),
				Steps: heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
					return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
				}},
				Now: time.Now, Report: io.Discard,
			},
		}
		return l, root, tip
	}

	t.Run("dead-supervisor", func(t *testing.T) {
		l, root, tip := newLoop(t)
		abandoned := filepath.Join(scratchUnderDurable(t), "abandoned-worktree")
		heavyGit(t, root, "worktree", "add", "--detach", abandoned, tip)
		cmd := exec.Command("sh", "-c", "exit 0")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		startTicks, err := heavyrun.HeavyProcessStartTicks(cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
		guard := filepath.Join(root, ".git", "tillr-gate", heavyrun.HeavyCleanupGuard)
		if err := os.MkdirAll(filepath.Dir(guard), 0o755); err != nil {
			t.Fatal(err)
		}
		marker := heavyrun.HeavyCleanupMarker{PID: cmd.Process.Pid, StartTicks: startTicks, Checkout: abandoned}
		if err := os.WriteFile(guard, []byte(marker.Format()), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()
		if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
			t.Fatalf("dead supervisor checkout remained: %v", err)
		}
		if _, err := os.Stat(guard); !os.IsNotExist(err) {
			t.Fatalf("dead supervisor marker remained: %v", err)
		}
		s, err := store.OpenRead(ctx, l.cfg.Store)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var audits int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='drain.heavy-cleanup-recovered' AND json_extract(payload,'$.supervisor_pid')=?`, cmd.Process.Pid).Scan(&audits)
		}); err != nil {
			t.Fatal(err)
		}
		if audits != 1 {
			t.Fatalf("cleanup audit events=%d, want 1", audits)
		}
	})

	t.Run("live-supervisor", func(t *testing.T) {
		l, root, tip := newLoop(t)
		retained := filepath.Join(scratchUnderDurable(t), "live-worktree")
		heavyGit(t, root, "worktree", "add", "--detach", retained, tip)
		pid, startTicks, err := heavyrun.HeavySupervisorIdentity()
		if err != nil {
			t.Fatal(err)
		}
		guard := filepath.Join(root, ".git", "tillr-gate", heavyrun.HeavyCleanupGuard)
		if err := os.MkdirAll(filepath.Dir(guard), 0o755); err != nil {
			t.Fatal(err)
		}
		marker := heavyrun.HeavyCleanupMarker{PID: pid, StartTicks: startTicks, Checkout: retained}
		if err := os.WriteFile(guard, []byte(marker.Format()), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := l.startHeavy(ctx, tip); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()
		if _, err := os.Stat(retained); err != nil {
			t.Fatalf("live supervisor checkout touched: %v", err)
		}
		if _, err := os.Stat(guard); err != nil {
			t.Fatalf("live supervisor marker touched: %v", err)
		}
	})
}

func TestHeavyRedProofRecordsTipFailureWithoutFixerOrBisection(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	red := heavyCommit(t, root, "bad")
	tip := heavyCommit(t, root, "worse")
	s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, sha := range []string{red, tip} {
			err := recordFixtureLanding(tx, "fixture", "fixture-run", sha, 0)
			if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	steps := heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		value, err := os.ReadFile(filepath.Join(dir, "value"))
		result := "pass"
		detail := ""
		if string(value) != "good" {
			result = "fail"
			detail = "unit_test.go:1: value mismatch"
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Detail: detail, Reads: []string{"value"}}}, err
	}}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard}}
	if err := l.startHeavy(context.Background(), tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	// Restart retries the red tip, but the landing's fixer remains deduplicated.
	l.heavyState.Attempted = ""
	if err := l.startHeavy(context.Background(), tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	var count int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("red proof filed %d fixer items, want none", count)
	}
	status, err := ReadHeavyStatus(context.Background(), root, s.Path())
	if err != nil || status.LandingsSince != 2 || status.Result != "red" || len(status.FailingChecks) != 1 || status.FailingChecks[0].CheckID != "unit" {
		t.Fatalf("status=%+v %v", status, err)
	}
}

// The remote receives a commit only through a green proof: a red run pushes nothing, and a
// green run pushes the commit it proved.
func TestHeavyGreenAdvancePushesTheProvedCommitOnly(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	remote := filepath.Join(scratchUnderDurable(t), "remote.git")
	heavyGit(t, root, "init", "--bare", remote)
	heavyGit(t, root, "remote", "add", "origin", remote)
	heavyGit(t, root, "push", "-u", "origin", TrunkRef)
	s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	result := "fail"
	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: result, Reads: []string{"unit-input.txt"}}}, nil
	}}
	log := &strings.Builder{}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: log}}
	l.cfg.PostLanding.Push.What = settings.PushAfterPostGate
	remoteTip := func() string { return heavyGit(t, root, "--git-dir="+remote, "rev-parse", "refs/heads/"+TrunkRef) }
	redTip := heavyCommit(t, root, "red")
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-red", "run-red", redTip, 0)
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.bumpLandings(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	waitAction(t, &l.pushAction)
	if remoteTip() != base {
		t.Fatalf("a red run pushed %s", remoteTip())
	}
	result = "pass"
	greenTip := heavyCommit(t, root, "green")
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-green", "run-green", greenTip, 0)
	}); err != nil {
		t.Fatal(err)
	}
	// The later landing changes value, not the red check's inputs. It owes no
	// re-proof until a focused watermark clears the red check.
	if err := l.bumpLandings(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	waitAction(t, &l.pushAction)
	if got := remoteTip(); got != base {
		t.Fatalf("an unproved landing pushed %s", got)
	}
	ctx := context.Background()
	lock, busy, err := acquireLoopLock(ctx, root)
	if err != nil || busy {
		t.Fatalf("acquire loop lock: busy=%v err=%v", busy, err)
	}
	runner := HeavyRunner{Root: root, Store: s.Path(), Lock: lock}
	err = runner.RecordCheckWatermarks(ctx, greenTip, []HeavyCheck{{CheckID: "unit", Result: "pass"}})
	lock.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got := remoteTip(); got != base {
		t.Fatalf("a focused proof pushed %s before the full gate", got)
	}
	if err := l.bumpLandings(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	waitAction(t, &l.pushAction)
	if got := remoteTip(); got != greenTip || got == redTip {
		t.Fatalf("remote = %s, want proved %s", got, greenTip)
	}
}

func TestHandMadeTrunkCommitStillProvesGreen(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	remote := filepath.Join(scratchUnderDurable(t), "remote.git")
	heavyGit(t, root, "init", "--bare", remote)
	heavyGit(t, root, "remote", "add", "origin", remote)
	heavyGit(t, root, "push", "-u", "origin", TrunkRef)
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		return []HeavyCheck{{CheckID: "unit", Result: "pass"}}, nil
	}}
	log := &strings.Builder{}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: log},
	}
	l.cfg.PostLanding.Push.What = settings.PushAfterPostGate
	remoteTip := func() string { return heavyGit(t, root, "--git-dir="+remote, "rev-parse", "refs/heads/"+TrunkRef) }
	unrecordedEvents := func() []string {
		t.Helper()
		var commits []string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT object_type, coalesce(object_id, ''), coalesce(json_extract(payload, '$.commit'), '')
FROM events WHERE kind = ? ORDER BY seq ASC`, alarms.UnrecordedTrunkCommitKind)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var objType, objID, commit string
				if err := rows.Scan(&objType, &objID, &commit); err != nil {
					return err
				}
				if objType != "trunk" || objID != "trunk" {
					t.Fatalf("event object = (%q, %q), want (trunk, trunk)", objType, objID)
				}
				commits = append(commits, commit)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return commits
	}
	assertNoAlarms := func() {
		t.Helper()
		var active []alarms.Alarm
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			active, err = alarms.Read(r, time.Now(), nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(active) != 0 {
			t.Fatalf("active alarms = %+v, want none", active)
		}
	}

	// Owner commits one file on trunk by hand, then an item lands on top.
	hand := heavyCommit(t, root, "hand-made")
	landed := heavyCommit(t, root, "landed-on-top")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return recordFixtureLanding(tx, "item-landed", "run-landed", landed, 0)
	}); err != nil {
		t.Fatal(err)
	}

	if err := l.startHeavy(ctx, landed); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	waitAction(t, &l.pushAction)

	if got := heavyGit(t, root, "rev-parse", GreenRef); got != landed {
		t.Fatalf("green ref = %s, want %s", got, landed)
	}
	if got := remoteTip(); got != landed {
		t.Fatalf("remote tip = %s, want %s", got, landed)
	}
	if got := unrecordedEvents(); len(got) != 1 || got[0] != hand {
		t.Fatalf("unrecorded-trunk-commit events = %v, want [%s]", got, hand)
	}
	assertNoAlarms()
	for _, forbidden := range []string{"reset", "accept-rewrite", "ALARM"} {
		if strings.Contains(log.String(), forbidden) {
			t.Fatalf("loop log must not contain %q:\n%s", forbidden, log.String())
		}
	}

	// A second proof seeing the same hand-made commit writes no second event.
	heavyGit(t, root, "update-ref", GreenRef, base)
	l.heavyState.Attempted = ""
	if err := l.startHeavy(ctx, landed); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	waitAction(t, &l.pushAction)
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != landed {
		t.Fatalf("green ref on second proof = %s, want %s", got, landed)
	}
	if got := unrecordedEvents(); len(got) != 1 || got[0] != hand {
		t.Fatalf("unrecorded-trunk-commit events after second proof = %v, want [%s]", got, hand)
	}
	assertNoAlarms()

	// Tip publication also pushes without withholding a hand-made commit and records it once.
	hand2 := heavyCommit(t, root, "hand-made-tip")
	l.cfg.PostLanding.Push.What = "tip"
	if _, err := l.pushTipOnce(ctx, l.cfg.PostLanding.Push); err != nil {
		t.Fatalf("pushTipOnce with hand-made commit failed: %v", err)
	}
	if got := remoteTip(); got != hand2 {
		t.Fatalf("remote tip after pushTipOnce = %s, want %s", got, hand2)
	}
	if got := unrecordedEvents(); len(got) != 2 || got[0] != hand || got[1] != hand2 {
		t.Fatalf("unrecorded-trunk-commit events after pushTipOnce = %v, want [%s %s]", got, hand, hand2)
	}
	l.heavyState.Attempted = ""
	if err := l.startHeavy(ctx, hand2); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	waitAction(t, &l.pushAction)
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != hand2 {
		t.Fatalf("green ref after hand2 proof = %s, want %s", got, hand2)
	}
	if got := unrecordedEvents(); len(got) != 2 || got[0] != hand || got[1] != hand2 {
		t.Fatalf("unrecorded-trunk-commit events after hand2 proof = %v, want [%s %s]", got, hand, hand2)
	}
	assertNoAlarms()
}

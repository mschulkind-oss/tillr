package drain

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr/store"
)

// replayNoMatch is what the gate's replay printed when attribution at a verified green
// pointer planned none of the checks it named (2026-11-18, tillr-view's suite).
const replayNoMatch = "fork-check replay: no planned check matches --only"

// tipRedAttributionErrors judges "unit" red everywhere but the base, and answers every
// single-check attribution with a non-verdict, as the replay did.
func tipRedAttributionErrors(base string) func(context.Context, string, string) ([]HeavyCheck, error) {
	return func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		if only != "" {
			return []HeavyCheck{{CheckID: only, Result: "error", Detail: replayNoMatch}}, nil
		}
		head, err := heavyRev(dir)
		if err != nil {
			return nil, err
		}
		result := "fail"
		detail := "unit_test.go:1: value mismatch"
		if head == base {
			result = "pass"
			detail = ""
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Detail: detail, Reads: []string{"value"}}}, nil
	}
}

func heavyRev(dir string) (string, error) {
	return heavyGitOutput(context.Background(), dir, "rev-parse", "HEAD")
}

// A red at the tip whose attribution answers no verdict is still a red: the run says
// so, the pointer holds, and a fixer is filed against the tip naming why attribution
// failed. Before, the attribution error aborted the run as "unknown" and filed nothing,
// so every candidate was held "waiting on no open fixer recorded" with no mover.
func TestHeavyAttributionErrorStillFilesAFixerAgainstTheTip(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	heavyCommit(t, root, "bad")
	tip := heavyCommit(t, root, "worse")
	runner := heavyFixture(t, root, tipRedAttributionErrors(base))
	var fixed []string
	var fixedChecks []HeavyCheck
	runner.Fix = func(_ context.Context, sha string, checks []HeavyCheck) error {
		fixed = append(fixed, sha)
		fixedChecks = append(fixedChecks, checks...)
		return nil
	}
	out, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("an attribution failure is not a runner fault: %v", err)
	}
	run := out.Runs[0]
	if run.Result != "red" {
		t.Fatalf("a red tip reads %q, want red", run.Result)
	}
	check := run.Checks[0]
	if check.FirstRedLanding != "" || check.GateFault {
		t.Fatalf("no landing may be accused without a verdict: %+v", check)
	}
	if len(fixed) != 1 || fixed[0] != tip || len(fixedChecks) != 1 || fixedChecks[0].CheckID != "unit" {
		t.Fatalf("fixers=%v checks=%+v, want one against tip %s", fixed, fixedChecks, tip)
	}
	if green := heavyGit(t, root, "rev-parse", GreenRef); green != base {
		t.Fatalf("red moved the pointer to %s", green)
	}
	// Live FindFirstRed returns the replay error without accusing any landing.
	firstRed, fault, _, attrErr := runner.FindFirstRed(ctx, run, check)
	if firstRed != "" || fault || attrErr == nil || !strings.Contains(attrErr.Error(), replayNoMatch) {
		t.Fatalf("FindFirstRed = (%q, %v, %v), want (\"\", false, %q)", firstRed, fault, attrErr, replayNoMatch)
	}
}

// A loop stop during attribution or proof is not a red verdict: nothing is filed, and
// the run reports the cancellation rather than a red it did not finish judging.
func TestHeavyCancelledAttributionFilesNothing(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "bad")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := heavyFixture(t, root, func(c context.Context, dir, only string) ([]HeavyCheck, error) {
		cancel()
		return nil, c.Err()
	})
	runner.Fix = func(context.Context, string, []HeavyCheck) error {
		t.Error("a cancelled run filed a fixer")
		return nil
	}
	if _, err := runner.Run(ctx); err == nil {
		t.Fatal("a cancelled run reported success")
	}

	attrCtx, attrCancel := context.WithCancel(context.Background())
	defer attrCancel()
	attrRunner := heavyFixture(t, root, func(c context.Context, dir, only string) ([]HeavyCheck, error) {
		if only != "" {
			attrCancel()
			return nil, c.Err()
		}
		return []HeavyCheck{{CheckID: "unit", Result: "fail"}}, nil
	})
	if firstRed, fault, _, err := attrRunner.FindFirstRed(attrCtx, HeavyRun{BaseSHA: base, TipSHA: tip, Result: "red"}, HeavyCheck{CheckID: "unit", Result: "fail", Reads: []string{"value"}}); err == nil || firstRed != "" || fault {
		t.Fatalf("cancelled FindFirstRed = (%q, %v, %v), want error", firstRed, fault, err)
	}
}

// Through the loop: the unattributed red files one fixer against the tip whose brief
// names the failed attribution, and the red-cap hold names that fixer as its mover. A
// later red tip on the same check attaches to it, and the hold at the new tip still
// names it — the attached fixer's id is the older tip's, not the newest.
func TestHeavyUnattributedRedGivesTheHoldAMover(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	tip := heavyCommit(t, root, "bad")
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "gate-policy.json"), []byte(`{"landing_strategy":"after-merge","red_cap":{"landings":0,"minutes":1}}`), 0644); err != nil {
		t.Fatal(err)
	}
	s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	steps := heavyTestSteps{judge: tipRedAttributionErrors(base)}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard}}
	heavyOnce := func(at string) {
		t.Helper()
		l.heavyState.Attempted = ""
		if err := l.startHeavy(context.Background(), at); err != nil {
			t.Fatal(err)
		}
		l.heavyState.WG.Wait()
	}
	holdAt := func(at string) *redcap.Hold {
		t.Helper()
		var hold *redcap.Hold
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			var err error
			hold, err = redcap.Check(context.Background(), r, root, TrunkRef, at, "item-ordinary", time.Now().Add(time.Hour))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return hold
	}
	heavyOnce(tip)
	var id, text string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT items.item_id,item_criteria.text FROM items JOIN item_criteria USING(item_id)`).Scan(&id, &text)
	}); err != nil {
		t.Fatalf("no fixer was filed for the unattributed red: %v", err)
	}
	if id != TrunkFixerID(tip) || !strings.Contains(text, "unit") || !strings.Contains(text, "refs/tillr/green") || !strings.Contains(text, shortSHA(tip)) {
		t.Fatalf("fixer=%s criteria=%s", id, text)
	}
	if hold := holdAt(tip); hold != nil {
		t.Fatalf("expected no red-cap hold after OQ-GP7: %+v", hold)
	}
	newer := heavyCommit(t, root, "worse")
	heavyOnce(newer)
	var count int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&count)
	}); err != nil || count != 1 {
		t.Fatalf("the later red filed a second repair: count=%d %v", count, err)
	}
	if hold := holdAt(newer); hold != nil {
		t.Fatalf("expected no red-cap hold at newer tip: %+v", hold)
	}
	status, err := ReadHeavyStatus(context.Background(), root, s.Path())
	if err != nil || status.Result != "red" {
		t.Fatalf("status=%+v %v, want red rather than unknown", status, err)
	}
}

// Through the loop and store: when a heavy proof records a gate fault with repair
// deferred and the next proof fails the same check again, one fixer-main-* item is
// filed naming that check and its log path in the item's words.
func TestHeavyDeferredGateFaultFilesTrunkFixerInStore(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	first := heavyCommit(t, root, "first")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const checkID = goTestPrefix + "tools/tillr-drain:example/drain:TestFlaky"
	logDir := scratchUnderDurable(t)
	logFirst := filepath.Join(logDir, "first.log")
	logSecond := filepath.Join(logDir, "second.log")
	if err := os.WriteFile(logFirst, []byte("--- FAIL: TestFlaky (0.01s)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logSecond, []byte("--- FAIL: TestFlaky (0.02s)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var second string
	steps := heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		head, err := heavyRev(dir)
		if err != nil {
			return nil, err
		}
		if only != "" {
			return []HeavyCheck{{CheckID: only, Result: "pass"}}, nil
		}
		switch head {
		case first:
			second = heavyCommit(t, root, "second")
			return []HeavyCheck{{CheckID: checkID, Result: "fail", LogPath: logFirst, LogRef: logFirst}}, nil
		case second:
			return []HeavyCheck{{CheckID: checkID, Result: "fail", LogPath: logSecond, LogRef: logSecond}}, nil
		default:
			t.Fatalf("unexpected tip %s", head)
			return nil, nil
		}
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, first); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	var count int
	var id, text string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&count); err != nil {
			return err
		}
		return r.QueryRow(`SELECT items.item_id, item_criteria.text FROM items JOIN item_criteria USING(item_id) WHERE items.item_id LIKE 'fixer-main-%' AND item_criteria.criterion_id = 'trunk-green'`).Scan(&id, &text)
	}); err != nil {
		t.Fatalf("reading filed fixer: %v", err)
	}
	if count != 1 || id != TrunkFixerID(second) {
		t.Fatalf("fixers count=%d id=%q, want 1 item %q", count, id, TrunkFixerID(second))
	}
	if !strings.Contains(text, checkID) || (!strings.Contains(text, logSecond) && !strings.Contains(text, "Disabled test: "+checkID)) {
		t.Fatalf("fixer %s criteria missing check or log: %q", id, text)
	}
}

// Through the loop and store: a deferred gate fault followed by a passing proof files nothing.
func TestHeavyDeferredGateFaultPassingNextProofFilesNoStoreFixer(t *testing.T) {
	ctx := context.Background()
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	first := heavyCommit(t, root, "first")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const checkID = goTestPrefix + "tools/tillr-drain:example/drain:TestFlaky"
	logFirst := filepath.Join(scratchUnderDurable(t), "first.log")
	if err := os.WriteFile(logFirst, []byte("--- FAIL: TestFlaky (0.01s)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	steps := heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		head, err := heavyRev(dir)
		if err != nil {
			return nil, err
		}
		if only != "" {
			return []HeavyCheck{{CheckID: only, Result: "pass"}}, nil
		}
		if head == first {
			heavyCommit(t, root, "second")
			return []HeavyCheck{{CheckID: checkID, Result: "fail", LogPath: logFirst, LogRef: logFirst}}, nil
		}
		return []HeavyCheck{{CheckID: checkID, Result: "pass"}}, nil
	}}
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge"},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: io.Discard},
	}
	if err := l.startHeavy(ctx, first); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	var count int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("fixers count = %d, want 0", count)
	}
}

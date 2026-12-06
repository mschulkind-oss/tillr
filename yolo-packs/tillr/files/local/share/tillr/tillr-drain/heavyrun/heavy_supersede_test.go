package heavyrun

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

const supersedeHangGuard = 5 * time.Minute

func TestHeavySupersedesObsoleteRedProofOnFixLanding(t *testing.T) {
	t.Run("in-flight failed check cancelled immediately when fix touches inputs and restarts on new tip", func(t *testing.T) {
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		redTip := heavyCommit(t, root, "broke")

		storePath := filepath.Join(scratchUnderDurable(t), "state.db")
		db, err := store.InitFixture(context.Background(), storePath)
		if err != nil {
			t.Fatalf("init store: %v", err)
		}
		defer db.Close()

		enteredRed := make(chan struct{})
		cancelledRed := make(chan struct{})
		var mu sync.Mutex
		var tips []string
		var logs []string

		runner := heavyFixture(t, root, func(ctx context.Context, dir, _ string) ([]HeavyCheck, error) {
			head := heavyGit(t, dir, "rev-parse", "HEAD")
			mu.Lock()
			tips = append(tips, head)
			mu.Unlock()
			if head == redTip {
				chk := HeavyCheck{CheckID: "unit", Result: "fail", Reads: []string{"value"}}
				if err := SaveHeavyCheck(ctx, chk); err != nil {
					return nil, err
				}
				HeavyCheckEnded(ctx, chk)
				close(enteredRed)
				// Simulate a second slow check that would otherwise run for 15-30m.
				<-ctx.Done()
				close(cancelledRed)
				return nil, context.Cause(ctx)
			}
			return []HeavyCheck{
				{CheckID: "unit", Result: "pass", Reads: []string{"value"}},
				{CheckID: "slow", Result: "pass"},
			}, nil
		})
		runner.Store = storePath
		runner.SupersedePoll = 20 * time.Millisecond
		runner.Progress = func(line string) {
			mu.Lock()
			logs = append(logs, line)
			mu.Unlock()
		}

		done := make(chan error, 1)
		var out HeavyOutcome
		go func() {
			var err error
			out, err = runner.Run(context.Background())
			done <- err
		}()

		<-enteredRed
		fixTip := heavyCommit(t, root, "fixed")
		if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO landings (event_seq, item_id, run_id, head_sha, base_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result) VALUES (1, 'fixer-main-test', 'run-fixer', ?, ?, ?, ?, 't1', 't2', 'v1', 'landed')`,
				fixTip, redTip, redTip, fixTip)
			return err
		}); err != nil {
			t.Fatalf("insert fixer landing: %v", err)
		}

		select {
		case <-cancelledRed:
		case <-time.After(supersedeHangGuard):
			t.Fatal("timed out waiting for obsolete red proof to be cancelled")
		}

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("runner.Run: %v", err)
			}
		case <-time.After(supersedeHangGuard):
			t.Fatal("timed out waiting for runner.Run to finish on fix tip")
		}

		if len(tips) != 2 || tips[0] != redTip || tips[1] != fixTip {
			t.Fatalf("tips = %v, want [%s %s]", tips, redTip, fixTip)
		}
		if len(out.Runs) != 1 || out.Runs[0].TipSHA != fixTip || out.Runs[0].Result != "green" {
			t.Fatalf("runs = %+v, want single green run at %s", out.Runs, fixTip)
		}
		if green := heavyGit(t, root, "rev-parse", GreenRef); green != fixTip {
			t.Fatalf("refs/tillr/green = %s, want %s", green, fixTip)
		}

		wantReason := "superseded by " + ShortSHA(fixTip)
		mu.Lock()
		joinedLogs := strings.Join(logs, "")
		mu.Unlock()
		if !strings.Contains(joinedLogs, wantReason) {
			t.Fatalf("progress logs missing %q; got:\n%s", wantReason, joinedLogs)
		}

		facts := readHeavyProgressFacts(t, storePath)
		foundCancel := false
		for _, f := range facts {
			if f.TipSHA == redTip && f.Phase == "ended" && f.Outcome == "cancelled" && strings.Contains(f.CancelReason, wantReason) {
				foundCancel = true
				break
			}
		}
		if !foundCancel {
			t.Fatalf("missing cancelled %s event with %q; facts=%+v", HeavyProgressKind, wantReason, facts)
		}
	})

	t.Run("at-or-before confirmed red check cancelled immediately on fixer-main landing", func(t *testing.T) {
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		redTip := heavyCommit(t, root, "confirmed-red")

		dir, err := HeavyDirectory(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := PublishHeavyJSON(dir, heavy.CheckWatermarksFile, heavy.CheckWatermarks{
			Version: heavy.CheckWatermarksVersion,
			Checks: map[string]heavy.CheckWatermark{
				"unit": {
					CheckID:          "unit",
					Status:           "red",
					GreenCommit:      base,
					LastJudgedCommit: redTip,
					RedSinceCommit:   redTip,
					Reads:            []string{"unrelated/"},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}

		storePath := filepath.Join(scratchUnderDurable(t), "state.db")
		db, err := store.InitFixture(context.Background(), storePath)
		if err != nil {
			t.Fatalf("init store: %v", err)
		}
		defer db.Close()

		entered := make(chan struct{})
		cancelled := make(chan struct{})
		var mu sync.Mutex
		var logs []string

		runner := heavyFixture(t, root, func(ctx context.Context, wtDir, _ string) ([]HeavyCheck, error) {
			head := heavyGit(t, wtDir, "rev-parse", "HEAD")
			if head == redTip {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				return nil, context.Cause(ctx)
			}
			return []HeavyCheck{{CheckID: "unit", Result: "pass", Reads: []string{"unrelated/"}}}, nil
		})
		runner.Store = storePath
		runner.SupersedePoll = 20 * time.Millisecond
		runner.Progress = func(line string) {
			mu.Lock()
			logs = append(logs, line)
			mu.Unlock()
		}

		done := make(chan error, 1)
		var out HeavyOutcome
		go func() {
			var err error
			out, err = runner.Run(context.Background())
			done <- err
		}()

		<-entered
		// Land a fixer-main-* commit touching a file outside unit's Reads.
		if err := os.WriteFile(filepath.Join(root, "other.txt"), []byte("fix\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		heavyGit(t, root, "add", "other.txt")
		heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixer landing")
		fixerTip := heavyGit(t, root, "rev-parse", "HEAD")

		if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO landings (event_seq, item_id, run_id, head_sha, base_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result) VALUES (1, 'fixer-main-test', 'run-fixer', ?, ?, ?, ?, 't1', 't2', 'v1', 'landed')`,
				fixerTip, redTip, redTip, fixerTip)
			return err
		}); err != nil {
			t.Fatalf("insert fixer landing: %v", err)
		}

		select {
		case <-cancelled:
		case <-time.After(supersedeHangGuard):
			t.Fatal("timed out waiting for confirmed-red proof to be cancelled on fixer-main landing")
		}

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("runner.Run: %v", err)
			}
		case <-time.After(supersedeHangGuard):
			t.Fatal("timed out waiting for runner.Run to finish on fixer tip")
		}

		if len(out.Runs) != 1 || out.Runs[0].TipSHA != fixerTip || out.Runs[0].Result != "green" {
			t.Fatalf("runs = %+v, want green run at %s", out.Runs, fixerTip)
		}
		if green := heavyGit(t, root, "rev-parse", GreenRef); green != fixerTip {
			t.Fatalf("refs/tillr/green = %s, want %s", green, fixerTip)
		}
		wantReason := "superseded by " + ShortSHA(fixerTip)
		mu.Lock()
		joinedLogs := strings.Join(logs, "")
		mu.Unlock()
		if !strings.Contains(joinedLogs, wantReason) {
			t.Fatalf("progress logs missing %q; got:\n%s", wantReason, joinedLogs)
		}
	})

	t.Run("defer-settlement returns IsHeavySuperseded so detached supervisor restarts on new tip", func(t *testing.T) {
		root, base := heavyRepo(t)
		heavyGit(t, root, "update-ref", GreenRef, base)
		redTip := heavyCommit(t, root, "red-detached")

		storePath := filepath.Join(scratchUnderDurable(t), "state.db")
		db, err := store.InitFixture(context.Background(), storePath)
		if err != nil {
			t.Fatalf("init store: %v", err)
		}
		defer db.Close()

		entered := make(chan struct{})
		runner := heavyFixture(t, root, func(ctx context.Context, wtDir, _ string) ([]HeavyCheck, error) {
			HeavyCheckEnded(ctx, HeavyCheck{CheckID: "unit", Result: "fail"})
			close(entered)
			<-ctx.Done()
			return nil, context.Cause(ctx)
		})
		runner.Store = storePath
		runner.DeferSettlement = true
		runner.SupersedePoll = 20 * time.Millisecond

		type result struct {
			attempt HeavyAttempt
			err     error
		}
		done := make(chan result, 1)
		go func() {
			attempt, err := runner.RunAttempt(context.Background(), redTip)
			done <- result{attempt: attempt, err: err}
		}()

		<-entered
		fixTip := heavyCommit(t, root, "fix-detached")
		if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO landings (event_seq, item_id, run_id, head_sha, base_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result) VALUES (1, 'heavy-repair-test', 'run-repair', ?, ?, ?, ?, 't1', 't2', 'v1', 'landed')`,
				fixTip, redTip, redTip, fixTip)
			return err
		}); err != nil {
			t.Fatalf("insert heavy-repair landing: %v", err)
		}

		select {
		case res := <-done:
			if !IsHeavyCancelled(res.err) || !IsHeavySuperseded(res.err) {
				t.Fatalf("err = %v, want IsHeavyCancelled && IsHeavySuperseded", res.err)
			}
			wantReason := "superseded by " + ShortSHA(fixTip)
			if got := HeavyCancelReason(context.Background(), res.err); got != wantReason {
				t.Fatalf("cancel reason = %q, want %q", got, wantReason)
			}
		case <-time.After(supersedeHangGuard):
			t.Fatal("timed out waiting for deferred-settlement RunAttempt to cancel")
		}
	})
}

func TestHeavyHealthyInFlightProofIsNotCancelledWhenTrunkMoves(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	firstTip := heavyCommit(t, root, "healthy-first")

	entered := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	var tips []string
	var greensAtReport []string

	runner := heavyFixture(t, root, func(ctx context.Context, dir, _ string) ([]HeavyCheck, error) {
		head := heavyGit(t, dir, "rev-parse", "HEAD")
		mu.Lock()
		tips = append(tips, head)
		mu.Unlock()
		if head == firstTip {
			chk := HeavyCheck{CheckID: "unit", Result: "pass"}
			if err := SaveHeavyCheck(ctx, chk); err != nil {
				return nil, err
			}
			HeavyCheckEnded(ctx, chk)
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			}
			return []HeavyCheck{
				chk,
				{CheckID: "slow", Result: "pass"},
			}, nil
		}
		return []HeavyCheck{
			{CheckID: "unit", Result: "pass"},
			{CheckID: "slow", Result: "pass"},
		}, nil
	})
	ticks := make(chan struct{}, 16)
	runner.SupersedePoll = 15 * time.Millisecond
	runner.onSupersedeTick = func() {
		select {
		case ticks <- struct{}{}:
		default:
		}
	}
	runner.Report = func(HeavyRun) {
		mu.Lock()
		greensAtReport = append(greensAtReport, heavyGit(t, root, "rev-parse", GreenRef))
		mu.Unlock()
	}

	done := make(chan error, 1)
	var out HeavyOutcome
	go func() {
		var err error
		out, err = runner.Run(context.Background())
		done <- err
	}()

	<-entered
	secondTip := heavyCommit(t, root, "healthy-second")

	// Drain any pre-commit ticks and wait for two watcher ticks after secondTip landed
	// to prove the watcher leaves the healthy proof alone.
	for len(ticks) > 0 {
		<-ticks
	}
	for range 2 {
		select {
		case <-ticks:
		case err := <-done:
			t.Fatalf("healthy proof ended prematurely while waiting on release: %v", err)
		case <-time.After(supersedeHangGuard):
			t.Fatal("timed out waiting for supersede watcher tick")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("healthy proof ended prematurely while waiting on release: %v", err)
	default:
	}

	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runner.Run: %v", err)
		}
	case <-time.After(supersedeHangGuard):
		t.Fatal("timed out waiting for runner.Run to finish")
	}

	if !slices.Equal(tips, []string{firstTip, secondTip}) {
		t.Fatalf("tips = %v, want [%s %s]", tips, firstTip, secondTip)
	}
	if len(out.Runs) != 2 || out.Runs[0].Result != "green" || out.Runs[1].Result != "green" {
		t.Fatalf("runs = %+v, want 2 green runs", out.Runs)
	}
	if !slices.Equal(greensAtReport, []string{firstTip, secondTip}) {
		t.Fatalf("greensAtReport = %v, want [%s %s]", greensAtReport, firstTip, secondTip)
	}
	if green := heavyGit(t, root, "rev-parse", GreenRef); green != secondTip {
		t.Fatalf("refs/tillr/green = %s, want %s", green, secondTip)
	}
}

func TestHeavyOrdinaryLandingDoesNotSupersedeRedProof(t *testing.T) {
	for _, tc := range []struct {
		name                string
		noSupersedeOrdinary bool
	}{
		{name: "no_supersede_ordinary_true_skips_watcher", noSupersedeOrdinary: true},
		{name: "no_supersede_ordinary_false_ignores_ordinary_landing", noSupersedeOrdinary: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base := heavyRepo(t)
			heavyGit(t, root, "update-ref", GreenRef, base)
			snapshotTip := heavyCommit(t, root, "snapshot-with-prior-red")

			dir, err := HeavyDirectory(context.Background(), root)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := PublishHeavyJSON(dir, heavy.CheckWatermarksFile, heavy.CheckWatermarks{
				Version: heavy.CheckWatermarksVersion,
				Checks: map[string]heavy.CheckWatermark{
					"unit": {
						CheckID:          "unit",
						Status:           "red",
						GreenCommit:      base,
						LastJudgedCommit: snapshotTip,
						RedSinceCommit:   snapshotTip,
						Reads:            []string{"value"},
					},
				},
			}); err != nil {
				t.Fatal(err)
			}

			storePath := filepath.Join(scratchUnderDurable(t), "state.db")
			db, err := store.InitFixture(context.Background(), storePath)
			if err != nil {
				t.Fatalf("init store: %v", err)
			}
			defer db.Close()

			entered := make(chan struct{})
			release := make(chan struct{})
			ticks := make(chan struct{}, 16)

			runner := heavyFixture(t, root, func(ctx context.Context, wtDir, _ string) ([]HeavyCheck, error) {
				head := heavyGit(t, wtDir, "rev-parse", "HEAD")
				if head == snapshotTip {
					chk := HeavyCheck{CheckID: "unit", Result: "pass", Reads: []string{"value"}}
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, context.Cause(ctx)
					}
					return []HeavyCheck{
						chk,
						{CheckID: "slow", Result: "pass"},
					}, nil
				}
				return []HeavyCheck{
					{CheckID: "unit", Result: "pass", Reads: []string{"value"}},
					{CheckID: "slow", Result: "pass"},
				}, nil
			})
			runner.Store = storePath
			runner.NoSupersedeOrdinary = tc.noSupersedeOrdinary
			runner.SupersedePoll = 15 * time.Millisecond
			runner.onSupersedeTick = func() {
				select {
				case ticks <- struct{}{}:
				default:
				}
			}

			done := make(chan error, 1)
			var attempt HeavyAttempt
			go func() {
				var runErr error
				attempt, runErr = runner.RunAttempt(context.Background(), snapshotTip)
				done <- runErr
			}()

			<-entered
			// Ordinary landing touching the red check's Reads ("value") must not cancel the proof.
			ordinaryTip := heavyCommit(t, root, "ordinary-touching-value")
			if err := db.WriteTx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO landings (event_seq, item_id, run_id, head_sha, base_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result) VALUES (1, 'item-ordinary-feature', 'run-ord', ?, ?, ?, ?, 't1', 't2', 'v1', 'landed')`,
					ordinaryTip, snapshotTip, snapshotTip, ordinaryTip)
				return err
			}); err != nil {
				t.Fatalf("insert ordinary landing: %v", err)
			}

			if tc.noSupersedeOrdinary {
				select {
				case err := <-done:
					t.Fatalf("proof ended prematurely when NoSupersedeOrdinary=true: %v", err)
				default:
				}
				if len(ticks) > 0 {
					t.Fatalf("expected startSupersedeWatcher to be skipped when NoSupersedeOrdinary=true, got %d ticks", len(ticks))
				}
			} else {
				for len(ticks) > 0 {
					<-ticks
				}
				for range 2 {
					select {
					case <-ticks:
					case err := <-done:
						t.Fatalf("proof cancelled prematurely on ordinary landing: %v", err)
					case <-time.After(supersedeHangGuard):
						t.Fatal("timed out waiting for supersede watcher tick")
					}
				}
			}

			close(release)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("RunAttempt: %v", err)
				}
			case <-time.After(supersedeHangGuard):
				t.Fatal("timed out waiting for RunAttempt to finish")
			}

			if len(attempt.Runs) == 0 || attempt.Runs[0].TipSHA != snapshotTip || attempt.Runs[0].Result != "green" {
				t.Fatalf("runs = %+v, want green run on snapshot %s", attempt.Runs, snapshotTip)
			}
			// refs/tillr/green must advance to at least snapshotTip (never blocked by supersession).
			if green := heavyGit(t, root, "rev-parse", GreenRef); green != snapshotTip && green != ordinaryTip {
				t.Fatalf("refs/tillr/green = %s, want %s (or %s)", green, snapshotTip, ordinaryTip)
			}
		})
	}
}

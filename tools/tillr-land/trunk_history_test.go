package main_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestLockedLandingRefusesRewrittenObservedTipNotCandidateBase(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	observed := f.advance(t)
	git(t, f.dir, "reset", "--hard", f.baseSHA)
	_, code, out := f.land(t, "run-rewrite", "pass", "--observed-trunk", observed)
	if code != 1 {
		t.Fatalf("rewrite exit %d: %s", code, out)
	}
	got := decodeLanding(t, out)
	if got.Payload.Reason != "trunk-rewritten" || got.Payload.Result != "refused" || f.trunk(t) != f.baseSHA {
		t.Fatalf("rewrite landed: %+v", got)
	}
	git(t, f.dir, "reset", "--hard", observed)
	_, code, out = f.land(t, "run-restored", "pass", "--observed-trunk", observed)
	if code != 0 {
		t.Fatalf("restored history refused: %d: %s", code, out)
	}
}

func TestLockedLandingAcceptsFastForwardBeyondObservedTip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	observed := f.trunk(t)
	moved := f.advance(t)
	_, code, out := f.land(t, "run-forward", "pass", "--observed-trunk", observed)
	if code != 0 {
		t.Fatalf("fast-forward refused: %d: %s", code, out)
	}
	if got := decodeLanding(t, out); got.Payload.TrunkBefore != moved || got.Payload.GatedTree == got.Payload.LandedTree {
		t.Fatalf("did not reapply onto moved trunk: %+v", got)
	}
}

func TestLandingWaitingForLockReadsNewDurableRewrite(t *testing.T) {
	f := newFixture(t)
	db := filepath.Join(scratch(t, "waiting-history"), "state.db")
	st, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO trunk_history VALUES(1,?,'')`, f.baseSHA)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	gitDir := git(t, f.dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	lockPath := filepath.Join(gitDir, "land.lock")
	holder, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, landBin.Path(t), "pass", "--store", db, "--repo", f.dir,
		"--item", "item_042", "--run", "run-waiter", "--base", f.baseSHA,
		"--head", f.headSHA, "--verdict", f.verdictFile(t, "pass"), "--observed-trunk", f.baseSHA)
	cmd.Env = append(withoutIdentity(os.Environ()), fixtureEnv(t)...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	// Acquire creates the guard only after validating the request. This handshake
	// puts the concurrent observations after argv processing, before lock entry.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(lockPath + ".guard"); err == nil {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("lander never reached lock acquisition")
		}
	}
	lost := f.advance(t)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE trunk_history SET observed_tip=? WHERE id=1`, lost)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	git(t, f.dir, "reset", "--hard", f.baseSHA)
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE trunk_history SET observed_tip=?,lost_tip=? WHERE id=1`, f.baseSHA, lost)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("waiting lander bypassed rewrite: %v: %s %s", err, out.String(), stderr.String())
	}
	if got := decodeLanding(t, out.Bytes()); got.Payload.Reason != "trunk-rewritten" || f.trunk(t) != f.baseSHA {
		t.Fatalf("waiting lander lost rewrite: %+v", got)
	}
}

func TestRestoringDurableLostTipStillChecksRequestObservation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	lost := f.advance(t)
	write(t, filepath.Join(f.dir, "later.txt"), "later observation\n")
	git(t, f.dir, "add", "later.txt")
	git(t, f.dir, "commit", "-m", "later")
	expected := f.trunk(t)
	git(t, f.dir, "reset", "--hard", lost)
	db := filepath.Join(scratch(t, "restored-history"), "state.db")
	st, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO trunk_history VALUES(1,?,?)`, f.baseSHA, lost)
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()
	code, out := run(t, "pass", "--store", db, "--repo", f.dir, "--item", "item_042", "--run", "run-newer-observation", "--base", f.baseSHA, "--head", f.headSHA, "--verdict", f.verdictFile(t, "pass"), "--observed-trunk", expected)
	if code != 1 || decodeLanding(t, out).Payload.Reason != "trunk-rewritten" || f.trunk(t) != lost {
		t.Fatalf("restoration bypassed newer observation: %d: %s", code, out)
	}
	st, err = store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		var kept string
		if err := r.QueryRow(`SELECT lost_tip FROM trunk_history WHERE id=1`).Scan(&kept); err != nil {
			return err
		}
		if kept != expected {
			t.Fatalf("lost newer observation was not persisted: %s", kept)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStaleLandingObservationCannotBypassDurableRewrite(t *testing.T) {
	t.Parallel()
	for _, alreadyLost := range []bool{false, true} {
		t.Run(map[bool]string{false: "newly-detected", true: "already-observed"}[alreadyLost], func(t *testing.T) {
			f := newFixture(t)
			lost := f.advance(t)
			git(t, f.dir, "reset", "--hard", f.baseSHA)
			db := filepath.Join(scratch(t, "history-store"), "state.db")
			st, err := store.Open(context.Background(), db, true)
			if err != nil {
				t.Fatal(err)
			}
			observed, storedLost := lost, ""
			if alreadyLost {
				observed, storedLost = f.baseSHA, lost
			}
			err = st.WriteTx(context.Background(), func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO trunk_history VALUES(1,?,?)`, observed, storedLost)
				return err
			})
			st.Close()
			if err != nil {
				t.Fatal(err)
			}
			args := []string{"pass", "--store", db, "--repo", f.dir, "--item", "item_042", "--run", "run-stale", "--base", f.baseSHA, "--head", f.headSHA, "--verdict", f.verdictFile(t, "pass"), "--observed-trunk", f.baseSHA}
			code, out := run(t, args...)
			if code != 1 || decodeLanding(t, out).Payload.Reason != "trunk-rewritten" || f.trunk(t) != f.baseSHA {
				t.Fatalf("stale observation bypassed durable hold: %d: %s", code, out)
			}
			git(t, f.dir, "reset", "--hard", lost)
			args[8] = "run-restored"
			if code, out := run(t, args...); code != 0 {
				t.Fatalf("restoration did not release durable hold: %d: %s", code, out)
			}
		})
	}
}

func TestForkPatchLandingIgnoresMainTrunkHistoryWhenMainMoved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		baseRef string
	}{
		{name: "full-ref", baseRef: "refs/heads/patch/pi"},
		{name: "short-branch", baseRef: "patch/pi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			mainMoved := f.advance(t)

			origBranch := git(t, f.dir, "symbolic-ref", "--short", "HEAD")

			// Create an independent fork patch branch diverged from mainMoved.
			patchRef := "refs/heads/patch/pi"
			git(t, f.dir, "checkout", "--orphan", "patch-work")
			git(t, f.dir, "rm", "-rf", ".")
			write(t, filepath.Join(f.dir, "fork.txt"), "fork base\n")
			git(t, f.dir, "add", "fork.txt")
			git(t, f.dir, "commit", "-m", "fork base")
			patchBase := git(t, f.dir, "rev-parse", "HEAD")
			git(t, f.dir, "update-ref", patchRef, patchBase)

			write(t, filepath.Join(f.dir, "fork.txt"), "fork change\n")
			git(t, f.dir, "add", "fork.txt")
			git(t, f.dir, "commit", "-m", "fork change")
			patchHead := git(t, f.dir, "rev-parse", "HEAD")
			patchTree := git(t, f.dir, "rev-parse", "HEAD^{tree}")
			git(t, f.dir, "checkout", origBranch)

			// Populate trunk_history with mainMoved, as tillr-drain does for main.
			db := filepath.Join(scratch(t, "fork-patch-history-"+tc.name), "state.db")
			st, err := store.Open(context.Background(), db, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO trunk_history VALUES(1,?,'')`, mainMoved)
				return err
			}); err != nil {
				st.Close()
				t.Fatal(err)
			}
			st.Close()

			verdictPath := input(t, envelope(t, "gate.verdict", "verdict-fork", map[string]any{
				"verdict_id":      "verdict-fork",
				"plan_id":         "plan_001",
				"registry_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
				"base_sha":        patchBase,
				"tree_sha":        patchTree,
				"result":          "pass",
				"checks":          []map[string]any{},
			}))

			// Landing onto patch/pi with patchBase as --observed-trunk must succeed even
			// though trunk_history records mainMoved, and must not overwrite trunk_history.
			code, out := run(t, "pass", "--store", db, "--repo", f.dir,
				"--item", "item_042", "--run", "run-fork-ok",
				"--base", patchBase, "--head", patchHead,
				"--base-ref", tc.baseRef, "--observed-trunk", patchBase,
				"--verdict", verdictPath)
			if code != 0 {
				t.Fatalf("fork landing refused (exit %d): %s", code, out)
			}
			got := decodeLanding(t, out)
			if got.Payload.Result != "landed" || got.Payload.LandedTree != patchTree {
				t.Fatalf("unexpected fork landing payload: %+v", got.Payload)
			}
			if f.trunk(t) != mainMoved {
				t.Fatalf("main moved from %s to %s", mainMoved, f.trunk(t))
			}
			if gotPatchTree := git(t, f.dir, "rev-parse", patchRef+"^{tree}"); gotPatchTree != patchTree {
				t.Fatalf("patch ref tree = %s, want %s", gotPatchTree, patchTree)
			}

			st, err = store.Open(context.Background(), db, true)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
				var observed, lost string
				if err := r.QueryRow(`SELECT observed_tip, lost_tip FROM trunk_history WHERE id=1`).Scan(&observed, &lost); err != nil {
					return err
				}
				if observed != mainMoved || lost != "" {
					t.Fatalf("trunk_history was modified by fork landing: observed=%s lost=%s, want observed=%s lost=''", observed, lost, mainMoved)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestObservedTipAutoReanchorsOnRoutineDivergenceNoLostLanding(t *testing.T) {
	t.Parallel()
	t.Run("non-landed-ci-divergence", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		// Stale observed_tip on a diverged CI [skip ci] commit (not a recorded landing).
		write(t, filepath.Join(f.dir, "ci.txt"), "ci bump\n")
		git(t, f.dir, "add", "ci.txt")
		git(t, f.dir, "commit", "-m", "chore: bump [skip ci]")
		staleObserved := f.trunk(t)

		// Trunk diverges cleanly from baseSHA with a new upstream commit.
		git(t, f.dir, "reset", "--hard", f.baseSHA)
		write(t, filepath.Join(f.dir, "upstream.txt"), "upstream\n")
		git(t, f.dir, "add", "upstream.txt")
		git(t, f.dir, "commit", "-m", "upstream commit")
		newHead := f.trunk(t)

		db := filepath.Join(scratch(t, "ci-divergence"), "state.db")
		st, err := store.Open(context.Background(), db, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO trunk_history VALUES(1,?,'')`, staleObserved)
			return err
		}); err != nil {
			st.Close()
			t.Fatal(err)
		}
		st.Close()

		code, out := run(t, "pass", "--store", db, "--repo", f.dir,
			"--item", "item_042", "--run", "run-ci-div",
			"--base", f.baseSHA, "--head", f.headSHA,
			"--verdict", f.verdictFile(t, "pass"), "--observed-trunk", newHead)
		if code != 0 {
			t.Fatalf("routine divergence refused (exit %d): %s", code, out)
		}
		got := decodeLanding(t, out)
		if got.Payload.Result != "landed" || got.Payload.TrunkBefore != newHead {
			t.Fatalf("unexpected landing payload: %+v", got.Payload)
		}
		landedSHA := f.trunk(t)

		st, err = store.Open(context.Background(), db, true)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
			var observed, lost string
			if err := r.QueryRow(`SELECT observed_tip, lost_tip FROM trunk_history WHERE id=1`).Scan(&observed, &lost); err != nil {
				return err
			}
			if observed != landedSHA || lost != "" {
				t.Fatalf("trunk_history = (observed=%s, lost=%s), want (%s, '')", observed, lost, landedSHA)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("pull-rebase-preserves-landed-candidate", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		second := f.candidateFrom(t, "second-item", "second.txt", "second\n")
		db := filepath.Join(scratch(t, "rebase-divergence"), "state.db")
		st, err := store.Open(context.Background(), db, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`)
			return err
		}); err != nil {
			st.Close()
			t.Fatal(err)
		}
		st.Close()

		// Land first candidate onto main; trunk_history.observed_tip = landed1.
		code, out := run(t, f.passArgs(t, db, "item_042", "run-1", "--observed-trunk", f.baseSHA)...)
		if code != 0 {
			t.Fatalf("first landing failed (exit %d): %s", code, out)
		}
		landed1 := f.trunk(t)

		// Simulate `git pull --rebase`: reset to baseSHA, add upstream commit, replay landed1.
		git(t, f.dir, "reset", "--hard", f.baseSHA)
		write(t, filepath.Join(f.dir, "upstream.txt"), "upstream [skip ci]\n")
		git(t, f.dir, "add", "upstream.txt")
		git(t, f.dir, "commit", "-m", "chore: upstream [skip ci]")
		git(t, f.dir, "cherry-pick", landed1)
		rebasedHead := f.trunk(t)
		if rebasedHead == landed1 {
			t.Fatal("cherry-pick did not create a new SHA")
		}

		// Landing second candidate must auto-reanchor observed_tip and succeed.
		code, out = run(t, second.passArgs(t, db, "item_043", "run-2", "--observed-trunk", rebasedHead)...)
		if code != 0 {
			t.Fatalf("landing after clean rebase refused (exit %d): %s", code, out)
		}
		got := decodeLanding(t, out)
		if got.Payload.Result != "landed" || got.Payload.TrunkBefore != rebasedHead {
			t.Fatalf("unexpected landing payload: %+v", got.Payload)
		}
	})
}

func TestBrandNewCandidateLandsAfterDivergenceDespiteStaleObservedTip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	write(t, filepath.Join(f.dir, "old.txt"), "old branch\n")
	git(t, f.dir, "add", "old.txt")
	git(t, f.dir, "commit", "-m", "old non-landed commit")
	staleObserved := f.trunk(t)

	// Main diverges cleanly onto a new lineage.
	git(t, f.dir, "reset", "--hard", f.baseSHA)
	write(t, filepath.Join(f.dir, "new-main.txt"), "new main\n")
	git(t, f.dir, "add", "new-main.txt")
	git(t, f.dir, "commit", "-m", "new main commit")
	newHead := f.trunk(t)

	// Build a brand-new candidate whose base_sha is already an ancestor of newHead.
	origBranch := git(t, f.dir, "symbolic-ref", "--short", "HEAD")
	git(t, f.dir, "checkout", "-b", "brand-new-cand", newHead)
	write(t, filepath.Join(f.dir, "brand-new.txt"), "brand new\n")
	git(t, f.dir, "add", "brand-new.txt")
	git(t, f.dir, "commit", "-m", "brand new candidate")
	candHead := git(t, f.dir, "rev-parse", "HEAD")
	candTree := git(t, f.dir, "rev-parse", "HEAD^{tree}")
	git(t, f.dir, "checkout", origBranch)

	db := filepath.Join(scratch(t, "brand-new-cand"), "state.db")
	st, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO trunk_history VALUES(1,?,'')`, staleObserved)
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	verdictPath := input(t, envelope(t, "gate.verdict", "verdict-brand-new", map[string]any{
		"verdict_id":      "verdict-brand-new",
		"plan_id":         "plan_001",
		"registry_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
		"base_sha":        newHead,
		"tree_sha":        candTree,
		"result":          "pass",
		"checks":          []map[string]any{},
	}))

	code, out := run(t, "pass", "--store", db, "--repo", f.dir,
		"--item", "item_new", "--run", "run-brand-new",
		"--base", newHead, "--head", candHead,
		"--verdict", verdictPath, "--observed-trunk", newHead)
	if code != 0 {
		t.Fatalf("brand-new candidate blocked by stale observed_tip (exit %d): %s", code, out)
	}
	got := decodeLanding(t, out)
	if got.Payload.Result != "landed" || got.Payload.TrunkBefore != newHead {
		t.Fatalf("unexpected landing payload: %+v", got.Payload)
	}
}

func TestDivergenceThatDropsLandedCandidateStillRefusesTrunkRewritten(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	second := f.candidateFrom(t, "second-item", "second.txt", "second\n")
	db := filepath.Join(scratch(t, "dropped-landing"), "state.db")
	st, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE trunk_history(id INTEGER PRIMARY KEY,observed_tip TEXT NOT NULL,lost_tip TEXT NOT NULL)`)
		return err
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()

	// Land run-1 so landings table records landed1.
	code, out := run(t, f.passArgs(t, db, "item_042", "run-1", "--observed-trunk", f.baseSHA)...)
	if code != 0 {
		t.Fatalf("first landing failed (exit %d): %s", code, out)
	}

	// Diverge main from baseSHA WITHOUT replaying landed1.
	git(t, f.dir, "reset", "--hard", f.baseSHA)
	write(t, filepath.Join(f.dir, "other.txt"), "diverged without landed1\n")
	git(t, f.dir, "add", "other.txt")
	git(t, f.dir, "commit", "-m", "diverged")
	divergedHead := f.trunk(t)

	// Attempting to land run-2 must refuse with trunk-rewritten because landed1 was lost.
	code, out = run(t, second.passArgs(t, db, "item_043", "run-2", "--observed-trunk", divergedHead)...)
	if code != 1 {
		t.Fatalf("dropped landed candidate was not refused (exit %d): %s", code, out)
	}
	got := decodeLanding(t, out)
	if got.Payload.Result != "refused" || got.Payload.Reason != "trunk-rewritten" || f.trunk(t) != divergedHead {
		t.Fatalf("unexpected result: %+v, trunk=%s", got.Payload, f.trunk(t))
	}
}

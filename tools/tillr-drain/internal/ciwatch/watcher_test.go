package ciwatch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func initTestRepo(t *testing.T, dir string) string {
	t.Helper()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")
	return runGit("rev-parse", "HEAD")
}

func commitTestRepo(t *testing.T, dir, msg string) string {
	t.Helper()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("commit", "--allow-empty", "-m", msg)
	return runGit("rev-parse", "HEAD")
}

func updateTestRef(t *testing.T, dir, ref, sha string) {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "update-ref", ref, sha)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git update-ref %s %s: %v\n%s", ref, sha, err, out)
	}
}

func openWatcherTestStore(t *testing.T, storePath string) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func readCIRunEvents(t *testing.T, storePath, target string) []ciwatch.CIRunPayload {
	t.Helper()
	s := openWatcherTestStore(t, storePath)
	var out []ciwatch.CIRunPayload
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsForObjects(0, []string{target}, ciwatch.EventCIRun)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			var p ciwatch.CIRunPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("readCIRunEvents: %v", err)
	}
	return out
}

func readProbeEvents(t *testing.T, storePath, target string) []string {
	t.Helper()
	s := openWatcherTestStore(t, storePath)
	var kinds []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsForObjects(0, []string{target}, ciwatch.EventCIProbeError, ciwatch.EventCIProbeOK)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			kinds = append(kinds, ev.Kind)
		}
		return nil
	}); err != nil {
		t.Fatalf("readProbeEvents: %v", err)
	}
	return kinds
}

func writeProbeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWatcherIdleZeroInvocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	c1 := initTestRepo(t, root)
	storePath := filepath.Join(root, ".tillr", "state.db")
	_ = openWatcherTestStore(t, storePath)

	invocationsFile := filepath.Join(root, "invocations.log")
	probe := writeProbeScript(t, root, "probe.sh", fmt.Sprintf(`#!/bin/sh
echo "$TILLR_CI_COMMIT" >> %q
echo '{"runs":[{"run_id":"r1","workflow":"ci.yml","status":"completed","conclusion":"success"}]}'
`, invocationsFile))

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })

	// 1. [ci] absent: zero invocations, zero store events.
	delay, err := w.Step(ctx, settings.CI{})
	if err != nil {
		t.Fatalf("Step(empty CI): %v", err)
	}
	if delay != 0 {
		t.Fatalf("delay(empty CI) = %v, want 0", delay)
	}
	if _, err := os.Stat(invocationsFile); !os.IsNotExist(err) {
		t.Fatalf("expected zero invocations when [ci] is absent")
	}

	// 2. [ci] configured, published_ref absent (unpublished): zero invocations.
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:         "trunk",
			PublishedRef: "refs/tillr/published/origin/main",
			Command:      []string{probe},
		}},
	}
	delay, err = w.Step(ctx, cfg)
	if err != nil {
		t.Fatalf("Step(unpublished): %v", err)
	}
	if delay != 0 {
		t.Fatalf("delay(unpublished) = %v, want 0", delay)
	}
	if _, err := os.Stat(invocationsFile); !os.IsNotExist(err) {
		t.Fatalf("expected zero invocations when published_ref is absent")
	}

	// 3. Publish C1, settle it once, then verify subsequent Step on a fresh Watcher runs zero probes.
	updateTestRef(t, root, "refs/tillr/published/origin/main", c1)
	delay, err = w.Step(ctx, cfg)
	if err != nil {
		t.Fatalf("Step(first settle): %v", err)
	}
	if delay != 0 {
		t.Fatalf("delay after settle = %v, want 0", delay)
	}
	if err := os.Remove(invocationsFile); err != nil {
		t.Fatal(err)
	}

	w2 := ciwatch.NewWatcher(root, storePath, func() time.Time { return now.Add(time.Minute) })
	delay, err = w2.Step(ctx, cfg)
	if err != nil {
		t.Fatalf("Step(already settled): %v", err)
	}
	if delay != 0 {
		t.Fatalf("delay(already settled) = %v, want 0", delay)
	}
	if _, err := os.Stat(invocationsFile); !os.IsNotExist(err) {
		t.Fatalf("expected zero invocations when published commit is already settled")
	}
}

func TestWatcherMaxInFlightOverflowEviction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	c1 := initTestRepo(t, root)
	c2 := commitTestRepo(t, root, "c2")
	c3 := commitTestRepo(t, root, "c3")
	storePath := filepath.Join(root, ".tillr", "state.db")
	_ = openWatcherTestStore(t, storePath)

	probe := writeProbeScript(t, root, "probe.sh", `#!/bin/sh
echo '{"runs":[{"run_id":"run-'$TILLR_CI_COMMIT'","workflow":"ci.yml","status":"in_progress"}]}'
`)

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:                "trunk",
			PublishedRef:        "refs/tillr/published/origin/main",
			Command:             []string{probe},
			MaxInFlight:         2,
			PollIntervalSeconds: 30,
		}},
	}

	updateTestRef(t, root, "refs/tillr/published/origin/main", c1)
	if err := w.SyncTargets(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	updateTestRef(t, root, "refs/tillr/published/origin/main", c2)
	if err := w.SyncTargets(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := w.InFlightCount("trunk"); got != 2 {
		t.Fatalf("InFlightCount = %d, want 2", got)
	}

	updateTestRef(t, root, "refs/tillr/published/origin/main", c3)
	if err := w.SyncTargets(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := w.InFlightCount("trunk"); got != 2 {
		t.Fatalf("InFlightCount after overflow = %d, want 2", got)
	}

	runs := readCIRunEvents(t, storePath, "trunk")
	if len(runs) != 1 {
		t.Fatalf("got %d ci-run events, want 1", len(runs))
	}
	if runs[0].CommitSHA != c1 || runs[0].Conclusion != "superseded-unobserved" || runs[0].SupersededByCommit != c3 {
		t.Fatalf("evicted event = %+v, want commit=%s conclusion=superseded-unobserved superseded_by=%s", runs[0], c1, c3)
	}
}

func TestWatcherConcurrentOutOfOrderAncestry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	c1 := initTestRepo(t, root)
	c2 := commitTestRepo(t, root, "c2")
	storePath := filepath.Join(root, ".tillr", "state.db")
	_ = openWatcherTestStore(t, storePath)

	stateDir := t.TempDir()
	probe := writeProbeScript(t, root, "probe.sh", fmt.Sprintf(`#!/bin/sh
f="%s/$TILLR_CI_COMMIT.json"
if [ -f "$f" ]; then
  cat "$f"
else
  echo '{"runs":[{"run_id":"r-'$TILLR_CI_COMMIT'","workflow":"ci.yml","status":"in_progress"}]}'
fi
`, stateDir))

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:                "trunk",
			PublishedRef:        "refs/tillr/published/origin/main",
			Command:             []string{probe},
			PollIntervalSeconds: 10,
		}},
	}

	// Case A: C2 succeeds first, then C1 fails -> C2 has supersedes_failure=true, C1 has superseded_by_green=true.
	updateTestRef(t, root, "refs/tillr/published/origin/main", c1)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	updateTestRef(t, root, "refs/tillr/published/origin/main", c2)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(stateDir, c2+".json"), []byte(`{"runs":[{"run_id":"r2","workflow":"ci.yml","status":"completed","conclusion":"success"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(stateDir, c1+".json"), []byte(`{"runs":[{"run_id":"r1","workflow":"ci.yml","status":"completed","conclusion":"failure","log":"--- FAIL: TestX"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	runs := readCIRunEvents(t, storePath, "trunk")
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	if runs[0].CommitSHA != c2 || !runs[0].SupersedesFailure {
		t.Fatalf("C2 event = %+v, want supersedes_failure=true", runs[0])
	}
	if runs[1].CommitSHA != c1 || !runs[1].SupersededByGreen || runs[1].SupersededByCommit != c2 {
		t.Fatalf("C1 event = %+v, want superseded_by_green=true superseded_by_commit=%s", runs[1], c2)
	}

	// Case B: C3 < C4; C4 fails first, then C3 succeeds -> C3 has supersedes_failure=false.
	c3 := commitTestRepo(t, root, "c3")
	c4 := commitTestRepo(t, root, "c4")
	updateTestRef(t, root, "refs/tillr/published/origin/main", c3)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	updateTestRef(t, root, "refs/tillr/published/origin/main", c4)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(stateDir, c4+".json"), []byte(`{"runs":[{"run_id":"r4","workflow":"ci.yml","status":"completed","conclusion":"failure","log":"--- FAIL: TestY"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(stateDir, c3+".json"), []byte(`{"runs":[{"run_id":"r3","workflow":"ci.yml","status":"completed","conclusion":"success"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	runs = readCIRunEvents(t, storePath, "trunk")
	if len(runs) != 4 {
		t.Fatalf("got %d runs, want 4", len(runs))
	}
	c3Event := runs[3]
	if c3Event.CommitSHA != c3 || c3Event.SupersedesFailure {
		t.Fatalf("C3 event = %+v, want supersedes_failure=false", c3Event)
	}
}

func TestWatcherSupersessionCancelledRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	c1 := initTestRepo(t, root)
	c2 := commitTestRepo(t, root, "c2")
	storePath := filepath.Join(root, ".tillr", "state.db")
	_ = openWatcherTestStore(t, storePath)

	stateDir := t.TempDir()
	probe := writeProbeScript(t, root, "probe.sh", fmt.Sprintf(`#!/bin/sh
f="%s/$TILLR_CI_COMMIT.json"
if [ -f "$f" ]; then
  cat "$f"
else
  echo '{"runs":[{"run_id":"r-'$TILLR_CI_COMMIT'","workflow":"ci.yml","status":"in_progress"}]}'
fi
`, stateDir))

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:                "trunk",
			PublishedRef:        "refs/tillr/published/origin/main",
			Command:             []string{probe},
			PollIntervalSeconds: 10,
		}},
	}

	updateTestRef(t, root, "refs/tillr/published/origin/main", c1)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	updateTestRef(t, root, "refs/tillr/published/origin/main", c2)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(stateDir, c1+".json"), []byte(`{"runs":[{"run_id":"r1","workflow":"ci.yml","status":"completed","conclusion":"cancelled"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	runs := readCIRunEvents(t, storePath, "trunk")
	if len(runs) != 1 {
		t.Fatalf("got %d runs, want 1", len(runs))
	}
	if runs[0].Conclusion != "cancelled" || runs[0].SupersededByCommit != c2 {
		t.Fatalf("cancelled run = %+v, want conclusion=cancelled superseded_by_commit=%s", runs[0], c2)
	}
}

const streakProbe = `printf '%s\n' '{"runs":[{"run_id":"r-'"$TILLR_CI_COMMIT"'","workflow":"ci.yml","status":"completed","conclusion":"failure","log":"--- FAIL: TestPersistentBug\nFAIL\tgithub.com/mschulkind-oss/tillr/pkg\t0.10s"}]}'
`

func TestWatcherStreakProbeEscapedLog(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Emulate shells whose echo expands backslash escapes even in quoted JSON.
	probe := writeProbeScript(t, root, "probe.sh", `#!/bin/sh
echo() { printf '%b\n' "$1"; }
`+streakProbe)
	target := settings.CITarget{Name: "trunk", Command: []string{probe}}
	out, err := ciwatch.RunProbe(context.Background(), root, target, strings.Repeat("a", 40))
	if err != nil {
		t.Fatal(err)
	}
	const want = "--- FAIL: TestPersistentBug\nFAIL\tgithub.com/mschulkind-oss/tillr/pkg\t0.10s"
	if len(out.Runs) != 1 || out.Runs[0].Log != want {
		t.Fatalf("got %+v, want one run with log %q", out.Runs, want)
	}
}

func TestWatcher20CommitStreakAndRecurredAfterItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	commits := []string{initTestRepo(t, root)}
	for i := 2; i <= 23; i++ {
		commits = append(commits, commitTestRepo(t, root, fmt.Sprintf("c%d", i)))
	}
	storePath := filepath.Join(root, ".tillr", "state.db")
	s := openWatcherTestStore(t, storePath)

	probe := writeProbeScript(t, root, "probe.sh", "#!/bin/sh\n"+streakProbe)

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:         "trunk",
			PublishedRef: "refs/tillr/published/origin/main",
			Command:      []string{probe},
		}},
	}

	for i := 0; i < 20; i++ {
		updateTestRef(t, root, "refs/tillr/published/origin/main", commits[i])
		now = now.Add(time.Second)
		if _, err := w.Step(ctx, cfg); err != nil {
			t.Fatalf("Step(%d): %v", i, err)
		}
	}

	runs := readCIRunEvents(t, storePath, "trunk")
	if len(runs) != 20 {
		t.Fatalf("got %d runs, want 20", len(runs))
	}
	for i, run := range runs {
		if run.CommitSHA != commits[i] || run.Conclusion != "failure" {
			t.Fatalf("run %d = %+v, want failure for %s", i+1, run, commits[i])
		}
	}
	if runs[0].RepeatOfUnfixed || runs[0].RecurredAfterItem != "" {
		t.Fatalf("commit 1 = %+v, want repeat_of_unfixed=false recurred_after_item=\"\"", runs[0])
	}
	for i := 1; i < 20; i++ {
		if !runs[i].RepeatOfUnfixed || runs[i].RecurredAfterItem != "" {
			t.Fatalf("commit %d = %+v, want repeat_of_unfixed=true recurred_after_item=\"\"", i+1, runs[i])
		}
	}

	sig := runs[0].FailureSignature
	dedupKey := "ci:trunk:ci.yml:" + sig
	landedFixSHA := commits[20] // c21
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', body_ref TEXT, state TEXT NOT NULL DEFAULT 'closed', design_doc TEXT, updated_at INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id, title, state, updated_at) VALUES ('item-fix-1', 'Fix CI', 'in-queue', 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-fix-1'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS request_words (item_id TEXT PRIMARY KEY, words_hash TEXT NOT NULL DEFAULT '', words TEXT NOT NULL DEFAULT '', input_hash TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL, verdict_id TEXT NOT NULL, result TEXT NOT NULL, base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL, trunk_after TEXT NOT NULL, event_seq INTEGER NOT NULL DEFAULT 0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, dedup_key) VALUES ('item-fix-1', 'wh', 'fix', 'ih', ?)`, dedupKey); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES ('land-1', 'item-fix-1', 'run-1', 'v-1', 'landed', 'b', 'h', 'tb', ?, 1)`, landedFixSHA); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("inserting linked item landing: %v", err)
	}

	// Commit 22 (descendant of landedFixSHA) still fails -> repeat_of_unfixed=false, recurred_after_item="item-fix-1".
	updateTestRef(t, root, "refs/tillr/published/origin/main", commits[21])
	now = now.Add(time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	// Commit 23 (descendant of commit 22) still fails -> repeat_of_unfixed=true, recurred_after_item="item-fix-1".
	updateTestRef(t, root, "refs/tillr/published/origin/main", commits[22])
	now = now.Add(time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	runs = readCIRunEvents(t, storePath, "trunk")
	if len(runs) != 22 {
		t.Fatalf("got %d runs, want 22", len(runs))
	}
	c22 := runs[20]
	if c22.RepeatOfUnfixed || c22.RecurredAfterItem != "item-fix-1" {
		t.Fatalf("c22 = %+v, want repeat_of_unfixed=false recurred_after_item=item-fix-1", c22)
	}
	c23 := runs[21]
	if !c23.RepeatOfUnfixed || c23.RecurredAfterItem != "item-fix-1" {
		t.Fatalf("c23 = %+v, want repeat_of_unfixed=true recurred_after_item=item-fix-1", c23)
	}
}

func TestWatcherNonFastForwardForkReleaseRebase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	forkDir := filepath.Join(root, ".forks", "pi")
	if err := os.MkdirAll(forkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := initTestRepo(t, forkDir)
	f1 := commitTestRepo(t, forkDir, "fork-patch-v1")

	// Create a divergent commit f2 on a separate branch from base (non-fast-forward relative to f1).
	cmd := exec.Command("git", "-C", forkDir, "checkout", "-b", "rebased", base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git checkout -b rebased: %v\n%s", err, out)
	}
	f2 := commitTestRepo(t, forkDir, "fork-patch-v2-rebased")

	storePath := filepath.Join(root, ".tillr", "state.db")
	_ = openWatcherTestStore(t, storePath)

	stateDir := t.TempDir()
	probe := writeProbeScript(t, root, "probe.sh", fmt.Sprintf(`#!/bin/sh
f="%s/$TILLR_CI_COMMIT.json"
if [ -f "$f" ]; then
  cat "$f"
else
  echo '{"runs":[{"run_id":"r-'$TILLR_CI_COMMIT'","workflow":"fork-ci.yml","status":"in_progress"}]}'
fi
`, stateDir))

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:                "pi-fork",
			PublishedRef:        "refs/published/patch/pi",
			GitDir:              ".forks/pi",
			DeliveryRef:         "refs/heads/patch/pi",
			Command:             []string{probe},
			PollIntervalSeconds: 10,
		}},
	}

	updateTestRef(t, forkDir, "refs/published/patch/pi", f1)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := w.InFlightCount("pi-fork"); got != 1 {
		t.Fatalf("InFlightCount = %d, want 1", got)
	}

	// Non-fast-forward shift to f2.
	updateTestRef(t, forkDir, "refs/published/patch/pi", f2)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if got := w.InFlightCount("pi-fork"); got != 2 {
		t.Fatalf("InFlightCount after rebase = %d, want 2", got)
	}

	if err := os.WriteFile(filepath.Join(stateDir, f1+".json"), []byte(`{"runs":[{"run_id":"rf1","workflow":"fork-ci.yml","status":"completed","conclusion":"cancelled"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, f2+".json"), []byte(`{"runs":[{"run_id":"rf2","workflow":"fork-ci.yml","status":"completed","conclusion":"success"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * time.Second)
	if _, err := w.Step(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	runs := readCIRunEvents(t, storePath, "pi-fork")
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	if runs[0].CommitSHA != f1 || runs[0].SupersededByCommit != f2 {
		t.Fatalf("f1 event = %+v, want superseded_by_commit=%s", runs[0], f2)
	}
	if runs[1].CommitSHA != f2 || runs[1].Conclusion != "success" {
		t.Fatalf("f2 event = %+v, want conclusion=success", runs[1])
	}
}

func TestWatcherProbeErrorExponentialBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	c1 := initTestRepo(t, root)
	storePath := filepath.Join(root, ".tillr", "state.db")
	_ = openWatcherTestStore(t, storePath)

	modeFile := filepath.Join(root, "mode")
	if err := os.WriteFile(modeFile, []byte("fail"), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := writeProbeScript(t, root, "probe.sh", fmt.Sprintf(`#!/bin/sh
if [ "$(cat %q)" = "fail" ]; then
  echo "network down" >&2
  exit 1
fi
echo '{"runs":[{"run_id":"r1","workflow":"ci.yml","status":"completed","conclusion":"success"}]}'
`, modeFile))

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	w := ciwatch.NewWatcher(root, storePath, func() time.Time { return now })
	cfg := settings.CI{
		Targets: []settings.CITarget{{
			Name:                "trunk",
			PublishedRef:        "refs/tillr/published/origin/main",
			Command:             []string{probe},
			PollIntervalSeconds: 10,
		}},
	}
	updateTestRef(t, root, "refs/tillr/published/origin/main", c1)

	// Error 1 -> backoff 10s.
	d1, err := w.Step(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d1 != 10*time.Second {
		t.Fatalf("backoff 1 = %v, want 10s", d1)
	}

	// Error 2 -> backoff 20s.
	now = now.Add(d1)
	d2, err := w.Step(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d2 != 20*time.Second {
		t.Fatalf("backoff 2 = %v, want 20s", d2)
	}

	// Error 3 -> backoff 40s.
	now = now.Add(d2)
	d3, err := w.Step(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d3 != 40*time.Second {
		t.Fatalf("backoff 3 = %v, want 40s", d3)
	}

	// Only one drain.ci-probe-error transition event should have been recorded.
	if kinds := readProbeEvents(t, storePath, "trunk"); len(kinds) != 1 || kinds[0] != ciwatch.EventCIProbeError {
		t.Fatalf("probe events during errors = %v, want [drain.ci-probe-error]", kinds)
	}

	// Recover -> drain.ci-probe-ok and settle.
	if err := os.WriteFile(modeFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	now = now.Add(d3)
	d4, err := w.Step(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if d4 != 0 {
		t.Fatalf("delay after recovery = %v, want 0", d4)
	}
	if kinds := readProbeEvents(t, storePath, "trunk"); len(kinds) != 2 || kinds[1] != ciwatch.EventCIProbeOK {
		t.Fatalf("probe events after recovery = %v, want [drain.ci-probe-error, drain.ci-probe-ok]", kinds)
	}
}

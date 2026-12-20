package liverun_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

func TestLeaseCapacityOneExclusion(t *testing.T) {
	root := t.TempDir()
	l1, err := liverun.TryAcquireLease(root, "staging-product")
	if err != nil {
		t.Fatalf("first TryAcquireLease: %v", err)
	}
	if _, err := liverun.TryAcquireLease(root, "staging-product"); !errors.Is(err, liverun.ErrLeaseBusy) {
		t.Fatalf("second TryAcquireLease = %v, want ErrLeaseBusy", err)
	}
	// A distinct environment acquires its own lease concurrently.
	other, err := liverun.TryAcquireLease(root, "hardware-rig")
	if err != nil {
		t.Fatalf("distinct env TryAcquireLease: %v", err)
	}
	_ = other.Release()

	if err := l1.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	l2, err := liverun.TryAcquireLease(root, "staging-product")
	if err != nil {
		t.Fatalf("TryAcquireLease after release: %v", err)
	}
	_ = l2.Release()
}

func TestEmptyOwedProofsSleepsWithZeroProcesses(t *testing.T) {
	root := t.TempDir()
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")

	calls := 0
	coord := liverun.NewCoordinator(liverun.Config{
		Root:  root,
		Store: storePath,
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			calls++
			return liverun.RunResult{Outcome: liverun.OutcomePass}
		},
	})
	delay, err := coord.Step(context.Background())
	if err != nil {
		t.Fatalf("Step: %v", err)
	}
	if delay != 0 {
		t.Fatalf("delay = %v, want 0", delay)
	}
	if calls != 0 {
		t.Fatalf("runner calls = %d, want 0 when owed_proofs is empty", calls)
	}
}

func TestCoalescedHappyPathBatching(t *testing.T) {
	root, shas := initTestGitRepo(t, 4) // shas[0]=B0, shas[1..3]=L1..L3
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")

	for i := 1; i <= 3; i++ {
		insertLandedLiveItem(t, storePath, "item-"+string(rune('a'+i-1)), "c2", "product-live-smoke", shas[i], int64(i*10))
	}

	var ranCommits []string
	coord := liverun.NewCoordinator(liverun.Config{
		Root:  root,
		Store: storePath,
		Now:   fixedClock(),
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			ranCommits = append(ranCommits, req.CommitSHA)
			return liverun.RunResult{Outcome: liverun.OutcomePass, RawOutput: "all green"}
		},
	})
	delay, err := coord.Step(context.Background())
	if err != nil {
		t.Fatalf("Step: %v", err)
	}
	if delay != 0 {
		t.Fatalf("delay = %v, want 0", delay)
	}
	if len(ranCommits) != 1 || ranCommits[0] != shas[3] {
		t.Fatalf("ran commits = %v, want single coalesced tip run [%s]", ranCommits, shas[3])
	}

	events := readLiveRunEvents(t, storePath)
	if len(events) != 1 {
		t.Fatalf("drain.live-run count = %d, want 1", len(events))
	}
	if events[0].Result != "pass" || events[0].EvaluatedCommit != shas[3] {
		t.Fatalf("unexpected event: %+v", events[0])
	}
	wantCovered := []string{"item-a", "item-b", "item-c"}
	if !slices.Equal(events[0].CoveredItems, wantCovered) {
		t.Fatalf("covered_items = %v, want %v", events[0].CoveredItems, wantCovered)
	}
}

func TestFailureBisectionLog2K(t *testing.T) {
	// k = 4 items: B0=shas[0], L1..L4=shas[1..4]. Break introduced at L3 (shas[3], item-c).
	root, shas := initTestGitRepo(t, 5)
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")

	items := []string{"item-a", "item-b", "item-c", "item-d"}
	for i, id := range items {
		insertLandedLiveItem(t, storePath, id, "c2", "product-live-smoke", shas[i+1], int64((i+1)*10))
	}

	var ranCommits []string
	coord := liverun.NewCoordinator(liverun.Config{
		Root:  root,
		Store: storePath,
		Now:   fixedClock(),
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			ranCommits = append(ranCommits, req.CommitSHA)
			// shas[0], shas[1], shas[2] pass; shas[3], shas[4] fail.
			if req.CommitSHA == shas[3] || req.CommitSHA == shas[4] {
				return liverun.RunResult{Outcome: liverun.OutcomeFail, ExitCode: 1, RawOutput: "--- FAIL: TestLive"}
			}
			return liverun.RunResult{Outcome: liverun.OutcomePass, RawOutput: "ok"}
		},
	})
	if _, err := coord.Step(context.Background()); err != nil {
		t.Fatalf("Step: %v", err)
	}

	// Expected sequence: tip (shas[4]), baseline B0 (shas[0]), and ceil(log2(4)) = 2 bisection runs.
	if len(ranCommits) != 4 {
		t.Fatalf("ran %d commits (%v), want 4 (tip + B0 + 2 bisection runs)", len(ranCommits), ranCommits)
	}

	events := readLiveRunEvents(t, storePath)
	var passItems []string
	var failItem string
	for _, ev := range events {
		if ev.Result == "pass" {
			passItems = append(passItems, ev.CoveredItems...)
		} else if ev.Result == "fail" {
			failItem = ev.ItemID
		}
	}
	if !slices.Equal(passItems, []string{"item-a", "item-b"}) {
		t.Fatalf("passed items = %v, want [item-a item-b]", passItems)
	}
	if failItem != "item-c" {
		t.Fatalf("convicted item = %q, want item-c", failItem)
	}
}

func TestPreexistingBaselineFailureAttribution(t *testing.T) {
	root, shas := initTestGitRepo(t, 3) // B0=shas[0], L1=shas[1], L2=shas[2]
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")

	insertLandedLiveItem(t, storePath, "item-a", "c2", "product-live-smoke", shas[1], 10)
	insertLandedLiveItem(t, storePath, "item-b", "c2", "product-live-smoke", shas[2], 20)

	coord := liverun.NewCoordinator(liverun.Config{
		Root:  root,
		Store: storePath,
		Now:   fixedClock(),
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			return liverun.RunResult{Outcome: liverun.OutcomeFail, ExitCode: 1, RawOutput: "broken at B0"}
		},
	})
	if _, err := coord.Step(context.Background()); err != nil {
		t.Fatalf("Step: %v", err)
	}

	events := readLiveRunEvents(t, storePath)
	if len(events) != 1 || events[0].Attribution != "pre-existing" || events[0].EvaluatedCommit != shas[0] || events[0].ItemID != "" {
		t.Fatalf("unexpected pre-existing event: %+v", events)
	}
}

func TestSingleOwedItemVerifiedAtItsOwnLanding(t *testing.T) {
	root, shas := initTestGitRepo(t, 3) // L1=shas[1], tip=shas[2]
	storePath := initTestStore(t, root)
	writeLiveCheckReads(t, root, "product-live-smoke", "staging-product", []string{"deploy/"})
	insertLandedLiveItem(t, storePath, "item-a", "c2", "product-live-smoke", shas[1], 10)

	var ran []string
	coord := liverun.NewCoordinator(liverun.Config{
		Root:  root,
		Store: storePath,
		Now:   fixedClock(),
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			ran = append(ran, req.CommitSHA)
			return liverun.RunResult{Outcome: liverun.OutcomeFail, ExitCode: 1, RawOutput: "red at " + req.CommitSHA}
		},
	})
	if _, err := coord.Step(context.Background()); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if len(ran) != 2 || ran[0] != shas[2] || ran[1] != shas[1] {
		t.Fatalf("ran commits = %v, want tip then L1 [%s %s]", ran, shas[2], shas[1])
	}
	events := readLiveRunEvents(t, storePath)
	if len(events) != 1 || events[0].Result != "fail" || events[0].EvaluatedCommit != shas[1] || events[0].ItemID != "item-a" {
		t.Fatalf("unexpected events: %+v", events)
	}
	raw, err := os.ReadFile(filepath.Join(root, events[0].LogPath))
	if err != nil && !filepath.IsAbs(events[0].LogPath) {
		t.Fatal(err)
	}
	if err == nil && !strings.Contains(string(raw), shas[1]) {
		t.Fatalf("log %s is not the L1 run: %q", events[0].LogPath, raw)
	}
}

func TestEnvTempfailBackoffAndRecovery(t *testing.T) {
	root, shas := initTestGitRepo(t, 2) // B0=shas[0], L1=shas[1]
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")
	insertLandedLiveItem(t, storePath, "item-a", "c2", "product-live-smoke", shas[1], 10)

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	outcome := liverun.OutcomeUnavailable
	calls := 0
	coord := liverun.NewCoordinator(liverun.Config{
		Root:  root,
		Store: storePath,
		Now:   func() time.Time { return now },
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			calls++
			if outcome == liverun.OutcomeUnavailable {
				return liverun.RunResult{Outcome: liverun.OutcomeUnavailable, ExitCode: 75, Detail: "EX_TEMPFAIL"}
			}
			if outcome == liverun.OutcomeStalled {
				return liverun.RunResult{Outcome: liverun.OutcomeStalled, ExitCode: 6, Detail: "stalled"}
			}
			return liverun.RunResult{Outcome: liverun.OutcomePass}
		},
	})

	// 1st fault -> 30s backoff, drain.live-env-error emitted.
	delay, err := coord.Step(context.Background())
	if err != nil {
		t.Fatalf("Step 1: %v", err)
	}
	if delay != 30*time.Second {
		t.Fatalf("delay 1 = %v, want 30s", delay)
	}

	// Before 30s elapses, Step does not invoke runner.
	now = now.Add(10 * time.Second)
	delay, _ = coord.Step(context.Background())
	if calls != 1 || delay != 20*time.Second {
		t.Fatalf("expected backoff skip (calls=%d delay=%v)", calls, delay)
	}

	// After 30s, stalled fault -> 60s backoff, still only 1 drain.live-env-error.
	now = now.Add(20 * time.Second)
	outcome = liverun.OutcomeStalled
	delay, _ = coord.Step(context.Background())
	if delay != 60*time.Second || calls != 2 {
		t.Fatalf("delay 2 = %v (calls=%d), want 60s (calls=2)", delay, calls)
	}

	// Advance past 60s, 120s, 240s -> capped at 300s.
	for _, want := range []time.Duration{120 * time.Second, 240 * time.Second, 300 * time.Second, 300 * time.Second} {
		now = now.Add(300 * time.Second)
		delay, _ = coord.Step(context.Background())
		if delay != want {
			t.Fatalf("backoff delay = %v, want %v", delay, want)
		}
	}

	if n := countVerdicts(t, storePath); n != 0 {
		t.Fatalf("verdictCount during faults = %d, want 0", n)
	}

	// Recover!
	now = now.Add(300 * time.Second)
	outcome = liverun.OutcomePass
	delay, err = coord.Step(context.Background())
	if err != nil || delay != 0 {
		t.Fatalf("recovery Step: delay=%v err=%v", delay, err)
	}

	envEvents := readLiveEnvEvents(t, storePath)
	wantKinds := []string{storelog.LiveEnvErrorKind, storelog.LiveEnvOKKind}
	if !slices.Equal(envEvents, wantKinds) {
		t.Fatalf("env events = %v, want %v", envEvents, wantKinds)
	}

	if n := countVerdicts(t, storePath); n != 1 {
		t.Fatalf("verdictCount after recovery pass = %d, want 1", n)
	}
}

func countVerdicts(t *testing.T, storePath string) int {
	t.Helper()
	st, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var n int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'item.verdict'`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLiveRunPassRecordsMechanicalVerdicts(t *testing.T) {
	root, shas := initTestGitRepo(t, 4)
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")
	for i := 1; i <= 3; i++ {
		insertLandedLiveItem(t, storePath, "item-"+string(rune('a'+i-1)), "c2", "product-live-smoke", shas[i], int64(i*10))
	}
	coord := liverun.NewCoordinator(liverun.Config{
		Root: root, Store: storePath, Now: fixedClock(),
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			return liverun.RunResult{Outcome: liverun.OutcomePass, RawOutput: "ok"}
		},
	})
	if _, err := coord.Step(context.Background()); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if n := countVerdicts(t, storePath); n != 3 {
		t.Fatalf("verdicts = %d, want one per covered item (3)", n)
	}
	st, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var done int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM item_criteria WHERE claim_class = 'live-run' AND state = 'done'`).Scan(&done)
	}); err != nil {
		t.Fatal(err)
	}
	if done != 3 {
		t.Fatalf("done live-run criteria = %d, want 3", done)
	}
	var actorKind string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT DISTINCT json_extract(payload, '$.actor_kind') FROM events WHERE kind = 'item.verdict'`).Scan(&actorKind)
	}); err != nil || actorKind != "mechanical" {
		t.Fatalf("actor_kind = %q err=%v, want mechanical", actorKind, err)
	}
}

func TestLiveRunFailRecordsNotDoneAndReopensTheSameItem(t *testing.T) {
	root, shas := initTestGitRepo(t, 2)
	storePath := initTestStore(t, root)
	writeLiveCheck(t, root, "product-live-smoke", "staging-product")
	insertLandedLiveItem(t, storePath, "item-a", "c2", "product-live-smoke", shas[1], 10)
	coord := liverun.NewCoordinator(liverun.Config{
		Root: root, Store: storePath, Now: fixedClock(),
		Runner: func(ctx context.Context, req liverun.RunRequest) liverun.RunResult {
			return liverun.RunResult{Outcome: liverun.OutcomeFail, RawOutput: "red"}
		},
	})
	if _, err := coord.Step(context.Background()); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if n := countVerdicts(t, storePath); n != 1 {
		t.Fatalf("verdicts = %d, want one not-done on a failing run", n)
	}
	st, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var state, criterion, verdict, actor, step, ending, logRef string
	var live int
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-a'`).Scan(&state); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id = 'item-a' AND criterion_id = 'c2'`).Scan(&criterion); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT json_extract(payload, '$.verdict'), json_extract(payload, '$.actor_kind') FROM events WHERE kind = 'item.verdict'`).Scan(&verdict, &actor); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.live-run' AND json_extract(payload, '$.result') = 'fail' AND json_extract(payload, '$.item_id') = 'item-a'`).Scan(&live); err != nil {
			return err
		}
		return r.QueryRow(`SELECT json_extract(payload, '$.step'), json_extract(payload, '$.evidence'), json_extract(payload, '$.checks[0].log_ref') FROM events WHERE kind = 'drain.refusal' AND object_type = 'run' AND object_id = 'run-item-a'`).Scan(&step, &ending, &logRef)
	}); err != nil {
		t.Fatal(err)
	}
	if state != "in-queue" || criterion != "not-done" || verdict != "not-done" || actor != "mechanical" || live != 1 {
		t.Fatalf("state=%q criterion=%q verdict=%q actor=%q fail events=%d, want in-queue not-done not-done mechanical 1", state, criterion, verdict, actor, live)
	}
	if step != "live-run" || !strings.HasPrefix(ending, "live-run:product-live-smoke=") || !strings.HasSuffix(logRef, shas[1]+"-product-live-smoke.log") {
		t.Fatalf("refusal step=%q evidence=%q log_ref=%q", step, ending, logRef)
	}
}

func TestLogScrubbingAnd2MiBBound(t *testing.T) {
	root := t.TempDir()
	raw := strings.Join([]string{
		"Authorization: Bearer super_secret_token_123456",
		"token=ghp_1234567890abcdef1234567890abcdef",
		`{"access_token":"oauth_secret_9999"}`,
		"https://alice:hunter2@example.com/api",
		strings.Repeat("x", int(liverun.MaxLiveLogBytes)+50000),
		"--- FAIL: TestSomething",
	}, "\n")

	logPath, err := liverun.WriteScrubbedLog(root, "staging-product", "abc123", "product-live-smoke", raw)
	if err != nil {
		t.Fatalf("WriteScrubbedLog: %v", err)
	}
	wantSuffix := filepath.Join(".tillr", "loop", "live-logs", "staging-product", "abc123-product-live-smoke.log")
	if !strings.HasSuffix(logPath, wantSuffix) {
		t.Fatalf("logPath = %q, want suffix %q", logPath, wantSuffix)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) > liverun.MaxLiveLogBytes {
		t.Fatalf("log size = %d, exceeds 2 MiB (%d)", len(data), liverun.MaxLiveLogBytes)
	}
	text := string(data)
	for _, secret := range []string{"super_secret_token_123456", "ghp_1234567890abcdef1234567890abcdef", "oauth_secret_9999", "hunter2"} {
		if strings.Contains(text, secret) {
			t.Fatalf("scrubbed log still contains secret %q", secret)
		}
	}
	if !strings.Contains(text, "--- FAIL: TestSomething") {
		t.Fatalf("bounded log lost failure marker")
	}
}

func fixedClock() func() time.Time {
	t := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return t }
}

func initTestGitRepo(t *testing.T, commits int) (string, []string) {
	t.Helper()
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init")
	var shas []string
	for i := 0; i < commits; i++ {
		f := filepath.Join(root, "file.txt")
		if err := os.WriteFile(f, []byte{byte('a' + i), '\n'}, 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "file.txt")
		run("commit", "-m", "commit")
		shas = append(shas, run("rev-parse", "HEAD"))
	}
	return root, shas
}

func initTestStore(t *testing.T, root string) string {
	t.Helper()
	storePath := filepath.Join(root, ".tillr", "state.db")
	st, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		stmts := []string{
			`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, updated_at INTEGER NOT NULL DEFAULT 0)`,
			`CREATE TABLE IF NOT EXISTS item_criteria (item_id TEXT NOT NULL, criterion_id TEXT NOT NULL, text TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'open', claim_class TEXT NOT NULL DEFAULT 'verification-only', live_check TEXT NOT NULL DEFAULT '', PRIMARY KEY(item_id, criterion_id))`,
			`CREATE TABLE IF NOT EXISTS landings (event_seq INTEGER PRIMARY KEY, item_id TEXT NOT NULL, result TEXT NOT NULL, trunk_after TEXT NOT NULL)`,
		}
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		var hasLiveCheck bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_criteria') WHERE name = 'live_check')`).Scan(&hasLiveCheck); err != nil {
			return err
		}
		if !hasLiveCheck {
			if _, err := tx.Exec(`ALTER TABLE item_criteria ADD COLUMN live_check TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return storePath
}

func writeLiveCheck(t *testing.T, root, id, env string) {
	t.Helper()
	writeLiveCheckReads(t, root, id, env, nil)
}

func writeLiveCheckReads(t *testing.T, root, id, env string, reads []string) {
	t.Helper()
	dir := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"id":          id,
		"label":       id,
		"scope":       "tree",
		"tier":        "live",
		"environment": env,
		"timeout_ms":  60000,
		"command":     []string{"true"},
		"reads":       reads,
	})
	if err := os.WriteFile(filepath.Join(dir, id+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func insertLandedLiveItem(t *testing.T, storePath, itemID, critID, liveCheck, landedSHA string, seq int64) {
	t.Helper()
	st, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1000)`, itemID, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check) VALUES (?, ?, 'live proof', 'open', 'live-run', ?)`, itemID, critID, liveCheck); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES (?, ?, ?, ?, 'landed', 'base', 'head', 'before', ?, ?)`, "land-"+itemID, itemID, "run-"+itemID, "verd-"+itemID, landedSHA, seq); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func readLiveRunEvents(t *testing.T, storePath string) []storelog.LiveRunPayload {
	t.Helper()
	st, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out []storelog.LiveRunPayload
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? ORDER BY seq`, storelog.LiveRunKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p storelog.LiveRunPayload
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func readLiveEnvEvents(t *testing.T, storePath string) []string {
	t.Helper()
	st, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out []string
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind FROM events WHERE kind IN (?, ?) ORDER BY seq`, storelog.LiveEnvErrorKind, storelog.LiveEnvOKKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return err
			}
			out = append(out, k)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadOwedProofsOrdersCriteriaNaturally(t *testing.T) {
	root := t.TempDir()
	storePath := initTestStore(t, root)
	st, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES ('item-a', 'item-a', 'in-queue', 1000)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = 'item-a'`); err != nil {
			return err
		}
		// Insert out of order so the result cannot depend on insertion order.
		for _, critID := range []string{"c16", "c1", "c10", "c2"} {
			if _, err := tx.Exec(`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class, live_check) VALUES ('item-a', ?, 'live proof', 'open', 'live-run', 'tools/gate/checks/live.json')`, critID); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES ('land-item-a', 'item-a', 'run-item-a', 'verd-item-a', 'landed', 'base', 'head', 'before', 'sha-a', 5)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	owed, err := liverun.ReadOwedProofs(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range owed {
		if o.ItemID != "item-a" {
			t.Fatalf("unexpected owed item %+v", o)
		}
		got = append(got, o.CriterionID)
	}
	want := []string{"c1", "c2", "c10", "c16"}
	if !slices.Equal(got, want) {
		t.Fatalf("owed criteria order = %v, want %v", got, want)
	}
}

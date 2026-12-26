package invariants

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/store"
)

var epoch = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func newStore(t *testing.T, stmts ...string) string {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seeding: %v", err)
	}
	return path
}

func seedItem(id, state string, updated time.Time) string {
	if state == "in-queue" || state == "not-started" {
		return "INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "', 't', '" + state + "', " + itoa(updated.UnixMilli()) + ")"
	}
	if state == "in-progress" {
		return "DROP TRIGGER IF EXISTS items_sm_insert; DROP TRIGGER IF EXISTS items_sm_update; DROP TRIGGER IF EXISTS items_sm_delete; INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "', 't', '" + state + "', " + itoa(updated.UnixMilli()) + ")"
	}
	return "INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "', 't', 'in-queue', " + itoa(updated.UnixMilli()) + "); UPDATE items SET state = '" + state + "' WHERE item_id = '" + id + "'"
}

func itoa(n int64) string { return fmtInt(n) }

func fmtInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func check(t *testing.T, env Env) []Violation {
	t.Helper()
	env.Now = epoch
	got, err := Check(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func kinds(vs []Violation) string {
	var k []string
	for _, v := range vs {
		k = append(k, v.Kind+":"+v.Subject)
	}
	return strings.Join(k, "|")
}

func TestInvariantDefectRunNotLive(t *testing.T) {
	t.Parallel()
	old := epoch.Add(-time.Hour)
	path := newStore(t,
		seedItem("item-dead", "in-progress", old),
		seedItem("item-live", "in-progress", old),
		seedItem("item-ended", "in-progress", old),
		`INSERT INTO events (ts, kind, payload) VALUES (1, 'run.allocate', '{"run_id":"r-dead","item_id":"item-dead"}')`,
		`INSERT INTO events (ts, kind, payload) VALUES (2, 'run.allocate', '{"run_id":"r-live","item_id":"item-live"}')`,
		`INSERT INTO events (ts, kind, payload) VALUES (3, 'run.allocate', '{"run_id":"r-ended","item_id":"item-ended"}')`,
		`INSERT INTO lanes (lane_id, state, run_id, leased_until) VALUES ('lane-1','leased','r-live', `+fmtInt(epoch.Add(time.Hour).UnixMilli())+`), ('lane-2','leased','r-dead', `+fmtInt(epoch.Add(-time.Minute).UnixMilli())+`)`,
		`INSERT INTO runs (run_id, item_id, lane_id, backend, state, started_at, finished_at) VALUES ('r-ended','item-ended','lane-3','b','exited',1,2)`,
	)
	got := check(t, Env{Store: path})
	if kinds(got) != "run-not-live:r-dead" {
		t.Fatalf("violations = %s, want only the dead run", kinds(got))
	}
	if got[0].Stalled[0] != "item-dead" || !strings.Contains(got[0].Observed, "r-dead") {
		t.Fatalf("violation = %+v", got[0])
	}
}

func TestInvariantDefectBlockedCycle(t *testing.T) {
	t.Parallel()
	old := epoch.Add(-time.Hour)
	path := newStore(t,
		seedItem("item-a", "in-queue", old), seedItem("item-b", "blocked", old), seedItem("item-c", "in-queue", old), seedItem("item-d", "landed", old),
		`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-a','item-b','blocked_by'),('item-b','item-a','blocked_by'),('item-c','item-a','blocked_by'),('item-d','item-c','blocked_by'),('item-a','item-d','blocked_by')`,
	)
	got := check(t, Env{Store: path})
	if kinds(got) != "blocked-cycle:item-a,item-b" {
		t.Fatalf("violations = %s, want the one cycle of a and b", kinds(got))
	}
}

func TestInvariantDefectIdleLane(t *testing.T) {
	t.Parallel()
	old := epoch.Add(-time.Hour)
	seed := []string{
		seedItem("item-ready", "in-queue", old), seedItem("item-held", "in-queue", old), seedItem("item-fresh", "in-queue", epoch), seedItem("item-wait", "in-queue", old), seedItem("item-blocker", "in-progress", old),
		`INSERT INTO item_edges (item_id, blocked_by, kind) VALUES ('item-wait','item-blocker','blocked_by')`,
		`INSERT INTO lanes (lane_id, state) VALUES ('lane-1','idle')`,
	}
	path := newStore(t, seed...)
	got := check(t, Env{Store: path, Held: map[string]bool{"item-held": true}, Offered: map[string]bool{"item-ready": true, "item-held": true}})
	if kinds(got) != "idle-lane:item-ready" {
		t.Fatalf("violations = %s, want only the unheld ready item", kinds(got))
	}
	if got := check(t, Env{Store: path}); len(got) != 0 {
		t.Fatalf("an item never offered a lane is not idle: %s", kinds(got))
	}
	leased := newStore(t, append(seed, `UPDATE lanes SET state='leased', run_id='r'`)...)
	if got := check(t, Env{Store: leased}); len(got) != 0 {
		t.Fatalf("a leased lane is not idle: %s", kinds(got))
	}
}

func TestInvariantDefectWorktreesAndLocks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	present := filepath.Join(root, "lanes", "item-b", "worktree")
	missing := filepath.Join(root, "lanes", "item-a", "worktree")
	initializing := filepath.Join(root, "lanes", "item-c", "worktree")
	outside := filepath.Join(t.TempDir(), "gone")
	if err := mkdirAll(present, initializing); err != nil {
		t.Fatal(err)
	}
	porcelain := strings.Join([]string{
		"worktree " + root, "HEAD abc", "",
		"worktree " + missing, "HEAD abc", "locked claimed by process 999999", "",
		"worktree " + present, "HEAD abc", "locked claimed by process 4242", "",
		"worktree " + initializing, "HEAD abc", "locked initializing", "",
		"worktree " + outside, "HEAD abc", "",
	}, "\n")
	env := Env{
		Root: root, Owned: []string{filepath.Join(root, "lanes")},
		Git:      func(context.Context, string, ...string) (string, error) { return porcelain, nil },
		PidAlive: func(pid int) bool { return pid == 4242 },
		Holders:  func(...string) ([]int, error) { return nil, nil },
	}
	got := check(t, env)
	want := "lock-dead-holder:" + missing + "|lock-dead-holder:" + initializing + "|worktree-missing:" + missing
	if kinds(got) != want {
		t.Fatalf("violations = %s\nwant %s", kinds(got), want)
	}
	for _, v := range got {
		if v.Subject == missing && v.Stalled[0] != "item-a" {
			t.Fatalf("stalled = %v", v.Stalled)
		}
	}
	env.Holders = func(...string) ([]int, error) { return []int{7}, nil }
	if got := check(t, env); strings.Contains(kinds(got), initializing) {
		t.Fatalf("a held initializing lock is not dead: %s", kinds(got))
	}
}

func TestInvariantDefectFileDeduplicatesAndWires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old := epoch.Add(-time.Hour)
	path := newStore(t, seedItem("item-a", "in-progress", old), seedItem("item-b", "landed", old))
	f := Filing{Store: path, Prefix: "defect-", RepairKind: cutoffadmission.RepairDefect, Rank: "000", Seat: "build", Utility: "drain", Version: "0", Now: epoch}
	v := Violation{Kind: KindRunDead, Subject: "r1", Observed: "seen", Stalled: []string{"item-a", "item-b", "item-gone"}}
	first, err := File(ctx, f, []Violation{v})
	if err != nil || len(first) != 1 || !first[0].Created || len(first[0].Waiting) != 1 || first[0].Waiting[0] != "item-a" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	second, err := File(ctx, f, []Violation{v})
	if err != nil || second[0].Created || second[0].ItemID != first[0].ItemID || len(second[0].Waiting) != 0 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if !strings.HasPrefix(first[0].ItemID, "defect-") || len(first[0].ItemID) != len("defect-")+12 {
		t.Fatalf("id = %s", first[0].ItemID)
	}
}

func TestInvariantDefectForUnmappedSeatDoesNotBlockItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old := epoch.Add(-time.Hour)
	path := newStore(t, seedItem("item-a", "in-queue", old))
	f := Filing{Store: path, Prefix: "defect-", RepairKind: cutoffadmission.RepairDefect, Rank: "000", Seat: "build", Utility: "drain", Version: "0", Now: epoch,
		SeatMapped: func(string) bool { return false }}
	v := Violation{Kind: KindIdleLane, Subject: "item-a", Observed: "seen", Stalled: []string{"item-a"}}
	got, err := File(ctx, f, []Violation{v})
	if err != nil || len(got) != 1 || !got[0].Created || len(got[0].Waiting) != 0 {
		t.Fatalf("filed = %+v, %v: want the defect filed and no item waiting", got, err)
	}
}

func mkdirAll(paths ...string) error {
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	return nil
}

func makeTillrSourceRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "tools", "tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func readAlerts(t *testing.T, storePath string) (alerts []AlertPayload, cleared []AlertClearedPayload) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT kind, payload FROM events WHERE kind IN (?, ?) ORDER BY seq`, AlertKind, AlertClearedKind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var raw []byte
			if err := rows.Scan(&k, &raw); err != nil {
				return err
			}
			if k == AlertKind {
				var p AlertPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				alerts = append(alerts, p)
			} else {
				var p AlertClearedPayload
				if err := json.Unmarshal(raw, &p); err != nil {
					return err
				}
				cleared = append(cleared, p)
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return alerts, cleared
}

func countDefectsAndEdges(t *testing.T, storePath string) (defects, edges int) {
	t.Helper()
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*) FROM item_edges WHERE blocked_by LIKE 'defect-%'`).Scan(&edges)
	}); err != nil {
		t.Fatal(err)
	}
	return defects, edges
}

func TestInvariantAlertTransientSuppressionAcrossPass(t *testing.T) {
	t.Parallel()
	old := epoch.Add(-time.Hour)
	root := t.TempDir()
	laneRoot := filepath.Join(root, "lanes")
	collectedWT := filepath.Join(laneRoot, "item-landed", "worktree")
	activeWT := filepath.Join(laneRoot, "item-active", "worktree")
	initWT := filepath.Join(laneRoot, "item-init", "worktree")
	if err := mkdirAll(initWT); err != nil {
		t.Fatal(err)
	}
	storePath := newStore(t,
		seedItem("item-landed", "landed", old),
		seedItem("item-active", "in-queue", old),
		seedItem("item-dead", "in-progress", old),
		`INSERT INTO events (ts, kind, payload) VALUES (1, 'run.allocate', '{"run_id":"r-dead","item_id":"item-dead"}')`,
	)
	porcelain := strings.Join([]string{
		"worktree " + root, "HEAD abc", "",
		"worktree " + collectedWT, "HEAD abc", "",
		"worktree " + activeWT, "HEAD abc", "",
		"worktree " + initWT, "HEAD abc", "locked initializing", "",
	}, "\n")
	env := Env{
		Root: root, LaneRoot: laneRoot, Owned: []string{laneRoot}, Store: storePath, Now: epoch, Startup: true,
		Git:     func(context.Context, string, ...string) (string, error) { return porcelain, nil },
		Holders: func(...string) ([]int, error) { return nil, nil },
	}
	vs, err := Check(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	var tracker Tracker
	// Pass 0 (startup): activeWT is non-transient and acts immediately; collectedWT, initWT,
	// and startup r-dead are transient and suppressed on first sight.
	first := tracker.Filter(vs)
	if kinds(first) != "worktree-missing:"+activeWT {
		t.Fatalf("pass 0 = %s, want only non-transient activeWT", kinds(first))
	}
	// Still pass 0: transient violations remain suppressed until a full pass completes.
	again := tracker.Filter(vs)
	if kinds(again) != "worktree-missing:"+activeWT {
		t.Fatalf("pass 0 repeat = %s, want only activeWT", kinds(again))
	}
	// Advance pass: persistent transients now act.
	tracker.AdvancePass()
	second := tracker.Filter(vs)
	want := "lock-dead-holder:" + initWT + "|run-not-live:r-dead|worktree-missing:" + activeWT + "|worktree-missing:" + collectedWT
	if kinds(second) != want {
		t.Fatalf("pass 1 = %s\nwant %s", kinds(second), want)
	}
}

func TestInvariantAlertRoutingConsumerVsTillrSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	old := epoch.Add(-time.Hour)

	allKinds := []Violation{
		{Kind: KindWorktreeMissing, Subject: "/repo/.tillr/lanes/item-a/worktree", Observed: "absent", Stalled: []string{"item-a"}},
		{Kind: KindLockDead, Subject: "/repo/.tillr/lanes/item-b/worktree", Observed: "locked by dead pid", Stalled: []string{"item-b"}},
		{Kind: KindBlockedCycle, Subject: "item-c,item-d", Observed: "blocked_by edges lead around to themselves: item-c blocked_by item-d; item-d blocked_by item-c", Stalled: []string{"item-c", "item-d"}},
		{Kind: KindRunDead, Subject: "r-dead", Observed: "dead run", Stalled: []string{"item-e"}},
		{Kind: KindIdleLane, Subject: "item-f", Observed: "idle lane", Stalled: []string{"item-f"}},
	}

	// 1. Consumer repo: all 5 check kinds + closed-store emit alerts, zero defects, zero edges.
	consumerRoot := t.TempDir()
	consumerStore := newStore(t,
		seedItem("item-a", "in-queue", old),
		seedItem("item-b", "in-queue", old),
		seedItem("item-c", "blocked", old),
		seedItem("item-d", "blocked", old),
		seedItem("item-e", "in-progress", old),
		seedItem("item-f", "in-queue", old),
	)
	filing := Filing{Store: consumerStore, Prefix: "defect-", RepairKind: cutoffadmission.RepairDefect, Rank: "000", Seat: "build", Utility: "drain", Version: "0", Now: epoch}
	if _, err := Route(ctx, Routing{Root: consumerRoot, Filing: filing, ManagedKinds: CheckKinds}, allKinds); err != nil {
		t.Fatal(err)
	}
	// Re-running deduplicates alerts.
	if _, err := Route(ctx, Routing{Root: consumerRoot, Filing: filing, ManagedKinds: CheckKinds}, allKinds); err != nil {
		t.Fatal(err)
	}
	if _, err := Route(ctx, Routing{Root: consumerRoot, Filing: filing, ManagedKinds: []string{KindClosedStore}}, []Violation{{Kind: KindClosedStore, Subject: consumerStore, Observed: "closed"}}); err != nil {
		t.Fatal(err)
	}
	defects, edges := countDefectsAndEdges(t, consumerStore)
	if defects != 0 || edges != 0 {
		t.Fatalf("consumer repo filed %d defects and %d edges, want 0/0", defects, edges)
	}
	alerts, cleared := readAlerts(t, consumerStore)
	if len(alerts) != 6 || len(cleared) != 0 {
		t.Fatalf("consumer alerts=%d cleared=%d, want 6/0", len(alerts), len(cleared))
	}
	for _, a := range alerts {
		if a.Remedy == "" {
			t.Fatalf("alert %+v missing remedy", a)
		}
	}
	// Clearing check kinds leaves closed-store alert untouched and emits 5 cleared events.
	if _, err := Route(ctx, Routing{Root: consumerRoot, Filing: filing, ManagedKinds: CheckKinds}, nil); err != nil {
		t.Fatal(err)
	}
	_, cleared = readAlerts(t, consumerStore)
	if len(cleared) != 5 {
		t.Fatalf("cleared = %d, want 5", len(cleared))
	}

	// 2. Tillr-source repo: worktree-missing, lock-dead-holder, blocked-cycle alert only;
	// run-not-live and idle-lane file defects + blocked_by; closed-store does both with 0 waiters.
	tillrRoot := makeTillrSourceRoot(t)
	tillrStore := newStore(t,
		seedItem("item-a", "in-queue", old),
		seedItem("item-b", "in-queue", old),
		seedItem("item-c", "blocked", old),
		seedItem("item-d", "blocked", old),
		seedItem("item-e", "in-progress", old),
		seedItem("item-f", "in-queue", old),
	)
	tillrFiling := Filing{Store: tillrStore, Prefix: "defect-", RepairKind: cutoffadmission.RepairDefect, Rank: "000", Seat: "build", Utility: "drain", Version: "0", Now: epoch}
	if _, err := Route(ctx, Routing{Root: tillrRoot, Filing: tillrFiling, ManagedKinds: CheckKinds}, allKinds); err != nil {
		t.Fatal(err)
	}
	if _, err := Route(ctx, Routing{Root: tillrRoot, Filing: tillrFiling, ManagedKinds: []string{KindClosedStore}}, []Violation{{Kind: KindClosedStore, Subject: tillrStore, Observed: "closed"}}); err != nil {
		t.Fatal(err)
	}
	defects, edges = countDefectsAndEdges(t, tillrStore)
	if defects != 3 || edges != 2 {
		t.Fatalf("tillr-source defects=%d edges=%d, want 3 defects (run-not-live, idle-lane, closed-store) and 2 edges", defects, edges)
	}
	alerts, _ = readAlerts(t, tillrStore)
	if len(alerts) != 4 {
		t.Fatalf("tillr-source alerts=%d, want 4 (worktree-missing, lock-dead-holder, blocked-cycle, closed-store)", len(alerts))
	}
}

func TestRepairStartupDeadWorktreeLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	laneRoot := filepath.Join(root, "lanes")
	deadMissing := filepath.Join(laneRoot, "item-dead", "worktree")
	liveMissing := filepath.Join(laneRoot, "item-live", "worktree")
	foreignMissing := filepath.Join(laneRoot, "item-foreign", "worktree")
	emptyLockMissing := filepath.Join(laneRoot, "item-empty", "worktree")
	deadPresent := filepath.Join(laneRoot, "item-present", "worktree")
	outsideMissing := filepath.Join(t.TempDir(), "outside")
	if err := mkdirAll(deadPresent); err != nil {
		t.Fatal(err)
	}
	porcelain := strings.Join([]string{
		"worktree " + root, "HEAD abc", "",
		"worktree " + deadMissing, "HEAD abc", "locked claimed by process 999999", "",
		"worktree " + liveMissing, "HEAD abc", "locked claimed by process 4242", "",
		"worktree " + foreignMissing, "HEAD abc", "locked external-tool", "",
		"worktree " + emptyLockMissing, "HEAD abc", "locked", "",
		"worktree " + deadPresent, "HEAD abc", "locked claimed by process 999999", "",
		"worktree " + outsideMissing, "HEAD abc", "locked claimed by process 999999", "",
	}, "\n")
	var calls []string
	var lockCalls int
	repaired, err := RepairStartupDeadWorktreeLocks(ctx, RepairEnv{
		Root:  root,
		Owned: []string{laneRoot},
		Git: func(_ context.Context, _ string, args ...string) (string, error) {
			if len(args) >= 2 && args[0] == "worktree" && args[1] == "list" {
				return porcelain, nil
			}
			calls = append(calls, strings.Join(args, " "))
			return "", nil
		},
		WithLock: func(_ context.Context, _ string, fn func() error) error {
			lockCalls++
			return fn()
		},
		PidAlive: func(pid int) bool { return pid == 4242 },
	})
	if err != nil {
		t.Fatal(err)
	}
	if lockCalls != 1 {
		t.Fatalf("lockCalls = %d, want 1", lockCalls)
	}
	if len(repaired) != 1 || repaired[0].Path != deadMissing || repaired[0].PID != 999999 || repaired[0].ItemID != "item-dead" {
		t.Fatalf("repaired = %+v, want only %s", repaired, deadMissing)
	}
	wantCalls := []string{
		"worktree unlock " + deadMissing,
		"worktree remove --force " + deadMissing,
	}
	if strings.Join(calls, "|") != strings.Join(wantCalls, "|") {
		t.Fatalf("git calls = %v, want %v", calls, wantCalls)
	}
}

func TestInvariantDefectScratchWorktreesNotMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	laneRoot := filepath.Join(root, "lanes")
	scratchWT := filepath.Join(laneRoot, "item-a", "scratch", "run-1", "worktrees", "tmp-1")
	itemsScratchWT := filepath.Join(root, "items", "item-b", "scratch", "run-2", "worktrees", "tmp-2")
	realMissing := filepath.Join(laneRoot, "item-c", "worktree")
	porcelain := strings.Join([]string{
		"worktree " + root, "HEAD abc", "",
		"worktree " + scratchWT, "HEAD abc", "",
		"worktree " + itemsScratchWT, "HEAD abc", "",
		"worktree " + realMissing, "HEAD abc", "",
	}, "\n")
	env := Env{
		Root: root, Owned: []string{laneRoot, filepath.Join(root, "items")},
		Git: func(context.Context, string, ...string) (string, error) { return porcelain, nil },
	}
	got := check(t, env)
	if want := "worktree-missing:" + realMissing; kinds(got) != want {
		t.Fatalf("violations = %s\nwant %s", kinds(got), want)
	}
}

package invariants

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-run/run"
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
	return "INSERT INTO items (item_id, title, state, updated_at) VALUES ('" + id + "', 't', '" + state + "', " + itoa(updated.UnixMilli()) + ")"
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
	ctx := context.Background()
	old := epoch.Add(-time.Hour)
	path := newStore(t, seedItem("item-a", "in-progress", old), seedItem("item-b", "landed", old))
	f := Filing{Store: path, Prefix: "defect-", Rank: "000", Seat: "build", Utility: "drain", Version: "0", Now: epoch}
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
	ctx := context.Background()
	old := epoch.Add(-time.Hour)
	path := newStore(t, seedItem("item-a", "in-queue", old))
	f := Filing{Store: path, Prefix: "defect-", Rank: "000", Seat: "build", Utility: "drain", Version: "0", Now: epoch,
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

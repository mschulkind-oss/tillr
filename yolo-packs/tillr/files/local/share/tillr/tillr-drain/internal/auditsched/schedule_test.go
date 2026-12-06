package auditsched

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

func init() {
	_ = event.Register("land.landing", "test")
}

func openTestStore(t *testing.T) (string, *store.Store) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return dbPath, s
}

func setupTestRepoWithRealConfig(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	const cfgJSON = `{
  "version": 1,
  "id": "bug-class-audit",
  "kind": "meta-loop",
  "charters": ["*"],
  "trigger": {
    "type": "schedule",
    "interval": "24h",
    "every_landings": 50
  },
  "prose": {
    "summary": "Test bug-class-audit config",
    "instructions": "Inspect clusters."
  },
  "mechanical": {
    "preconditions": [
      {"id": "store-readable", "check": "store.accessible"},
      {"id": "charter-match", "check": "charter.matches"}
    ],
    "evidence_required": [
      {"kind": "cluster_scan", "fields": ["window_start", "window_end", "total_spend_usd", "total_attempts", "clusters"]}
    ],
    "postconditions": [
      {"id": "cluster-scan-recorded", "predicate": "evidence.cluster_scan.present"},
      {"id": "flagged-clusters-briefed", "predicate": "briefs.covered_for_flagged_clusters"},
      {"id": "briefs-structured", "predicate": "briefs.valid"}
    ],
    "on_violation": "refuse-close"
  }
}`
	dstDir := filepath.Join(root, "config", "tillr", "loops")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dstDir, err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "bug-class-audit.json"), []byte(cfgJSON), 0o644); err != nil {
		t.Fatalf("writing config: %v", err)
	}
	return root
}

func ensureLandingsTable(t *testing.T, s *store.Store) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS landings (
			landing_id TEXT PRIMARY KEY,
			item_id TEXT NOT NULL,
			run_id TEXT NOT NULL,
			verdict_id TEXT NOT NULL,
			result TEXT NOT NULL,
			base_sha TEXT NOT NULL,
			head_sha TEXT NOT NULL,
			trunk_before TEXT NOT NULL,
			trunk_after TEXT NOT NULL,
			event_seq INTEGER NOT NULL DEFAULT 0
		)`)
		return err
	})
	if err != nil {
		t.Fatalf("creating landings table: %v", err)
	}
}

func insertLandings(t *testing.T, s *store.Store, count int, prefix string, at time.Time) {
	t.Helper()
	ensureLandingsTable(t, s)
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for i := range count {
			id := fmt.Sprintf("%s-%d", prefix, i)
			seq, err := tx.Append(event.Event{
				At:         at.Add(time.Duration(i) * time.Millisecond),
				Kind:       "land.landing",
				ObjectType: "landing",
				ObjectID:   &id,
			})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
				 VALUES (?, 'item-1', 'run-1', 'v-1', 'landed', 'base', 'head', 'tb', 'ta', ?)`,
				id, seq,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("inserting landings: %v", err)
	}
}

func countClosedCycles(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM audit_cycles WHERE loop_id = ? AND state = ?`, DefaultLoopID, loops.CycleStateClosed).Scan(&n)
	}); err != nil {
		t.Fatalf("counting closed cycles: %v", err)
	}
	return n
}

func TestTimeIntervalTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := setupTestRepoWithRealConfig(t)
	dbPath, s := openTestStore(t)

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sched := New(root, dbPath, func() time.Time { return now })

	// No closed cycle yet -> triggers immediately via interval.
	res, err := sched.Step(ctx)
	if err != nil {
		t.Fatalf("first Step: %v", err)
	}
	if !res.Ran || res.TriggerReason != "interval" {
		t.Fatalf("first Step = %+v, want Ran=true TriggerReason=interval", res)
	}
	if res.CycleID == "" {
		t.Fatalf("expected non-empty CycleID")
	}
	if got := countClosedCycles(t, s); got != 1 {
		t.Fatalf("closed cycles = %d, want 1", got)
	}

	// Advance 24h -> triggers again via interval.
	now = now.Add(24 * time.Hour)
	res2, err := sched.Step(ctx)
	if err != nil {
		t.Fatalf("second Step: %v", err)
	}
	if !res2.Ran || res2.TriggerReason != "interval" {
		t.Fatalf("second Step = %+v, want Ran=true TriggerReason=interval", res2)
	}
	if res2.CycleID == res.CycleID {
		t.Fatalf("expected new CycleID, got same %q", res2.CycleID)
	}
	if got := countClosedCycles(t, s); got != 2 {
		t.Fatalf("closed cycles = %d, want 2", got)
	}
}

func TestLandingCountTrigger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := setupTestRepoWithRealConfig(t)
	dbPath, s := openTestStore(t)

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sched := New(root, dbPath, func() time.Time { return now })

	// Insert 10 landings before the first cycle; they should not count toward the next cycle.
	insertLandings(t, s, 10, "before", now.Add(-10*time.Minute))

	res, err := sched.Step(ctx)
	if err != nil {
		t.Fatalf("initial Step: %v", err)
	}
	if !res.Ran {
		t.Fatalf("expected initial Step to run: %+v", res)
	}

	// 1 hour later (< 24h) with 49 landings after the closed cycle -> no-op skip.
	now = now.Add(time.Hour)
	insertLandings(t, s, 49, "after", now.Add(-30*time.Minute))
	skipRes, err := sched.Step(ctx)
	if err != nil {
		t.Fatalf("Step at 49 landings: %v", err)
	}
	if skipRes.Ran || skipRes.SkipReason != "threshold-not-elapsed" {
		t.Fatalf("Step at 49 landings = %+v, want threshold-not-elapsed skip", skipRes)
	}

	// 50th landing after the closed cycle -> triggers via every_landings.
	insertLandings(t, s, 1, "after50", now.Add(-time.Second))
	trigRes, err := sched.Step(ctx)
	if err != nil {
		t.Fatalf("Step at 50 landings: %v", err)
	}
	if !trigRes.Ran || trigRes.TriggerReason != "every_landings" {
		t.Fatalf("Step at 50 landings = %+v, want Ran=true TriggerReason=every_landings", trigRes)
	}
	if got := countClosedCycles(t, s); got != 2 {
		t.Fatalf("closed cycles = %d, want 2", got)
	}
}

func TestNoOpSkipWhenNeitherThresholdElapsed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := setupTestRepoWithRealConfig(t)
	dbPath, s := openTestStore(t)

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	calls := 0
	sched := New(root, dbPath, func() time.Time { return now }, WithRunFunc(func(ctx context.Context, st *store.Store, cfg loops.Config, input *loops.ScanInput, actor string, ts time.Time) (loops.AuditRunResult, error) {
		calls++
		return loops.RunBugClassAudit(ctx, st, cfg, input, actor, ts)
	}))

	if _, err := sched.Step(ctx); err != nil {
		t.Fatalf("initial Step: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}

	// 23h59m later and 12 landings -> neither threshold elapsed.
	now = now.Add(23*time.Hour + 59*time.Minute)
	insertLandings(t, s, 12, "sub", now.Add(-5*time.Minute))

	res, err := sched.Step(ctx)
	if err != nil {
		t.Fatalf("second Step: %v", err)
	}
	if res.Ran {
		t.Fatalf("expected no-op skip, got Ran=true: %+v", res)
	}
	if res.SkipReason != "threshold-not-elapsed" {
		t.Fatalf("SkipReason = %q, want threshold-not-elapsed", res.SkipReason)
	}
	if res.NextDelay != time.Minute {
		t.Fatalf("NextDelay = %v, want 1m0s", res.NextDelay)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (idempotent skip)", calls)
	}

	// Missing config file also skips cleanly without error.
	missingSched := New(t.TempDir(), dbPath, func() time.Time { return now })
	missingRes, err := missingSched.Step(ctx)
	if err != nil {
		t.Fatalf("missing config Step: %v", err)
	}
	if missingRes.Ran || missingRes.SkipReason != "config-missing" {
		t.Fatalf("missing config Step = %+v, want config-missing skip", missingRes)
	}
}

func TestNonBlockingErrorHandling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := setupTestRepoWithRealConfig(t)
	dbPath, _ := openTestStore(t)

	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sentinel := errors.New("audit failure")
	sched := New(root, dbPath, func() time.Time { return now }, WithRunFunc(func(context.Context, *store.Store, loops.Config, *loops.ScanInput, string, time.Time) (loops.AuditRunResult, error) {
		return loops.AuditRunResult{}, sentinel
	}))

	res, err := sched.Step(ctx)
	if !errors.Is(err, sentinel) {
		t.Fatalf("Step error = %v, want %v", err, sentinel)
	}
	if res.Ran {
		t.Fatalf("expected Ran=false on error")
	}
	if res.NextDelay != DefaultRetryDelay {
		t.Fatalf("NextDelay = %v, want %v", res.NextDelay, DefaultRetryDelay)
	}

	// Invalid JSON config also returns a non-blocking retry delay instead of panicking.
	badRoot := t.TempDir()
	cfgDir := filepath.Join(badRoot, "config", "tillr", "loops")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "bug-class-audit.json"), []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("write bad config: %v", err)
	}
	badSched := New(badRoot, dbPath, func() time.Time { return now })
	badRes, err := badSched.Step(ctx)
	if err == nil {
		t.Fatalf("expected error for invalid config")
	}
	if badRes.NextDelay != DefaultRetryDelay {
		t.Fatalf("NextDelay = %v, want %v", badRes.NextDelay, DefaultRetryDelay)
	}
}

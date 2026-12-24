package store_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

type criticalQuery struct {
	name, module, query string
	args                []any
	wantIndex           string
	forbidTempSort      bool
}

var principleZeroCriticalQueries = []criticalQuery{
	{"planner pending", "tools/tillr-drain", `SELECT seq FROM active_item_pending_events INDEXED BY active_item_pending_events_item_seq WHERE item_id IN (?, ?, ?) ORDER BY item_id, seq`, []any{"active-00", "active-01", "active-02"}, "active_item_pending_events_item_seq", true},
	{"planner faults", "tools/tillr-drain", `SELECT item_id, fault_kind, seq FROM active_item_faults INDEXED BY active_item_faults_item WHERE item_id IN (?, ?)`, []any{"active-00", "active-01"}, "active_item_faults_item", false},
	{"reconcile active items", "tools/tillr", `SELECT item_id, state FROM items INDEXED BY items_active WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY item_id`, nil, "items_active", false},
	{"reconcile live runs", "tools/tillr", `SELECT run_id, item_id FROM runs INDEXED BY runs_live WHERE state IN ('staged', 'running', 'stopping') ORDER BY run_id`, nil, "runs_live", false},
	{"reconcile read-only runs", "tools/tillr", `SELECT run_id, item_id FROM read_only_runs INDEXED BY read_only_active_items WHERE settled = 0 ORDER BY run_id`, nil, "read_only_active_items", false},
	{"reconcile active holds", "tools/tillr", `SELECT hold_id, item_id FROM holds INDEXED BY holds_active WHERE state = 'active' ORDER BY item_id`, nil, "holds_active", false},
	{"lane directory index", "tools/tillr-drain", `SELECT lane_id, path FROM lane_dirs INDEXED BY lane_dirs_state WHERE state IN ('active', 'pending-reclaim') ORDER BY state, lane_id`, nil, "lane_dirs_state", true},
	{"watch event window", "tools/tillr-watch", `SELECT seq, ts, kind, payload FROM events INDEXED BY events_kind_ts_seq WHERE kind = ? AND ts >= ? AND ts <= ? ORDER BY ts, seq`, []any{"watch.test", 1, 2}, "events_kind_ts_seq", true},
	{"watch active items projection", "tools/tillr-watch", `SELECT item_id, state FROM items INDEXED BY items_active WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY state, rank, item_id`, nil, "items_active", true},
	{"observatory active alerts", "tools/tillr-view", `SELECT episode_id, item_id FROM alert_episodes INDEXED BY alert_episodes_active WHERE state = 'open' ORDER BY item_id, episode_id`, nil, "alert_episodes_active", true},
	{"observatory event page", "tools/tillr-view", `SELECT seq, kind FROM events WHERE seq < ? ORDER BY seq DESC LIMIT ?`, []any{int64(101), 50}, "INTEGER PRIMARY KEY", false},
	{"item active queue", "tools/tillr-item", `SELECT item_id, rank FROM items INDEXED BY items_active WHERE state NOT IN ('landed', 'closed', 'resolved-elsewhere') ORDER BY state, rank, item_id`, nil, "items_active", true},
	{"landing proof", "tools/tillr-land", `SELECT gated_tree, landed_tree FROM landings INDEXED BY landings_trunk_after_result WHERE trunk_after = ? AND result = ?`, []any{"trunk-active", "landed"}, "landings_trunk_after_result", false},
	{"drain dispatch lookup", "tools/tillr-drain", `SELECT dispatch_id, item_id FROM dispatches INDEXED BY dispatches_item_state WHERE item_id = ? AND state = ?`, []any{"active-00", "pending"}, "dispatches_item_state", false},
	{"drain live node runs", "tools/tillr-drain", `SELECT run_id, item_id FROM node_runs INDEXED BY node_runs_live WHERE state IN ('staged', 'running', 'stopping') ORDER BY run_id`, nil, "node_runs_live", false},
}

func TestPrincipleZeroCriticalQueryPlans(t *testing.T) {
	ctx := context.Background()
	s, path, _ := newCriticalPathFixture(t, 100)
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		for _, tc := range principleZeroCriticalQueries {
			plan, err := explainCriticalQuery(r, tc)
			if err != nil {
				return fmt.Errorf("%s (%s): %w", tc.name, tc.module, err)
			}
			if strings.Contains(plan, "SCAN ") && !(tc.wantIndex != "" && strings.Contains(plan, tc.wantIndex)) {
				return fmt.Errorf("%s (%s) has unbounded scan plan step: %s", tc.name, tc.module, plan)
			}
			if tc.wantIndex != "" && !strings.Contains(plan, tc.wantIndex) {
				return fmt.Errorf("%s (%s) did not use %s: %s", tc.name, tc.module, tc.wantIndex, plan)
			}
			if tc.forbidTempSort && strings.Contains(plan, "USE TEMP B-TREE") {
				return fmt.Errorf("%s (%s) has avoidable history-sized sort: %s", tc.name, tc.module, plan)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = path
}

func explainCriticalQuery(r *store.Reader, tc criticalQuery) (string, error) {
	rows, err := r.Query(`EXPLAIN QUERY PLAN `+tc.query, tc.args...)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var details []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			return "", err
		}
		details = append(details, detail)
	}
	return strings.Join(details, "; "), rows.Err()
}

const principleZeroSmallHistory = 100
const principleZeroLargeHistory = 100_000

type scaleObservation struct {
	outputs []string
	rows    int64
	elapsed time.Duration
}

func TestPrincipleZeroScaleInvariance(t *testing.T) {
	ctx := context.Background()
	small, _, smallRoot := newCriticalPathFixture(t, principleZeroSmallHistory)
	defer small.Close()
	large, _, largeRoot := newCriticalPathFixture(t, principleZeroLargeHistory)
	defer large.Close()

	smallObserved := observeCriticalPaths(t, ctx, small, smallRoot)
	largeObserved := observeCriticalPaths(t, ctx, large, largeRoot)
	for i, path := range criticalPathNames() {
		if !reflect.DeepEqual(smallObserved[i].outputs, largeObserved[i].outputs) {
			t.Fatalf("%s output changed with historical scale:\nsmall: %q\nlarge: %q", path, smallObserved[i].outputs, largeObserved[i].outputs)
		}
		if largeObserved[i].rows > 2*smallObserved[i].rows {
			t.Errorf("%s rows read grew by more than 2x: small=%d large=%d", path, smallObserved[i].rows, largeObserved[i].rows)
		}
		allowed := max(2*smallObserved[i].elapsed, 5*time.Millisecond)
		if largeObserved[i].elapsed > allowed {
			t.Errorf("%s median elapsed grew beyond the 2x/5ms floor: small=%s large=%s allowed=%s", path, smallObserved[i].elapsed, largeObserved[i].elapsed, allowed)
		}
		t.Logf("%s: rows small=%d large=%d; median small=%s large=%s", path, smallObserved[i].rows, largeObserved[i].rows, smallObserved[i].elapsed, largeObserved[i].elapsed)
	}
}

func BenchmarkPrincipleZeroScaleInvariance(b *testing.B) {
	for _, historical := range []int{principleZeroSmallHistory, principleZeroLargeHistory} {
		b.Run(fmt.Sprintf("history-%d", historical), func(b *testing.B) {
			s, _, root := newCriticalPathFixture(b, historical)
			defer s.Close()
			ctx := context.Background()
			b.ReportMetric(float64(historical), "historical_rows")
			b.ResetTimer()
			for b.Loop() {
				for _, op := range criticalPathOperations(root) {
					if _, _, err := op.run(ctx, s); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

func criticalPathNames() []string {
	return []string{"planner", "reconciliation", "lane filesystem", "watch", "Observatory", "landing proof"}
}

func observeCriticalPaths(t *testing.T, ctx context.Context, s *store.Store, root string) []scaleObservation {
	t.Helper()
	ops := criticalPathOperations(root)
	observations := make([]scaleObservation, len(ops))
	for i, op := range ops {
		var durations []time.Duration
		for run := range 3 {
			started := time.Now()
			before := store.SQLRowsRead()
			out, entries, err := op.run(ctx, s)
			durations = append(durations, time.Since(started))
			if err != nil {
				t.Fatalf("%s run %d: %v", op.name, run, err)
			}
			observations[i].outputs = append(observations[i].outputs, out...)
			rows := store.SQLRowsRead() - before
			observations[i].rows = max(observations[i].rows, rows+int64(entries))
		}
		// All medians execute equivalent active state; retain one canonical output.
		width := len(observations[i].outputs) / 3
		for run := 1; run < 3; run++ {
			if !reflect.DeepEqual(observations[i].outputs[:width], observations[i].outputs[run*width:(run+1)*width]) {
				t.Fatalf("%s output differed between repetitions", op.name)
			}
		}
		observations[i].outputs = observations[i].outputs[:width]
		slices.Sort(durations)
		observations[i].elapsed = durations[1]
	}
	return observations
}

type criticalPathOperation struct {
	name string
	run  func(context.Context, *store.Store) ([]string, int, error)
}

func criticalPathOperations(laneRoot string) []criticalPathOperation {
	return []criticalPathOperation{
		{name: "planner", run: func(ctx context.Context, s *store.Store) ([]string, int, error) {
			var out []string
			err := s.ReadTx(ctx, func(r *store.Reader) error {
				rows, err := r.Query(`SELECT item_id, seq FROM active_item_pending_events INDEXED BY active_item_pending_events_item_seq WHERE item_id IN ('active-00','active-01','active-02') ORDER BY item_id, seq`)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var id string
					var seq int64
					if err := rows.Scan(&id, &seq); err != nil {
						return err
					}
					out = append(out, id)
				}
				return rows.Err()
			})
			return out, 0, err
		}},
		{name: "reconciliation", run: func(ctx context.Context, s *store.Store) ([]string, int, error) {
			var out []string
			err := s.ReadTx(ctx, func(r *store.Reader) error {
				for _, q := range []string{
					`SELECT item_id FROM items INDEXED BY items_active WHERE state NOT IN ('landed','closed','resolved-elsewhere') ORDER BY item_id`,
					`SELECT run_id FROM runs INDEXED BY runs_live WHERE state IN ('staged','running','stopping') ORDER BY run_id`,
					`SELECT run_id FROM read_only_runs INDEXED BY read_only_active_items WHERE settled=0 ORDER BY run_id`,
					`SELECT hold_id FROM holds INDEXED BY holds_active WHERE state='active' ORDER BY hold_id`,
				} {
					rows, err := r.Query(q)
					if err != nil {
						return err
					}
					for rows.Next() {
						var id string
						if err := rows.Scan(&id); err != nil {
							rows.Close()
							return err
						}
						out = append(out, id)
					}
					if err := rows.Close(); err != nil {
						return err
					}
				}
				return nil
			})
			return out, 0, err
		}},
		{name: "lane filesystem", run: func(ctx context.Context, s *store.Store) ([]string, int, error) {
			var out []string
			entries := 0
			err := s.ReadTx(ctx, func(r *store.Reader) error {
				rows, err := r.Query(`SELECT lane_id, path FROM lane_dirs INDEXED BY lane_dirs_state WHERE state IN ('active','pending-reclaim') ORDER BY state,lane_id`)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var id, path string
					if err := rows.Scan(&id, &path); err != nil {
						return err
					}
					if _, err := os.Stat(filepath.Join(laneRoot, path)); err != nil {
						return err
					}
					entries++
					out = append(out, id)
				}
				return rows.Err()
			})
			return out, entries, err
		}},
		{name: "watch", run: func(ctx context.Context, s *store.Store) ([]string, int, error) {
			var out []string
			err := s.ReadTx(ctx, func(r *store.Reader) error {
				rows, err := r.Query(`SELECT object_id FROM events INDEXED BY events_kind_ts_seq WHERE kind=? AND ts>=? AND ts<=? ORDER BY ts,seq`, "watch.test", 90_000, 110_000)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						return err
					}
					out = append(out, id)
				}
				return rows.Err()
			})
			return out, 0, err
		}},
		{name: "Observatory", run: func(ctx context.Context, s *store.Store) ([]string, int, error) {
			var out []string
			err := s.ReadTx(ctx, func(r *store.Reader) error {
				for _, q := range []string{
					`SELECT item_id FROM items INDEXED BY items_active WHERE state NOT IN ('landed','closed','resolved-elsewhere') ORDER BY item_id`,
					`SELECT run_id FROM runs INDEXED BY runs_live WHERE state IN ('staged','running','stopping') ORDER BY run_id`,
					`SELECT episode_id FROM alert_episodes INDEXED BY alert_episodes_active WHERE state='open' ORDER BY episode_id`,
					`SELECT bucket FROM control_room_rollups ORDER BY bucket DESC LIMIT 31`,
				} {
					rows, err := r.Query(q)
					if err != nil {
						return err
					}
					for rows.Next() {
						var id string
						if err := rows.Scan(&id); err != nil {
							rows.Close()
							return err
						}
						out = append(out, id)
					}
					if err := rows.Close(); err != nil {
						return err
					}
				}
				return nil
			})
			return out, 0, err
		}},
		{name: "landing proof", run: func(ctx context.Context, s *store.Store) ([]string, int, error) {
			var proof string
			err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT gated_tree || ':' || landed_tree FROM landings INDEXED BY landings_trunk_after_result WHERE trunk_after=? AND result=?`, "trunk-active", "landed").Scan(&proof)
			})
			return []string{proof}, 0, err
		}},
	}
}

func newCriticalPathFixture(tb testing.TB, historical int) (*store.Store, string, string) {
	tb.Helper()
	ctx := context.Background()
	root := tb.TempDir()
	path := filepath.Join(root, "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		tb.Fatal(err)
	}
	laneRoot := filepath.Join(root, "lanes")
	if err := os.MkdirAll(laneRoot, 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, stmt := range strings.Split(criticalPathFixtureDDL, ";") {
			if strings.TrimSpace(stmt) != "" {
				if _, err := tx.Exec(stmt); err != nil {
					return fmt.Errorf("DDL %q: %w", stmt, err)
				}
			}
		}
		for i := range 10 {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?, ?,1)`, fmt.Sprintf("active-%02d", i), fmt.Sprintf("Active %d", i), "in-progress", fmt.Sprintf("r%02d", i)); err != nil {
				return err
			}
			if i < 3 {
				if _, err := tx.Exec(`INSERT INTO active_item_pending_events(item_id,seq) VALUES(?,?)`, fmt.Sprintf("active-%02d", i), i+1); err != nil {
					return err
				}
				laneID := fmt.Sprintf("lane-%d", i)
				lanePath := laneID
				if err := os.MkdirAll(filepath.Join(laneRoot, lanePath), 0o755); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO lane_dirs(lane_id,path,state) VALUES(? ,?,'active')`, laneID, lanePath); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,state) VALUES(?,?, 'running')`, fmt.Sprintf("run-%d", i), fmt.Sprintf("active-%02d", i)); err != nil {
					return err
				}
			}
		}
		for i := range 5 {
			if _, err := tx.Exec(`INSERT INTO alert_episodes(episode_id,item_id,state) VALUES(?,?, 'open')`, fmt.Sprintf("alert-%d", i), fmt.Sprintf("active-%02d", i)); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO landings(item_id,trunk_after,result,gated_tree,landed_tree) VALUES('active-00','trunk-active','landed','tree-gated','tree-landed')`); err != nil {
			return err
		}
		for i := range 31 {
			if _, err := tx.Exec(`INSERT INTO control_room_rollups(bucket) VALUES(?)`, fmt.Sprintf("bucket-%02d", i)); err != nil {
				return err
			}
		}
		for i := range 3 {
			if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?,'watch.test','item',?,'{}')`, 100_000+i, fmt.Sprintf("active-%02d", i)); err != nil {
				return err
			}
		}
		terminal := historical
		if historical >= principleZeroLargeHistory {
			terminal = 5_000
		}
		if _, err := tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO items(item_id,title,state,rank,updated_at) SELECT printf('history-%06d',x),printf('Historical %06d',x),'landed',printf('r%06d',x),1 FROM n`, terminal); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO runs(run_id,item_id,state) SELECT printf('history-run-%06d',x),printf('history-%06d',x),'succeeded' FROM n`, terminal); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO read_only_runs(run_id,item_id,settled) SELECT printf('history-ro-%06d',x),printf('history-%06d',x),1 FROM n`, terminal); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO landings(item_id,trunk_after,result,gated_tree,landed_tree) SELECT printf('history-%06d',x),printf('history-%06d',x),'landed','g','l' FROM n`, terminal); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO alert_episodes(episode_id,item_id,state) SELECT printf('history-alert-%06d',x),printf('history-%06d',x),'resolved' FROM n`, terminal); err != nil {
			return err
		}
		if _, err := tx.Exec(`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<?) INSERT INTO events(ts,kind,object_type,object_id,payload) SELECT 1 + x,'history.event','item',printf('history-%06d',x),'{}' FROM n`, historical); err != nil {
			return err
		}
		if _, err := tx.Exec(`ANALYZE`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
	dirs := 10
	if historical >= principleZeroLargeHistory {
		dirs = 2_500
	}
	for i := range dirs {
		if err := os.MkdirAll(filepath.Join(laneRoot, fmt.Sprintf("historical-%04d", i)), 0o755); err != nil {
			tb.Fatal(err)
		}
	}
	return s, path, laneRoot
}

const criticalPathFixtureDDL = `
CREATE INDEX events_kind_ts_seq ON events(kind,ts,seq);
CREATE TABLE IF NOT EXISTS items(item_id TEXT PRIMARY KEY, title TEXT NOT NULL, state TEXT NOT NULL, updated_at INTEGER NOT NULL);
ALTER TABLE items ADD COLUMN rank TEXT NOT NULL DEFAULT '';
CREATE INDEX items_active ON items(state,rank,item_id) WHERE state NOT IN ('landed','closed','resolved-elsewhere');
CREATE TABLE IF NOT EXISTS runs(run_id TEXT PRIMARY KEY, item_id TEXT, state TEXT NOT NULL);
CREATE INDEX runs_live ON runs(state,run_id,item_id) WHERE state IN ('staged','running','stopping');
CREATE TABLE IF NOT EXISTS read_only_runs(run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, settled INTEGER NOT NULL);
CREATE INDEX read_only_active_items ON read_only_runs(item_id,run_id) WHERE settled=0;
CREATE TABLE IF NOT EXISTS holds(hold_id TEXT PRIMARY KEY, item_id TEXT, state TEXT NOT NULL);
CREATE INDEX holds_active ON holds(item_id,hold_id) WHERE state='active';
CREATE TABLE IF NOT EXISTS landings(item_id TEXT NOT NULL, trunk_after TEXT NOT NULL, result TEXT NOT NULL, gated_tree TEXT, landed_tree TEXT);
CREATE INDEX landings_trunk_after_result ON landings(trunk_after,result,item_id);
CREATE TABLE IF NOT EXISTS alert_episodes(episode_id TEXT PRIMARY KEY, item_id TEXT, state TEXT NOT NULL);
CREATE INDEX alert_episodes_active ON alert_episodes(state,item_id,episode_id) WHERE state='open';
CREATE TABLE IF NOT EXISTS lane_dirs(lane_id TEXT PRIMARY KEY, path TEXT NOT NULL, state TEXT NOT NULL);
CREATE INDEX lane_dirs_state ON lane_dirs(state,lane_id);
CREATE TABLE IF NOT EXISTS active_item_pending_events(item_id TEXT NOT NULL, seq INTEGER NOT NULL);
CREATE INDEX active_item_pending_events_item_seq ON active_item_pending_events(item_id,seq);
CREATE TABLE IF NOT EXISTS active_item_faults(item_id TEXT NOT NULL, fault_kind TEXT NOT NULL, seq INTEGER NOT NULL);
CREATE INDEX active_item_faults_item ON active_item_faults(item_id);
CREATE TABLE IF NOT EXISTS dispatches(dispatch_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, state TEXT NOT NULL);
CREATE INDEX dispatches_item_state ON dispatches(item_id,state,dispatch_id);
CREATE TABLE IF NOT EXISTS node_runs(run_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, state TEXT NOT NULL);
CREATE INDEX node_runs_live ON node_runs(state,run_id,item_id) WHERE state IN ('staged','running','stopping');
CREATE TABLE IF NOT EXISTS control_room_rollups(bucket TEXT PRIMARY KEY);
`

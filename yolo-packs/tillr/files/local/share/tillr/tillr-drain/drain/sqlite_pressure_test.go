package drain

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr/store"
)

type pressurePassObservation struct {
	Snapshot store.QueryPressureSnapshot
	Plans    []store.QueryPressurePlan
}

type pressureScanAllowance struct {
	SQLPrefix, DetailPrefix, Justification string
}

// These are explicit, narrow plan allowlists. Schema/constant plans are bounded by
// SQLite's fixed metadata, while every operational plan scans a partial index or an
// active-only projection rather than retained closed history.
var steadyStateScanAllowlist = []pressureScanAllowance{
	{"select distinct item_id from pending_dispatch_runs", "scan pending_dispatch_runs", "the pending projection is bounded by currently dispatchable history, not settled history"},
	{"select ", "scan constant row", "SQLite emits one synthetic row for this EXISTS/boolean expression"},
	{"select exists (select 1 from pragma_table_info", "scan pragma_table_info", "pragma_table_info is fixed schema metadata, not store history"},
	{"select exists(select 1 from sqlite_master", "scan sqlite_master", "sqlite_master is fixed schema metadata, not store history"},
	{"select count(*) from sqlite_master", "scan sqlite_master", "sqlite_master is fixed schema metadata, not store history"},
	{"select i.item_id from items i indexed by items_pending", "scan i using covering index items_pending", "items_pending is a partial index containing only nonterminal items"},
	{"select item_id from items indexed by items_pending", "scan items using covering index items_pending", "items_pending is a partial index containing only nonterminal items"},
	{"select n.run_id from node_runs n indexed by node_runs_running", "scan n using covering index node_runs_running", "node_runs_running is a partial index containing only currently running workflow nodes"},
	{"select p.seq,p.ts,p.kind,p.object_type,p.object_id,p.revision,p.payload from active_item_pending_events", "scan p", "active_item_pending_events is an incremental projection retained only for active items"},
}

func TestSQLitePressureSteadyStatePassIsFlat(t *testing.T) {
	small := observePressurePass(t, 10)
	large := observePressurePass(t, 500)
	AssertStatementsFlat(t, small.Snapshot, large.Snapshot, 16, 32)
	assertNoPressureFullScans(t, small.Plans)
	assertNoPressureFullScans(t, large.Plans)
	assertNoNPlusOneGrowth(t, small.Snapshot, large.Snapshot, 4)
	logStatementRowGrowth(t, small.Snapshot, large.Snapshot)
}

func observePressurePass(t *testing.T, closedItems int) pressurePassObservation {
	t.Helper()
	f, l := passFixture(t, "active-a", "active-b")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='blocked', waiting_on=? WHERE item_id IN ('active-a','active-b')`, `{"waiter":"owner","reason":"pressure fixture"}`); err != nil {
			return err
		}
		for i := range closedItems {
			id := fmt.Sprintf("closed-%06d", i)
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,seat,updated_at) VALUES(?, 'Closed fixture', 'in-queue', 'build', 1)`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, id); err != nil {
				return err
			}
			for j := range 10 {
				if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(?, 'fixture.history', 'item', ?, ?)`, 10_000+i*10+j, id, fmt.Sprintf(`{"n":%d}`, j)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	runSteadyState := func() error {
		if err := l.releaseUnlaunchedClaims(context.Background()); err != nil {
			return err
		}
		if err := l.settleUnansweredDesignRuns(context.Background()); err != nil {
			return err
		}
		if err := l.releaseGeneratedTriage(context.Background()); err != nil {
			return err
		}
		if err := l.settleOwnerAnswers(context.Background(), runGit(t, f.root, "rev-parse", TrunkRef)); err != nil {
			return err
		}
		if err := l.settleMisreadDesignAnswers(context.Background()); err != nil {
			return err
		}
		_, err := escalation.PromoteWhaleBound(context.Background(), f.storePath, time.Unix(2_000_000, 0), time.Hour)
		return err
	}
	if err := runSteadyState(); err != nil {
		t.Fatalf("warm steady-state pass: %v", err)
	}
	capture := store.StartQueryPressureCapture()
	err := runSteadyState()
	snapshot := capture.Stop()
	if err != nil {
		t.Fatalf("captured steady-state pass: %v", err)
	}
	read, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var plans []store.QueryPressurePlan
	if err := read.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		plans, err = store.ExplainQueryPlans(r, snapshot)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return pressurePassObservation{Snapshot: snapshot, Plans: plans}
}

// AssertStatementsFlat proves a 1x-to-100x retained-history pass remains within tight
// constant query/row tolerances. It is intentionally statement-free so regressions name
// both the total pressure and the statement skeleton below.
func AssertStatementsFlat(t *testing.T, small, large store.QueryPressureSnapshot, queryTolerance, rowTolerance int64) {
	t.Helper()
	if large.Queries > small.Queries+queryTolerance {
		t.Errorf("query count grew with retained history: small=%d large=%d tolerance=%d", small.Queries, large.Queries, queryTolerance)
	}
	if large.Rows > small.Rows+rowTolerance {
		t.Errorf("rows read grew with retained history: small=%d large=%d tolerance=%d", small.Rows, large.Rows, rowTolerance)
	}
}

func assertNoPressureFullScans(t *testing.T, plans []store.QueryPressurePlan) {
	t.Helper()
	for _, plan := range plans {
		if !plan.FullScan() {
			continue
		}
		allowed := false
		for _, entry := range steadyStateScanAllowlist {
			if strings.HasPrefix(plan.SQL, entry.SQLPrefix) && strings.HasPrefix(strings.ToLower(plan.Detail), entry.DetailPrefix) && entry.Justification != "" {
				allowed = true
				break
			}
		}
		if !allowed {
			t.Errorf("full scan in steady-state drain pass: %s :: %s", plan.SQL, plan.Detail)
		}
	}
}

func logStatementRowGrowth(t *testing.T, small, large store.QueryPressureSnapshot) {
	t.Helper()
	before := map[string]int64{}
	for _, stmt := range small.Statements {
		before[store.NormalizeSQL(stmt.SQL)] = stmt.Rows
	}
	for _, stmt := range large.Statements {
		if delta := stmt.Rows - before[store.NormalizeSQL(stmt.SQL)]; delta > 0 {
			t.Logf("history row growth delta=%d rows=%d sql=%s", delta, stmt.Rows, stmt.SQL)
		}
	}
}

func assertNoNPlusOneGrowth(t *testing.T, small, large store.QueryPressureSnapshot, tolerance int64) {
	t.Helper()
	counts := map[string]int64{}
	for _, stmt := range small.Statements {
		counts[store.NormalizeSQL(stmt.SQL)] = stmt.Executions
	}
	for _, stmt := range large.Statements {
		before := counts[store.NormalizeSQL(stmt.SQL)]
		if stmt.Executions > before+tolerance {
			t.Errorf("N+1 query skeleton grew with retained history: executions=%d small=%d sql=%s", stmt.Executions, before, stmt.SQL)
		}
	}
}

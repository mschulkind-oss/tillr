package run_test

// Pins what tools/tillr-run provides to tools/tillr-drain for the runner's tables
// (docs/design/tillr-utility-contracts-plan.md, task t13): the exported symbols the drain
// links, the columns of the tables the drain reads, and the write functions that are the
// only way the drain changes them.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func exportedOf(t *testing.T, dir string) map[string]bool {
	t.Helper()
	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, p := range pkgs {
		for _, f := range p.Files {
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil && d.Name.IsExported() {
						names[d.Name.Name] = true
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch s := spec.(type) {
						case *ast.TypeSpec:
							if s.Name.IsExported() {
								names[s.Name.Name] = true
							}
						case *ast.ValueSpec:
							for _, n := range s.Names {
								if n.IsExported() {
									names[n.Name] = true
								}
							}
						}
					}
				}
			}
		}
	}
	return names
}

// TestRunContractReaderSymbols: every symbol the contract lists for a package the drain
// links is an exported declaration of that package.
func TestRunContractReaderSymbols(t *testing.T) {
	for pkg, dir := range map[string]string{
		"run":      ".",
		"extract":  "../extract",
		"claude":   "../claude",
		"pihelper": "../pihelper",
		"testseed": "../testseed",
	} {
		declared := exportedOf(t, dir)
		for _, symbol := range contractNames(t, "readers/"+pkg+".txt") {
			if !declared[symbol] {
				t.Errorf("contract/readers/%s.txt lists %s, which package %s no longer exports", pkg, symbol, pkg)
			}
		}
	}
}

func openContractStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "tillr.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestRunContractTableColumns: each table the drain reads has exactly the contracted
// columns (a set: a migrated store may order them differently), in a freshly created store.
func TestRunContractTableColumns(t *testing.T) {
	s := openContractStore(t)
	for _, table := range []string{"runs", "lanes", "read_only_runs", "quota_pauses"} {
		var got []string
		err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			rows, err := r.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					return err
				}
				got = append(got, name)
			}
			return rows.Err()
		})
		sort.Strings(got)
		if err != nil {
			t.Fatal(err)
		}
		want := contractNames(t, "tables/"+table+".txt")
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("table %s has columns %v, contract/tables/%s.txt lists %v", table, got, table, want)
		}
	}
}

// TestRunTableWriteFunctionsContract: each listed write function does its one statement,
// and the list names exactly the functions of run_table_writes.go.
func TestRunTableWriteFunctionsContract(t *testing.T) {
	declared := exportedOf(t, ".")
	for _, name := range contractNames(t, "writes/table-writes.txt") {
		if !declared[name] {
			t.Errorf("contract/writes/table-writes.txt lists %s, which package run no longer exports", name)
		}
	}
	ctx := context.Background()
	s := openContractStore(t)
	now := time.Now().UTC()
	count := func(q string, args ...any) int {
		var n int
		if err := s.ReadTx(ctx, func(r *store.Reader) error { return r.QueryRow(q, args...).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	write := func(f func(tx *store.Tx) error) {
		t.Helper()
		if err := s.WriteTx(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(tx *store.Tx, q string, args ...any) {
		if _, err := tx.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}

	write(func(tx *store.Tx) error {
		seed(tx, `INSERT INTO read_only_runs(run_id,group_id,item_id,lane_id) VALUES('r1','g','i1','l'),('r2','g','i1','l'),('r3','g','i2','l'),('r4','g','i2','l')`)
		return nil
	})
	write(func(tx *store.Tx) error { return run.SettleReadOnlyRunsForItem(tx, "i1") })
	if got := count(`SELECT count(*) FROM read_only_runs WHERE settled=1 AND item_id='i1'`); got != 2 {
		t.Errorf("SettleReadOnlyRunsForItem settled %d of item i1's 2 runs", got)
	}
	write(func(tx *store.Tx) error { return run.SettleReadOnlyRun(tx, "r3") })
	if got := count(`SELECT count(*) FROM read_only_runs WHERE settled=1`); got != 3 {
		t.Errorf("SettleReadOnlyRun left %d settled runs, want 3 (r4 stays unsettled)", got)
	}
	write(func(tx *store.Tx) error { return run.DeleteUnstartedReadOnlyRun(tx, "r4") })
	if got := count(`SELECT count(*) FROM read_only_runs WHERE run_id='r4'`); got != 0 {
		t.Errorf("DeleteUnstartedReadOnlyRun kept a run with no runs row")
	}
	write(func(tx *store.Tx) error {
		seed(tx, `INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('r1','i1','l','b','running',0,0)`)
		return run.DeleteUnstartedReadOnlyRun(tx, "r1")
	})
	if got := count(`SELECT count(*) FROM read_only_runs WHERE run_id='r1'`); got != 1 {
		t.Errorf("DeleteUnstartedReadOnlyRun removed a run that has a runs row")
	}

	var fresh bool
	write(func(tx *store.Tx) (err error) {
		fresh, err = run.RequestQuotaPause(tx, "q1", "i1", "l", "b", now)
		return err
	})
	if !fresh {
		t.Error("RequestQuotaPause said a new pause was not new")
	}
	write(func(tx *store.Tx) (err error) {
		fresh, err = run.RequestQuotaPause(tx, "q1", "i1", "l", "b", now)
		return err
	})
	if fresh || count(`SELECT count(*) FROM quota_pauses WHERE state='requested'`) != 1 {
		t.Error("RequestQuotaPause on an existing pause must change nothing and say so")
	}
	write(func(tx *store.Tx) error { return run.HoldQuotaPause(tx, "q1", "i1", "l", "b", now) })
	write(func(tx *store.Tx) error { return run.HoldQuotaPause(tx, "q2", "i2", "l", "b", now) })
	if got := count(`SELECT count(*) FROM quota_pauses WHERE state='waiting'`); got != 2 {
		t.Errorf("HoldQuotaPause left %d waiting pauses, want 2", got)
	}
	write(func(tx *store.Tx) error { return run.DeleteQuotaPauseForRun(tx, "q1") })
	if got := count(`SELECT count(*) FROM quota_pauses`); got != 1 {
		t.Errorf("DeleteQuotaPauseForRun left %d pauses, want 1", got)
	}
	write(func(tx *store.Tx) error { return run.DeleteQuotaPausesForItem(tx, "i2") })
	if got := count(`SELECT count(*) FROM quota_pauses`); got != 0 {
		t.Errorf("DeleteQuotaPausesForItem left %d pauses, want 0", got)
	}

	write(func(tx *store.Tx) error {
		seed(tx, `INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at) VALUES('t1','i','l','b',?,0,0),('t2','i','l','b',?,0,0)`, run.StateRunning, run.StateExited)
		if err := run.TimeOutLeaseReclaimedRun(tx, "t1", now); err != nil {
			return err
		}
		return run.TimeOutLeaseReclaimedRun(tx, "t2", now)
	})
	if got := count(`SELECT count(*) FROM runs WHERE run_id='t1' AND state=? AND end_cause=?`, run.StateTimedOut, run.EndLeaseReclaimed); got != 1 {
		t.Error("TimeOutLeaseReclaimedRun did not time out a running run")
	}
	if got := count(`SELECT count(*) FROM runs WHERE run_id='t2' AND state=?`, run.StateExited); got != 1 {
		t.Error("TimeOutLeaseReclaimedRun changed a run that was not running")
	}
}

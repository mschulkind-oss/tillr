package drain

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/heavyproof"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// workerRecordFlood appends n run.child-session events, the worker records that were
// 1,267,132 of the 1,294,976 events in the live store on 2026-11-19 and that no fold reads.
func workerRecordFlood(t *testing.T, f refusalLoopFixture, n int) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := "run-elsewhere-a1"
		for i := 0; i < n; i++ {
			body := fmt.Sprintf(`{"run_id":%q,"session_id":"%s-child-%d","turn_count":%d}`, id, id, i, i)
			if _, err := tx.Append(event.Event{Kind: "run.child-session", ObjectType: "run", ObjectID: &id, Payload: []byte(body), At: time.Unix(int64(i), 0).UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
}

// On 2026-11-19 at 04:46:48Z the loop applied a pass's plans back to back, each in its own
// write transaction that held the store's write lock about half a second: every application
// re-read the pending runs, the item faults and the forks by copying and folding the whole
// event log (Events(0)), several times, and the log was 1.29 million events long. The gaps
// between the applications were a fraction of a millisecond, so tillr-land's BEGIN IMMEDIATE
// for item-request-cfae4676fc's landing waited out its 5-second busy timeout and the landing
// was held as land-harness-error.
//
// A plan's application, a settlement and an examination's release read only the kinds their
// folds read: none of them reads the whole log while it holds the write lock.
func TestAPlanApplicationReadsNoWholeLogUnderTheWriteLock(t *testing.T) {
	f, l := passFixture(t, "item-a")
	workerRecordFlood(t, f, 200)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	before := store.WholeLogReadsUnderWrite()
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch claim: %v %v", ok, err)
	}
	if n := store.WholeLogReadsUnderWrite() - before; n != 0 {
		t.Fatalf("applying a dispatch read the whole event log %d times under the write lock", n)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := p.decision.RunRequest.RunID
		at := l.cfg.Now().Format("2006-01-02T15:04:05Z07:00")
		return applyTerminal(tx, run.Record{RunID: id, ItemID: p.decision.ItemID, LaneID: p.decision.LaneID, Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: at, FinishedAt: at, ArtifactRefs: []run.ArtifactRef{}, EndCause: run.EndNormalExit})
	})
	before = store.WholeLogReadsUnderWrite()
	settle := mustPlan(t, l)[0]
	if settle.decision.Action != ActionSettle {
		t.Fatalf("fixture: the finished run did not plan a settlement: %+v", settle.decision)
	}
	ok, work, err := l.applyPlan(context.Background(), settle, base, l.cfg.Now())
	if err != nil || !ok {
		t.Fatalf("settle claim: %v %v", ok, err)
	}
	if err := l.markExamined(context.Background(), work.Decision); err != nil {
		t.Fatal(err)
	}
	if err := l.releaseExamination(context.Background(), settle.decision); err != nil {
		t.Fatal(err)
	}
	if err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a", RunID: settle.decision.RunRequest.RunID}, ReasonLandHarnessError, "the land program answered exit 4"); err != nil {
		t.Fatal(err)
	}
	if n := store.WholeLogReadsUnderWrite() - before; n != 0 {
		t.Fatalf("settling, examining and holding read the whole event log %d times under the write lock", n)
	}
}

// A fold that reads only some kinds names them in its selection, and the selection must not
// drift from the fold: a kind the fold reads that the selection leaves out is silently never
// seen. For every function in these packages that selects events by kind, the kinds it
// compares an event's Kind against (switch cases and ==/!= on e.Kind, including in same-package
// fold helpers passed the selected events slice) are exactly the kinds it selects.
func TestEveryFoldReadsTheKindsItSelects(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	dirs := []string{".", "../faults", "../preserved", "../workflow", "../remotesync", "../fixer", "../heavyrun", "../../tillr-run/run"}
	if entries, err := os.ReadDir("../internal"); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != "testinputs" {
				dirs = append(dirs, filepath.Join("../internal", entry.Name()))
			}
		}
	}
	var packages [][]*ast.File
	var definitions []*ast.File
	for _, dir := range dirs {
		pkgs, err := parser.ParseDir(fset, dir, func(info fs.FileInfo) bool { return !strings.HasSuffix(info.Name(), "_test.go") }, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pkg := range pkgs {
			var pkgFiles []*ast.File
			for _, file := range pkg.Files {
				pkgFiles = append(pkgFiles, file)
			}
			packages = append(packages, pkgFiles)
			definitions = append(definitions, pkgFiles...)
		}
	}
	checked := 0
	for _, pkgFiles := range packages {
		n, mismatches := checkFoldKindSelections(fset, pkgFiles, definitions)
		checked += n
		for _, msg := range mismatches {
			t.Error(msg)
		}
	}
	if checked < 10 {
		t.Fatalf("checked %d selecting folds; the parse missed the ones this guards", checked)
	}
}

func checkFoldKindSelections(fset *token.FileSet, files, definitions []*ast.File) (int, []string) {
	source := func(e ast.Expr) string {
		var b strings.Builder
		_ = printer.Fprint(&b, fset, e)
		return b.String()
	}
	pkg := files[0].Name.Name
	values := map[string]ast.Expr{}
	for _, file := range definitions {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gen.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok && len(value.Names) == 1 && len(value.Values) == 1 {
					values[file.Name.Name+"."+value.Names[0].Name] = value.Values[0]
				}
			}
		}
	}
	resolve := func(e ast.Expr) ast.Expr {
		scope := pkg
		seen := map[string]bool{}
		for {
			var key string
			switch e := e.(type) {
			case *ast.Ident:
				key = scope + "." + e.Name
			case *ast.SelectorExpr:
				key = source(e)
			default:
				return e
			}
			if seen[key] || values[key] == nil {
				return e
			}
			seen[key] = true
			scope, _, _ = strings.Cut(key, ".")
			e = values[key]
		}
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				funcs[fn.Name.Name] = fn
			}
		}
	}
	isEventSelectCall := func(expr ast.Expr) (*ast.CallExpr, bool) {
		call, ok := expr.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return nil, false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "EventsOfKind" && sel.Sel.Name != "EventsSelected") {
			return nil, false
		}
		return call, true
	}
	paramNameAt := func(params *ast.FieldList, idx int) string {
		if params == nil || idx < 0 {
			return ""
		}
		pos := 0
		for _, field := range params.List {
			if len(field.Names) == 0 {
				if pos == idx {
					return ""
				}
				pos++
				continue
			}
			for _, name := range field.Names {
				if pos == idx {
					return name.Name
				}
				pos++
			}
		}
		return ""
	}
	collectReadKinds := func(body *ast.BlockStmt, read map[string]bool) {
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SwitchStmt:
				if isEventKind(n.Tag) {
					for _, stmt := range n.Body.List {
						for _, kind := range stmt.(*ast.CaseClause).List {
							read[source(resolve(kind))] = true
						}
					}
				}
			case *ast.BinaryExpr:
				if n.Op == token.EQL || n.Op == token.NEQ {
					if isEventKind(n.X) {
						read[source(resolve(n.Y))] = true
					} else if isEventKind(n.Y) {
						read[source(resolve(n.X))] = true
					}
				}
			}
			return true
		})
	}
	var followHelper func(fn *ast.FuncDecl, eventsParam string, read map[string]bool, visited map[string]bool)
	followHelper = func(fn *ast.FuncDecl, eventsParam string, read map[string]bool, visited map[string]bool) {
		if fn == nil || fn.Body == nil || visited[fn.Name.Name] {
			return
		}
		visited[fn.Name.Name] = true
		collectReadKinds(fn.Body, read)
		if eventsParam == "" {
			return
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			callee := funcs[id.Name]
			if callee == nil {
				return true
			}
			for i, arg := range call.Args {
				if argID, ok := arg.(*ast.Ident); ok && argID.Name == eventsParam {
					followHelper(callee, paramNameAt(callee.Type.Params, i), read, visited)
				}
			}
			return true
		})
	}

	sqlKindRe := regexp.MustCompile(`(?i)\bkind\s*=\s*'([^']+)'`)
	collectSQLSelectedKinds := func(fn *ast.FuncDecl, selected map[string]bool) {
		if fn == nil || fn.Body == nil {
			return
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			expr, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			lit, ok := resolve(expr).(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, m := range sqlKindRe.FindAllStringSubmatch(s, -1) {
				selected[strconv.Quote(m[1])] = true
			}
			return true
		})
	}

	checked := 0
	var mismatches []string
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			selected, read := map[string]bool{}, map[string]bool{}
			eventVars := map[string]bool{}
			returnedSelections := map[*ast.CallExpr]bool{}
			selects := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ReturnStmt:
					for _, result := range n.Results {
						if call, ok := isEventSelectCall(result); ok {
							returnedSelections[call] = true
						}
					}
				case *ast.AssignStmt:
					for i, rhs := range n.Rhs {
						if _, ok := isEventSelectCall(rhs); ok {
							lhsIdx := i
							if len(n.Rhs) == 1 {
								lhsIdx = 0
							}
							if lhsIdx < len(n.Lhs) {
								if id, ok := n.Lhs[lhsIdx].(*ast.Ident); ok && id.Name != "_" {
									eventVars[id.Name] = true
								}
							}
						}
					}
				case *ast.CallExpr:
					if _, ok := isEventSelectCall(n); ok {
						// A reader returning the query result unchanged does not fold it.
						if returnedSelections[n] {
							return false
						}
						selects = true
						for _, arg := range n.Args[1:] {
							if lit, ok := arg.(*ast.CompositeLit); ok {
								for _, elt := range lit.Elts {
									if kv, ok := elt.(*ast.KeyValueExpr); ok && source(kv.Key) == "Kinds" {
										for _, kind := range kv.Value.(*ast.CompositeLit).Elts {
											selected[source(resolve(kind))] = true
										}
									}
								}
								continue
							}
							if n.Ellipsis.IsValid() {
								if list, ok := resolve(arg).(*ast.CompositeLit); ok {
									for _, kind := range list.Elts {
										selected[source(resolve(kind))] = true
									}
									continue
								}
							}
							selected[source(resolve(arg))] = true
						}
					} else if id, ok := n.Fun.(*ast.Ident); ok {
						if callee := funcs[id.Name]; callee != nil {
							collectSQLSelectedKinds(callee, selected)
						}
					}
				}
				return true
			})
			if !selects {
				continue
			}
			checked++
			collectReadKinds(fn.Body, read)
			// A loop consuming a single-kind selection need not switch on e.Kind.
			if len(selected) == 1 && len(read) == 0 {
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if loop, ok := n.(*ast.RangeStmt); ok && loop.Value != nil {
						if id, ok := loop.X.(*ast.Ident); ok && eventVars[id.Name] {
							for kind := range selected {
								read[kind] = true
							}
						}
					}
					return true
				})
			}
			visited := map[string]bool{fn.Name.Name: true}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				callee := funcs[id.Name]
				if callee == nil {
					return true
				}
				for i, arg := range call.Args {
					if argID, ok := arg.(*ast.Ident); ok && eventVars[argID.Name] {
						followHelper(callee, paramNameAt(callee.Type.Params, i), read, visited)
					} else if _, ok := isEventSelectCall(arg); ok {
						followHelper(callee, paramNameAt(callee.Type.Params, i), read, visited)
					}
				}
				return true
			})
			for kind := range read {
				if !selected[kind] {
					mismatches = append(mismatches, fmt.Sprintf("%s reads %s but does not select it", fn.Name.Name, kind))
				}
			}
			for kind := range selected {
				if !read[kind] {
					mismatches = append(mismatches, fmt.Sprintf("%s selects %s but never reads it", fn.Name.Name, kind))
				}
			}
		}
	}
	return checked, mismatches
}

func TestEveryFoldReadsTheKindsItSelectsFollowsFoldHelpers(t *testing.T) {
	checkSrc := func(src string) (int, []string) {
		t.Helper()
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "sample.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		return checkFoldKindSelections(fset, []*ast.File{file}, []*ast.File{file})
	}

	t.Run("matching helper passes and unrelated helper is ignored", func(t *testing.T) {
		checked, mismatches := checkSrc(`package sample
func readA(r reader) {
	events, _ := r.EventsOfKind(0, KindA, KindB)
	foldA(r, events)
	unrelated(r)
}
func foldA(r reader, events []event) {
	for _, e := range events {
		switch e.Kind {
		case KindA, KindB:
		}
	}
}
func unrelated(r reader) {
	for _, e := range other {
		if e.Kind == KindC {
		}
	}
}
`)
		if checked != 1 || len(mismatches) != 0 {
			t.Fatalf("got checked=%d mismatches=%v, want 1 and none", checked, mismatches)
		}
	})

	t.Run("selection resolves aliases and compares event values", func(t *testing.T) {
		checked, mismatches := checkSrc(`package sample
const KindA = "sample.a"
var projectedKinds = []string{"sample.a", "sample.b"}
var selectedKinds = projectedKinds
func read(r reader) {
	events, _ := r.EventsOfKind(0, selectedKinds...)
	for _, e := range events {
		switch e.Kind {
		case KindA, "sample.b":
		}
	}
}
`)
		if checked != 1 || len(mismatches) != 0 {
			t.Fatalf("got checked=%d mismatches=%v, want 1 and none", checked, mismatches)
		}
	})

	t.Run("helper missing a selected kind fails", func(t *testing.T) {
		_, mismatches := checkSrc(`package sample
func readA(r reader) {
	events, _ := r.EventsOfKind(0, KindA, KindB)
	foldA(events)
}
func foldA(events []event) {
	for _, e := range events {
		if e.Kind == KindA {
		}
	}
}
`)
		if len(mismatches) != 1 || mismatches[0] != "readA selects KindB but never reads it" {
			t.Fatalf("got mismatches=%v, want unread KindB", mismatches)
		}
	})

	t.Run("helper reading an unselected kind fails", func(t *testing.T) {
		_, mismatches := checkSrc(`package sample
func readA(r reader) {
	events, _ := r.EventsOfKind(0, KindA)
	foldA(events)
}
func foldA(events []event) {
	for _, e := range events {
		switch e.Kind {
		case KindA, KindB:
		}
	}
}
`)
		if len(mismatches) != 1 || mismatches[0] != "readA reads KindB but does not select it" {
			t.Fatalf("got mismatches=%v, want unselected KindB", mismatches)
		}
	})
}

// isEventKind answers whether x is e.Kind, the kind of the event a fold's loop is reading.
func isEventKind(x ast.Expr) bool {
	sel, ok := x.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Kind" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "e"
}

// On 2026-11-19 a pass planned 342 items and computed each one's input version (inputVersion)
// by folding the pending runs and the item faults afresh: 217 ms an item against the live
// store's 1.3 million events, 74 seconds a plan, which was nearly all of the loop's
// 95-second pass. A plan reads the event log a number of times that depends on neither the
// items it plans nor the worker records the log holds, and never reads the whole log.
func TestAPlanReadsTheLogABoundedNumberOfTimes(t *testing.T) {
	plan := func(items, flood int) (reads, whole int64) {
		ids := []string{}
		for i := 0; i < items; i++ {
			ids = append(ids, fmt.Sprintf("item-%d", i))
		}
		f, l := passFixture(t, ids...)
		workerRecordFlood(t, f, flood)
		reads, whole = store.EventLogReads(), store.WholeLogReads()
		if got := len(mustPlan(t, l)); got != items {
			t.Fatalf("the plan answered %d decisions for %d items", got, items)
		}
		return store.EventLogReads() - reads, store.WholeLogReads() - whole
	}
	fewReads, fewWhole := plan(2, 10)
	manyReads, manyWhole := plan(8, 400)
	if fewWhole != 0 || manyWhole != 0 {
		t.Fatalf("a plan read the whole event log %d and %d times; it reads the kinds it folds", fewWhole, manyWhole)
	}
	if manyReads != fewReads {
		t.Fatalf("a plan of 8 items over 400 worker records read the event log %d times, one of 2 items over 10 read it %d times; the reads must not grow with the items or the records", manyReads, fewReads)
	}
}

// A paused history fold must not prevent another writer from committing. This
// models the 6.147s application fold seen in PID 1703174, tx8075, without a
// large database or a timing assertion about how quickly the fold runs.
func TestAnApplicationFoldsPendingHistoryWithoutBlockingAnotherWriter(t *testing.T) {
	f, l := passFixture(t, "item-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	unsavedApplicationOutcome(t, f, l)
	writer, err := store.Open(context.Background(), l.cfg.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	var contentionErr error
	foldsUnderWrite := 0
	folds := 0
	l.cfg.PendingHistoryFoldHook = func() {
		folds++
		if store.HoldsWrite() {
			foldsUnderWrite++
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- writer.WriteTx(ctx, func(tx *store.Tx) error {
				id := "run-elsewhere-a1"
				_, err := tx.Append(event.Event{Kind: "run.child-session", ObjectType: "run", ObjectID: &id, Payload: []byte(`{"run_id":"run-elsewhere-a1","session_id":"child","turn_count":1}`), At: l.cfg.Now()})
				return err
			})
		}()
		if err := <-done; err != nil {
			contentionErr = err
		}
	}
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch claim: %v %v", ok, err)
	}
	if contentionErr != nil || foldsUnderWrite != 0 {
		t.Fatalf("writer could not commit during the paused fold: %v; folds under write: %d", contentionErr, foldsUnderWrite)
	}
	if folds != 1 {
		t.Fatalf("application folded pending history %d times, want one read-phase fold", folds)
	}
}

// Even an unsaved run.finish requires no second pending fold when availability
// classifies it. Keep it outside this item's history so it does not change its plan.
func unsavedApplicationOutcome(t *testing.T, f refusalLoopFixture, l *Loop) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{RunID: "run-elsewhere-a1", ItemID: "item-elsewhere", LaneID: "lane-elsewhere", Backend: "fixture", State: run.StateExited, ExitCode: countPtr(0), StartedAt: l.cfg.Now().Format(time.RFC3339), FinishedAt: l.cfg.Now().Format(time.RFC3339)})
	})
}

func TestAnApplicationThreadsPendingHistoryToParallelAvailability(t *testing.T) {
	f, l, _ := parallelFixture(t)
	p := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	unsavedApplicationOutcome(t, f, l)
	underWrite := 0
	folds := 0
	l.cfg.PendingHistoryFoldHook = func() {
		folds++
		if store.HoldsWrite() {
			underWrite++
		}
	}
	ok, work, err := l.applyPlan(context.Background(), p, base, l.cfg.Now())
	if err != nil || !ok || work == nil || len(work.Decision.Parallel) == 0 {
		t.Fatalf("parallel claim: %v %+v %v", ok, work, err)
	}
	if folds != 1 || underWrite != 0 {
		t.Fatalf("parallel claim folded history %d times, %d under write; want one outside write", folds, underWrite)
	}
}

func TestPendingHistoryHeadTracksOnlyFoldedKinds(t *testing.T) {
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, kind := range pendingHistoryKinds {
			id := "run-history-head"
			var seq int64
			var err error
			if kind == LegacyGateVerdictKind || kind == heavyproof.RedCapHeldKind {
				// LegacyGateVerdictKind and the retired drain.red-cap are intentionally unregistered;
				// historical rows exist in SQLite.
				res, execErr := tx.Exec(
					`INSERT INTO events(kind, object_type, object_id, payload, ts) VALUES (?, 'run', ?, '{}', ?)`,
					kind, id, l.cfg.Now().Unix(),
				)
				if execErr != nil {
					return execErr
				}
				seq, err = res.LastInsertId()
			} else {
				seq, err = tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &id, Payload: []byte(`{}`), At: l.cfg.Now()})
			}
			if err != nil {
				return err
			}
			head, err := pendingHistoryHead(tx.Reader())
			if err != nil {
				return err
			}
			if head != seq {
				t.Fatalf("%s did not advance pending history: head=%d seq=%d", kind, head, seq)
			}
		}
		head, err := pendingHistoryHead(tx.Reader())
		if err != nil {
			return err
		}
		id := "run-history-head"
		if _, err := tx.Append(event.Event{Kind: "run.child-session", ObjectType: "run", ObjectID: &id, Payload: []byte(`{}`), At: l.cfg.Now()}); err != nil {
			return err
		}
		after, err := pendingHistoryHead(tx.Reader())
		if after != head {
			t.Errorf("worker record advanced pending history: %d -> %d", head, after)
		}
		return err
	})
}

// An append between the snapshot and the writer invalidates it, including when
// it arrives between gathered attempts. It must not claim the competing lane,
// refresh history under the lock, or allocate a pass generation for a skipped plan.
func TestAnApplicationSkipsStalePendingHistory(t *testing.T) {
	for _, phase := range []string{"fold", "gathered-fetch"} {
		t.Run(phase, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			if s, err := store.Open(context.Background(), f.storePath, true); err != nil {
				t.Fatal(err)
			} else {
				seedRefusalItemWithBodyRef(t, s, "item-a", l.cfg.Now(), "briefs/item-a.md")
				s.Close()
			}
			p := mustPlan(t, l)[0]
			base := runGit(t, f.root, "rev-parse", TrunkRef)
			changed := false
			compete := func() {
				if changed {
					return
				}
				changed = true
				fixtureWrite(t, f, func(tx *store.Tx) error {
					d := p.decision
					d.ItemID = "item-other"
					r := *d.RunRequest
					r.RunID, r.ItemID = "run-other-a1", d.ItemID
					d.RunRequest = &r
					return appendEffect(tx, dispatchStartedKind, r.RunID, pendingWork{Decision: d, BaseSHA: base}, l.cfg.Now())
				})
			}
			folds := 0
			l.cfg.PendingHistoryFoldHook = func() {
				folds++
				if phase == "fold" {
					compete()
				}
			}
			if phase != "fold" {
				l.cfg.GatheredHooks.Record = func(string) { compete() }
			}
			generation := ""
			ok, work, err := l.applyPlanRecorded(context.Background(), p, &base, l.cfg.Now(), &generation)
			if err != nil || ok || work != nil || generation != "" || !changed {
				t.Fatalf("stale claim: applied=%v work=%+v generation=%q changed=%v err=%v", ok, work, generation, changed, err)
			}
			if folds != 1 {
				t.Fatalf("stale application refolded history %d times", folds)
			}
			l.cfg.PendingHistoryFoldHook, l.cfg.GatheredHooks.Record = nil, nil
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var claimed int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, dispatchStartedKind, p.decision.RunRequest.RunID).Scan(&claimed); err != nil {
					return err
				}
				if claimed != 0 {
					t.Error("stale dispatch was recorded")
				}
				leases, err := activeLeases(tx.Reader(), l.cfg.Now(), []string{p.decision.LaneID})
				if len(leases) != 0 {
					t.Error("stale dispatch leased the lane")
				}
				return err
			})
		})
	}
}

// A query that correlates the events table with each run row (`e.object_id=runs.run_id`)
// visits every event whose object is that run, and a run's events are mostly its worker
// records: on 2026-11-19 readPriorRuns's two such subqueries cost about 2 seconds a plan
// against the live store, a plan the loop makes at least once a pass. The planner reads the
// kinds it correlates by kind (EventsOfKind) and joins them to the runs in memory.
// Do not exempt shutdown spend: even one such query per loop can delay exit for minutes.
func TestNoPassQueryCorrelatesTheEventsWithEachRun(t *testing.T) {
	t.Parallel()
	correlated := regexp.MustCompile(`object_id\s*=\s*runs\.run_id`)
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if correlated.MatchString(line) {
				t.Errorf("%s line %d correlates the events with each run: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// With the narrow selected-event cache (store.CacheSelectedEvents), planning and applying
// a pass against a store flooded with large unselected run.child-session payloads must not
// retain those payloads in the in-process event cache.
func TestSelectedEventCacheDoesNotRetainUnselectedWorkerRecords(t *testing.T) {
	f, l := passFixture(t, "item-a")
	pad := strings.Repeat("x", 64*1024)
	const count = 400 // ~25.6 MB of unselected run.child-session payloads
	fixtureWrite(t, f, func(tx *store.Tx) error {
		id := "run-elsewhere-a1"
		for i := 0; i < count; i++ {
			body := fmt.Sprintf(`{"run_id":%q,"session_id":"%s-child-%d","pad":%q}`, id, id, i, pad)
			if _, err := tx.Append(event.Event{Kind: "run.child-session", ObjectType: "run", ObjectID: &id, Payload: []byte(body), At: time.Unix(int64(i), 0).UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	base := runGit(t, f.root, "rev-parse", TrunkRef)
	p := mustPlan(t, l)[0]
	if ok, _, err := l.applyPlan(context.Background(), p, base, l.cfg.Now()); err != nil || !ok {
		t.Fatalf("dispatch claim: %v %v", ok, err)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var retained int64
	if after.HeapAlloc > before.HeapAlloc {
		retained = int64(after.HeapAlloc - before.HeapAlloc)
	}
	// Retaining the 400 x 64 KB unselected payloads would hold >= 25 MB in eventCache.
	const limit = 12 * 1024 * 1024
	if retained >= limit {
		t.Fatalf("planning/applying retained %.1f MB of heap (limit %.1f MB); unselected worker records may be cached", float64(retained)/(1024*1024), float64(limit)/(1024*1024))
	}
}

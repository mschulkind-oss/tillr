package drain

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

	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
)

// hangingIndexCommand is an index command that records that it started and then never
// returns, as the real command did when the loop stopped on 2026-11-30.
func hangingIndexCommand(t *testing.T) (cmd []string, started string) {
	t.Helper()
	dir := t.TempDir()
	started = filepath.Join(dir, "started")
	script := filepath.Join(dir, "index.sh")
	body := "#!/bin/sh\n: > " + started + "\nexec sleep 3600\n"
	if err := writeForkSafe(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{script}, started
}

func waitForCondition(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A questions-index command that blocks forever must not stop a pass: the pass plans with
// the last good index, and the refresh runs on its own goroutine.
func TestHungIndexCommandDoesNotDelayPasses(t *testing.T) {
	f, l := passFixture(t, "item-a")
	_ = f
	cmd, started := hangingIndexCommand(t)
	l.cfg.QuestionsCmd = cmd
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		waitForCondition(t, "the refresh to end", func() bool { _, running := l.actors.IndexRefreshSince(); return !running })
	}()

	l.resetPassQuestions(ctx)
	l.startIndexRefresh(ctx, "abc123")
	waitForCondition(t, "the index command to start", func() bool { _, err := os.Stat(started); return err == nil })
	if _, running := l.actors.IndexRefreshSince(); !running {
		t.Fatal("refresh not marked running while the command hangs")
	}

	done := make(chan error, 1)
	go func() {
		for i := 0; i < 3; i++ {
			if _, _, err := l.passPlans(ctx, l.cfg.Now()); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(hangGuard):
		t.Fatal("a pass waited on the hung index command")
	}

	// A second refresh does not queue behind the hung one, and the pass record names the
	// state: no index yet, refresh still running.
	l.startIndexRefresh(ctx, "abc123")
	var timing PassTiming
	l.stampPassIndex(&timing)
	if timing.IndexRead || !timing.IndexRefreshing {
		t.Fatalf("pass timing after a hung refresh with no index: %+v", timing)
	}
}

func TestPassRecordNamesTheIndexAndItsAge(t *testing.T) {
	_, l := passFixture(t, "item-a")
	now := l.cfg.Now()
	snapshotQ := l.lastGoodSource().(*VantageQuestions)
	l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: snapshotQ, TrunkSHA: "abc123", ReadAt: now.Add(-90 * time.Second)})
	var timing PassTiming
	l.stampPassIndex(&timing)
	if !timing.IndexRead || timing.IndexSHA != "abc123" || timing.IndexAgeMS != 90_000 || timing.IndexRefreshing {
		t.Fatalf("pass timing: %+v", timing)
	}
}

// The pass path (the loop's finish-step handoff and its pass plans) runs inside a store
// read transaction, so it must never reach a subprocess. This walks the functions in
// package drain that the two roots reach by name and refuses any that starts a process or
// runs the questions-index command.
func TestPassPathStartsNoSubprocessInsideStoreTransaction(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					funcs[fn.Name.Name] = append(funcs[fn.Name.Name], fn)
				}
			}
		}
	}
	forbidden := func(call *ast.CallExpr) string {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok {
			return ""
		}
		name := pkgIdent.Name + "." + sel.Sel.Name
		switch name {
		case "exec.Command", "exec.CommandContext", "vantage.RunIndexCommand", "vantage.ReadVantageIndex":
			return name
		}
		return ""
	}
	// These are local git reads the finish-step handoff (no startRefs) already made before
	// the questions index was moved out of the pass; the pure pass takes the same answers
	// from startRefs instead. They are bounded, never the index command. Each is named so
	// that any other subprocess, and the index command above all, fails this test.
	knownGit := map[string]bool{"blockBodyAt": true, "checkAncestry": true, "notContainedCommits": true}
	seen := map[string]bool{}
	var violations []string
	var walk func(name string, via []string)
	walk = func(name string, via []string) {
		if seen[name] {
			return
		}
		seen[name] = true
		for _, fn := range funcs[name] {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if bad := forbidden(call); bad != "" && !(strings.HasPrefix(bad, "exec.") && knownGit[name]) {
					violations = append(violations, strings.Join(append(via, name), " -> ")+" calls "+bad)
				}
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					walk(fun.Name, append(via, name))
				case *ast.SelectorExpr:
					// Only Loop methods (receiver l) are followed: a bare method name
					// matches every type's method of that name and walks unrelated code.
					if recv, ok := fun.X.(*ast.Ident); ok && recv.Name == "l" {
						walk(fun.Sel.Name, append(via, name))
					}
				}
				return true
			})
		}
	}
	// takeCompletion and the steps before ReadTx are outside the transaction; the roots
	// below are what the transaction runs.
	walk("readPassPlans", nil)
	sort.Strings(violations)
	if len(violations) > 0 {
		t.Fatalf("the pass path reaches a subprocess inside a store read transaction:\n%s", strings.Join(violations, "\n"))
	}
}

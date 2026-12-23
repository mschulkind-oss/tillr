package main_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr-drain/internal/prepausecompact"
)

func TestAllDefinedHoldReasonsAreClassified(t *testing.T) {
	t.Parallel()
	// Success/settlement reasons share the Reason prefix but never hold work.
	nonHolds := map[string]bool{
		"ready": true, "failover": true, "seat-degraded": true,
		drain.ReasonRetry: true, "conflict-answered": true, drain.ReasonReturned: true,
		"item-already-terminal":       true,
		drain.ReasonRestagedStaleBase: true,
		// Dispatch reasons of the runs that answer a repeating-call ending.
		drain.ReasonRepeatingCallFresh: true,
		// endeddispose's ref-prune reasons ride drain.ended-work-pruned events, not holds.
		endeddispose.ReasonTrunkContains: true, endeddispose.ReasonCustodyTransferred: true, endeddispose.ReasonDisposedDrop: true,
		// capacity's idle-slot reasons ride drain.capacity events, not holds.
		capacity.ReasonTrunkRepairLock: true, capacity.ReasonPathFence: true, capacity.ReasonDependencyWait: true,
		capacity.ReasonOwnerWait: true, capacity.ReasonBackendAlarm: true, capacity.ReasonNoEligibleWork: true,
		capacity.ReasonOther: true,
		// prepausecompact's compaction-trigger reasons ride drain.prepause-compact events, not holds.
		prepausecompact.ReasonGateWait: true, prepausecompact.ReasonQuotaPause: true, prepausecompact.ReasonScalePause: true,
		// detachedpool's recovery reclaim and retention reasons ride the RecoveryReport and
		// drain.detached-slot-recovery events, not holds (docs/design/detached-slot-orphan-recovery.md D-DSOR5).
		"live-pool-owner": true, "live-process-holder": true, "missing-owner-lock": true,
		"ownership-inspection-failed": true, "non-owned-registration": true, "locked-worktree": true,
		"attached-branch": true, "dirty-worktree": true, "dirty-check-failed": true,
		"deferred-pass-cap": true, "remove-failed": true, "abandoned-detached-slot": true,
	}
	isActionHold := func(expr ast.Expr) bool {
		switch e := expr.(type) {
		case *ast.Ident:
			return e.Name == "ActionHold"
		case *ast.SelectorExpr:
			return e.Sel.Name == "ActionHold"
		}
		return false
	}
	dirs := []string{"./drain"}
	if entries, err := os.ReadDir("./internal"); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != "testinputs" {
				dirs = append(dirs, filepath.Join("./internal", entry.Name()))
			}
		}
	}
	files := map[string]*ast.File{}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		packages, err := parser.ParseDir(fset, dir, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, pkg := range packages {
			for name, file := range pkg.Files {
				if strings.HasSuffix(name, "_test.go") {
					continue
				}
				files[name] = file
			}
		}
	}
	for name, file := range files {
		checkLiteral := func(expr ast.Expr) {
			ast.Inspect(expr, func(n ast.Node) bool {
				if literal, ok := n.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					value, _ := strconv.Unquote(literal.Value)
					if value != "" && value != ": " && value != "\n" {
						t.Errorf("bare literal hold %q in %s; use a named constant", value, name)
					}
				}
				return true
			})
		}
		ast.Inspect(file, func(n ast.Node) bool {
			// Catch separately written Action and Reason assignments, not only tuples.
			if block, ok := n.(*ast.BlockStmt); ok {
				held := map[string]bool{}
				for _, stmt := range block.List {
					assign, ok := stmt.(*ast.AssignStmt)
					if !ok || len(assign.Lhs) != len(assign.Rhs) {
						continue
					}
					for i, lhs := range assign.Lhs {
						field, ok := lhs.(*ast.SelectorExpr)
						if !ok {
							continue
						}
						owner, ok := field.X.(*ast.Ident)
						if !ok {
							continue
						}
						if field.Sel.Name == "Action" {
							held[owner.Name] = isActionHold(assign.Rhs[i])
						}
						if field.Sel.Name == "Reason" && held[owner.Name] {
							checkLiteral(assign.Rhs[i])
						}
					}
				}
			}
			if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Lhs) == len(assign.Rhs) {
				holds := false
				for _, expr := range assign.Rhs {
					if isActionHold(expr) {
						holds = true
					}
				}
				if holds {
					for i, lhs := range assign.Lhs {
						if field, ok := lhs.(*ast.SelectorExpr); ok && field.Sel.Name == "Reason" {
							checkLiteral(assign.Rhs[i])
						}
					}
				}
			}
			if literal, ok := n.(*ast.CompositeLit); ok {
				holds := false
				var reason ast.Expr
				for _, expr := range literal.Elts {
					if entry, ok := expr.(*ast.KeyValueExpr); ok {
						key, ok := entry.Key.(*ast.Ident)
						if !ok {
							continue
						}
						if key.Name == "Action" {
							if isActionHold(entry.Value) {
								holds = true
							}
						}
						if key.Name == "Reason" {
							reason = entry.Value
						}
					}
				}
				if holds && reason != nil {
					checkLiteral(reason)
				}
			}
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, id := range spec.Names {
				if !strings.HasPrefix(id.Name, "Reason") || i >= len(spec.Values) {
					continue
				}
				literal, ok := spec.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					continue
				}
				reason, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				_, landing := docintake.LandingHolds[reason]
				_, general := docintake.GeneralHolds[reason]
				if landing && general {
					t.Errorf("%s is classified twice", reason)
				}
				if !landing && !general && !nonHolds[reason] {
					t.Errorf("%s (%s) is an unclassified reason", reason, name)
				}
			}
			return true
		})
	}
	for name, reason := range allExportedReasons(t) {
		_, landing := docintake.LandingHolds[reason]
		_, general := docintake.GeneralHolds[reason]
		if landing && general {
			t.Errorf("%s (%s) is classified twice", reason, name)
		}
		if !landing && !general && !nonHolds[reason] {
			t.Errorf("%s (%s) is an unclassified reason", reason, name)
		}
	}
}

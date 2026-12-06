package drain

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/capacity"
	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAllDefinedHoldReasonsAreClassified(t *testing.T) {
	t.Parallel()
	// Success/settlement reasons share the Reason prefix but never hold work.
	nonHolds := map[string]bool{
		"ready": true, "failover": true, "seat-degraded": true,
		ReasonRetry: true, "conflict-answered": true, ReasonReturned: true,
		"item-already-terminal": true,
		ReasonRestagedStaleBase: true,
		// Dispatch reasons of the runs that answer a repeating-call ending.
		ReasonRepeatingCallFresh: true,
		// endeddispose's ref-prune reasons ride drain.ended-work-pruned events, not holds.
		endeddispose.ReasonTrunkContains: true, endeddispose.ReasonCustodyTransferred: true, endeddispose.ReasonDisposedDrop: true,
		// capacity's idle-slot reasons ride drain.capacity events, not holds.
		capacity.ReasonTrunkRepairLock: true, capacity.ReasonPathFence: true, capacity.ReasonDependencyWait: true,
		capacity.ReasonOwnerWait: true, capacity.ReasonBackendAlarm: true, capacity.ReasonNoEligibleWork: true,
		capacity.ReasonOther: true,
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
	dirs := []string{"."}
	if entries, err := os.ReadDir("../internal"); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != "testinputs" {
				dirs = append(dirs, filepath.Join("../internal", entry.Name()))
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
				_, landing := landingHolds[reason]
				_, general := generalHolds[reason]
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
		_, landing := landingHolds[reason]
		_, general := generalHolds[reason]
		if landing && general {
			t.Errorf("%s (%s) is classified twice", reason, name)
		}
		if !landing && !general && !nonHolds[reason] {
			t.Errorf("%s (%s) is an unclassified reason", reason, name)
		}
	}
}

func TestDefinitionReplacementInvalidatesPlannedDispatch(t *testing.T) {
	f, l := passFixture(t, "item-a")
	plans, _, err := l.passPlans(context.Background(), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	if plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial: %+v", plans[0])
	}
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	d.States = append(d.States, "custom-ready")
	d.Ready = "custom-ready"
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	ok, _, err := l.applyPlan(context.Background(), plans[0], runGit(t, f.root, "rev-parse", TrunkRef), l.cfg.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("claimed dispatch planned under the replaced definition")
	}
}

func TestConflictAnswerUsesDefinitionBlockedState(t *testing.T) {
	f, l := designQuotaFixture(t)
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := defaultDefinition()
	d.States = append(d.States, "waiting-for-answer")
	d.Transitions = append(d.Transitions,
		definition.Transition{From: "in-queue", To: "waiting-for-answer"},
		definition.Transition{From: "blocked", To: "waiting-for-answer"},
	)
	d.Blocked = "waiting-for-answer"
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-a'`, d.Blocked)
		return err
	})
	got := mustPlan(t, l)[0].decision
	if got.Action != ActionDispatch || got.Seat != "design" || got.ConflictID != "conflict-a" {
		t.Fatalf("custom blocked state lost its conflict answer: %+v", got)
	}
	d.Completes, d.Prerequisites = "hook", nil
	d.Hooks = &definition.Hooks{Argv: []string{"hook"}, Names: []string{"complete-item"}}
	raw, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	got = mustPlan(t, l)[0].decision
	if got.Action != ActionHold || got.Reason != ReasonBlocked {
		t.Fatalf("hook definition routed a landing conflict: %+v", got)
	}
}

func TestDocumentOnlyPrerequisiteFailsClosed(t *testing.T) {
	t.Parallel()
	d := defaultDefinition()
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument}
	p := planner{definition: &d}
	row := itemRow{ItemID: "item-a", DesignDoc: "docs/a.md"}
	if got := p.questionState(row); got.reason != ReasonDesignDocMissing {
		t.Fatalf("absence of a reader admitted unchecked document: %+v", got)
	}
}

func TestLandingHoldsRequireLandingDefinition(t *testing.T) {
	t.Parallel()
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	if holdEnabled(d, ReasonNoFence+": detail") {
		t.Error("default Git definition enables the legacy fence prerequisite")
	}
	d.Prerequisites = append(d.Prerequisites, definition.PrerequisiteFence)
	for reason := range landingHolds {
		if !holdEnabled(d, reason+": detail") {
			t.Errorf("Git definition lost %s", reason)
		}
	}
	d.Completes = "hook"
	for reason := range landingHolds {
		if holdEnabled(d, reason+": detail") {
			t.Errorf("hook definition permits %s", reason)
		}
	}
	d.Completes, d.Prerequisites = "landing", nil
	for _, reason := range []string{ReasonNoFence, ReasonTrunkPathDirty, ReasonQuestionOpen, ReasonQuestionsUnknown, ReasonDesignDocMissing, "design-under-comment", ReasonTriageNoBlock} {
		if holdEnabled(d, reason) {
			t.Errorf("unselected prerequisite permits %s", reason)
		}
	}
}

func TestPendingLandingHoldsAreDefinitionScoped(t *testing.T) {
	t.Parallel()
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	d.Completes, d.Prerequisites = "hook", nil
	original := &pendingWork{RepairHold: &repairHold{}, GateStall: &gateStallHold{}, RedCapHold: &redCapHold{}, DirtyHold: &dirtyHold{}, Gated: true}
	got := definitionWork(d, original)
	if got.RepairHold != nil || got.GateStall != nil || got.RedCapHold != nil || got.DirtyHold != nil || got.Gated {
		t.Fatalf("landing holds retained: %+v", got)
	}
	if original.RepairHold == nil || original.DirtyHold == nil || !original.Gated {
		t.Fatal("mutated pending work")
	}
}

func TestDurableLandingHoldRejectsHookDefinition(t *testing.T) {
	f, l := passFixture(t, "item-a")
	s, err := store.Open(context.Background(), f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	d.Name, d.Completes = "findings", "hook"
	d.Hooks = &definition.Hooks{Argv: []string{"hook"}, Names: []string{"complete-item"}}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(context.Background(), s, raw); err != nil {
		t.Fatal(err)
	}
	for reason := range landingHolds {
		err := l.holdItemFault(context.Background(), Candidate{ItemID: "item-a"}, reason, "incompatible path")
		if err == nil || !strings.Contains(err.Error(), "does not enable hold") {
			t.Fatalf("%s: %v", reason, err)
		}
		err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
			return recordDirtyDecision(tx, Decision{ItemID: "item-a", Action: ActionHold, Reason: reason}, time.Unix(0, 0))
		})
		if err == nil || !strings.Contains(err.Error(), "does not enable hold") {
			t.Fatalf("decision %s: %v", reason, err)
		}
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		holds, err := ReadItemFaults(r)
		if len(holds) != 0 {
			t.Fatalf("disabled holds persisted: %+v", holds)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

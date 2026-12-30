package main_test

// The drain's contract tests (docs/design/tillr-utility-contracts.md, section 5 and 6).
// They rebuild every file under contract/ through the real drain code, in this
// process, and compare it with what is committed. Setting TILLR_CONTRACT_UPDATE=1
// rewrites the files; that rewrite is a contract change and lands with its consumers.
//
// The tests live in the root package because the drain package may not be imported
// from a subpackage (TestArchitecture, D-GR47).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/escalation"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const contractClock = "2026-11-16T00:00:00Z"

var buildStamp = regexp.MustCompile(`"tillr_build": "[^"]*"`)

func updatingContract() bool { return os.Getenv("TILLR_CONTRACT_UPDATE") == "1" }

// checkContractFile compares want with the committed file, or rewrites it in update mode.
func checkContractFile(t *testing.T, rel string, want []byte) {
	t.Helper()
	path := filepath.Join("contract", filepath.FromSlash(rel))
	if updatingContract() {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("contract/%s is missing: %v (rewrite with TILLR_CONTRACT_UPDATE=1; that is a contract change)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("contract/%s differs from what tillr-drain now produces; consumers named in contract/provides read it. Restore the behavior, or rewrite with TILLR_CONTRACT_UPDATE=1 and change every consumer in the same commit.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func nameSet(names []string) []byte {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	return []byte(strings.Join(sorted, "\n") + "\n")
}

func readNameSet(t *testing.T, rel string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("contract", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// The four name sets are the closed lists consumers match on (P5).
func TestContractNameSets(t *testing.T) {
	reasons := make([]string, 0, len(holdrules.Rules))
	for reason := range holdrules.Rules {
		reasons = append(reasons, reason)
	}
	movers := map[string]bool{
		// conflict-whale and HandlerWhale holds route to whale.
		"whale": true,
		// Rung-owner handlers in holdrules and the why planner still name the owner (e.g. "owner; supply the loop's --policy file").
		"owner": true,
	}
	for _, kind := range drain.ObstacleKinds() {
		movers[obstacles.NewHold("i", "r", kind, nil, []string{"c"}, "", nil).Mover] = true
	}
	moverNames := make([]string, 0, len(movers))
	for m := range movers {
		moverNames = append(moverNames, m)
	}
	var eventKinds []string
	for _, k := range event.Kinds() {
		if strings.HasPrefix(k.Name, "drain.") {
			eventKinds = append(eventKinds, k.Name)
		}
	}
	checkContractFile(t, "names/event-kinds.txt", nameSet(eventKinds))
	checkContractFile(t, "names/hold-reasons.txt", nameSet(reasons))
	checkContractFile(t, "names/hold-classes.txt", nameSet(holdrules.Classes))
	checkContractFile(t, "names/mover-owners.txt", nameSet(moverNames))
	checkContractFile(t, "names/obstacle-kinds.txt", nameSet(drain.ObstacleKinds()))
}

// Every class a rule names is a listed class, and every listed class is used by a rule or
// is the alarm class the planner writes directly. This is the walk the view's suite held
// (RI-07): the hold-rule table is the drain's, so the drain proves it.
func TestContractEveryHoldReasonHasARule(t *testing.T) {
	classes := map[string]bool{}
	for _, c := range readNameSet(t, "names/hold-classes.txt") {
		classes[c] = true
	}
	used := map[string]bool{}
	for _, reason := range readNameSet(t, "names/hold-reasons.txt") {
		rule := holdrules.For(reason)
		if rule == holdrules.Unknown || !classes[rule.Class] || rule.Where == "" || rule.Mover == "" {
			t.Errorf("hold reason %q has no complete rule: %+v", reason, rule)
		}
		used[rule.Class] = true
	}
	for class := range classes {
		if !used[class] {
			t.Errorf("hold class %q has no hold reason", class)
		}
	}
	// A recorded reason with no row stays unclassified, never guessed.
	if got := holdrules.For("reason-no-row-exists"); got != holdrules.Unknown {
		t.Errorf("an unlisted reason resolved to %+v, want the unknown rule", got)
	}
}

// The hold-rules record carries one row for every reason, so every hold class has an example
// even where the planner needs a live system to write that reason.
func TestContractHoldRulesRecord(t *testing.T) {
	type row struct {
		Reason      string                `json:"reason"`
		Class       string                `json:"class"`
		Where       string                `json:"where"`
		Mover       string                `json:"mover"`
		HandlerKind holdrules.HandlerKind `json:"handler_kind"`
		HandlerID   string                `json:"handler_id"`
		Bucket      holdrules.Bucket      `json:"bucket"`
		NextMover   holdrules.NextMover   `json:"next_mover"`
	}
	var rows []row
	for _, reason := range readNameSet(t, "names/hold-reasons.txt") {
		r := holdrules.For(reason)
		rows = append(rows, row{reason, r.Class, r.Where, r.Mover, r.HandlerKind, r.HandlerID, r.Bucket, r.NextMover})
	}
	raw, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "holds/hold-rules.json", append(raw, '\n'))
}

// Each listed reader symbol is an exported top-level declaration of its package, so a
// rename or removal fails here before the view's build does (RI-07).
func TestContractReaderSymbols(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("contract", "readers", "*.txt"))
	if err != nil || len(files) != 20 {
		t.Fatalf("want twenty reader lists, got %d (%v)", len(files), err)
	}
	for _, file := range files {
		pkg := strings.TrimSuffix(filepath.Base(file), ".txt")
		declared := exportedNames(t, pkg)
		for _, symbol := range readNameSet(t, "readers/"+filepath.Base(file)) {
			if !declared[symbol] {
				t.Errorf("contract/readers/%s lists %s, which package %s no longer exports", pkg, symbol, pkg)
			}
		}
	}
}

func exportedNames(t *testing.T, pkg string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, pkg, func(fi os.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatalf("reading package %s: %v", pkg, err)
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
							names[s.Name.Name] = s.Name.IsExported() || names[s.Name.Name]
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

type whyExample struct {
	name   string
	items  []string
	noPol  bool
	holdOf string // an obstacle kind to record as held on item "held"
}

func contractPolicy(t *testing.T) *drain.Policy {
	t.Helper()
	ref := filepath.Join(scratch(t, "policy"), "policy.json")
	writeFile(t, ref, `{"default_backend":"fixture","preference":["fixture"],"max_failovers":1,"backends":{"fixture":{"adapter":"true","model":"fixture-model","effort":"low","timeout_seconds":60}}}`)
	raw, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	var p drain.Policy
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func obstacleFields(kind string) (map[string]string, []string) {
	switch kind {
	case drain.ObstacleAccess:
		return map[string]string{"MISSING": "host credential for test registry", "EVIDENCE": "exit 1: no credentials configured"}, nil
	case drain.ObstacleOwner:
		return map[string]string{"QUESTION": "which of the two designs?"}, nil
	case drain.ObstacleTrunk:
		return map[string]string{"CHECKS": "go-test-fixture", "BASE": "0123456789abcdef"}, []string{"go-test-fixture"}
	case drain.ObstacleTooling:
		return map[string]string{"COMMAND": "fixture-tool --run", "EVIDENCE": "exit 2: missing binary", "PATHS": "tools/fixture/"}, nil
	case drain.ObstacleSeat:
		return map[string]string{"TRIED": "one edit", "MISSING": "a wider change"}, nil
	default:
		return map[string]string{"CRITERIA": "c1", "EVIDENCE": "the item contradicts the tree"}, nil
	}
}

func buildWhyExample(t *testing.T, ex whyExample, p *drain.Policy) []byte {
	t.Helper()
	path := fixture(t, ex.items...)
	if ex.holdOf != "" {
		fields, checks := obstacleFields(ex.holdOf)
		hold := obstacles.NewHold("held", "run-held-a1", ex.holdOf, fields, checks, "0123456789abcdef", nil)
		body, err := json.Marshal(hold)
		if err != nil {
			t.Fatal(err)
		}
		s, err := store.Open(context.Background(), path, true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		at, _ := time.Parse(time.RFC3339, contractClock)
		id := "held"
		err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: obstacles.HeldKind, ObjectType: "item", ObjectID: &id, Payload: body, At: at.Add(-time.Hour)})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if ex.noPol {
		p = nil
	}
	r, err := store.OpenRead(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var answer drain.WhyAnswer
	err = r.ReadTx(context.Background(), func(rd *store.Reader) error {
		lanes := []string{"lane-1"}
		var err error
		answer, err = drain.Why(rd, drain.Pass{Now: contractClock, AvailableLanes: &lanes, ItemWorktrees: true}, p, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(answer, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	// The build stamp in a run request names the binary that planned it, so it is fixed here.
	raw = buildStamp.ReplaceAll(raw, []byte(`"tillr_build": "fixed-build"`))
	return append(raw, '\n')
}

// The why record, byte for byte, in the situations a consumer draws: the empty queue, a full
// one, a queue with no policy, and one held item for each obstacle kind.
func TestContractWhyExamples(t *testing.T) {
	p := contractPolicy(t)
	examples := []whyExample{
		{name: "empty-queue"},
		{name: "full-queue", items: []string{
			itemRecordRanked("ready", "in-queue", "a"),
			itemRecordRanked("blocked", "in-queue", "b", "ready"),
			itemRecordRanked("second-ready", "in-queue", "c"),
			itemRecord("landed", "landed"),
			itemRecord("resolved", "resolved-elsewhere"),
		}},
		{name: "no-policy", noPol: true, items: []string{itemRecordRanked("ready", "in-queue", "a")}},
	}
	for _, kind := range drain.ObstacleKinds() {
		examples = append(examples, whyExample{name: "obstacle-" + kind, holdOf: kind, items: []string{itemRecordRanked("held", "in-queue", "a")}})
	}
	for _, ex := range examples {
		t.Run(ex.name, func(t *testing.T) {
			got := buildWhyExample(t, ex, p)
			if again := buildWhyExample(t, ex, p); !bytes.Equal(got, again) {
				t.Fatalf("the %s example is not byte-stable across two builds", ex.name)
			}
			checkContractFile(t, "why/"+ex.name+"/why.json", got)
		})
	}
}

// Every obstacle kind and every hold class that the planner can write from a stored hold has
// a why example: a class in a name set with no example anywhere would be unpinned.
func TestContractEveryObstacleKindHasAnExample(t *testing.T) {
	for _, kind := range readNameSet(t, "names/obstacle-kinds.txt") {
		if _, err := os.Stat(filepath.Join("contract", "why", "obstacle-"+kind, "why.json")); err != nil {
			t.Errorf("obstacle kind %q has no why example: %v", kind, err)
		}
	}
}

// The retry command, the two acknowledgment names a retry accepts and the adapter's wall
// exit are the drain's; tillr-item reads them (RI-24) so it can refuse a direct
// blocked-to-queue move and print the one command the drain accepts.
func TestContractRetryNames(t *testing.T) {
	checkContractFile(t, "names/retry-commands.txt", nameSet([]string{
		desk.RetryCommand("<item>", "<run>", ""),
		desk.RetryCommand("<item>", "<run>", "<acknowledgment>"),
	}))
	checkContractFile(t, "names/acknowledgment-names.txt", nameSet([]string{drain.RetryAckGateFailed, drain.RetryAckUnjudged}))
	checkContractFile(t, "names/adapter-wall-exit.txt", []byte(strconv.Itoa(policy.AdapterWallExit)+"\n"))
}

// Every table and event kind the drain lists as provided exists: a table has its CREATE
// TABLE in the drain's production source, and an event kind is registered by the drain.
func TestContractProvidedTablesAndEvents(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("contract", "provides"))
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	err = filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "contract" || strings.HasPrefix(d.Name(), ".")) && path != "." {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			source.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, k := range event.Kinds() {
		kinds[k.Name] = true
	}
	seen := 0
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		switch fields[0] {
		case "table":
			seen++
			if !regexp.MustCompile(`(?i)CREATE TABLE (IF NOT EXISTS )?` + regexp.QuoteMeta(fields[1]) + `\b`).MatchString(source.String()) {
				t.Errorf("provides table %s: no CREATE TABLE in the drain's source", fields[1])
			}
		case "event":
			seen++
			if !kinds[fields[1]] {
				t.Errorf("provides event %s: the drain registers no such kind", fields[1])
			}
		}
	}
	if seen == 0 {
		t.Fatal("contract/provides lists no table or event entry")
	}
}

// drainProductionFiles lists every non-test Go file of the drain module outside contract/.
func drainProductionFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (d.Name() == "contract" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// The drain calls only names tillr-item lists for the item package (RI-22, RI-23): a
// selector on the package that is missing from contract/readers/item.txt is a name the item
// utility never promised.
func TestContractItemPackageNamesAreListed(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "tillr-item", "contract", "readers", "item.txt"))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, name := range strings.Fields(string(raw)) {
		listed[name] = true
	}
	fset := token.NewFileSet()
	for _, path := range drainProductionFiles(t) {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		local := ""
		for _, imp := range file.Imports {
			if imp.Path.Value == `"github.com/mschulkind-oss/tillr-item/item"` {
				local = "item"
				if imp.Name != nil {
					local = imp.Name.Name
				}
			}
		}
		if local == "" {
			continue
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == local && id.Obj == nil && !listed[sel.Sel.Name] {
				t.Errorf("%s: %s.%s is not listed in tillr-item/contract/readers/item.txt", path, local, sel.Sel.Name)
			}
			return true
		})
	}
}

// No production file of the drain writes the tables RI-22 names (items, item_criteria,
// comment_intake, comment_intake_documents): each such write goes through a listed function
// of the item package. The other item tables the drain still writes (item_edges,
// item_followups, split_calls, request_rewrite_calls) are not RI-22's.
func TestContractDrainWritesNoItemTable(t *testing.T) {
	tables := []string{"items", "item_criteria", "comment_intake", "comment_intake_documents"}
	write := regexp.MustCompile(`(?is)\b(INSERT\s+(OR\s+\w+\s+)?INTO|UPDATE|DELETE\s+FROM)\s+(` + strings.Join(tables, "|") + `)\b`)
	fset := token.NewFileSet()
	for _, path := range drainProductionFiles(t) {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(lit.Value); err == nil && write.MatchString(s) {
				t.Errorf("%s: writes a tillr-item table: %s", path, write.FindString(s))
			}
			return true
		})
	}
}

// TestNoUnapprovedDirectOwnerWaitingOn enforces D16/D19: no non-test Go file under
// tools/tillr-drain/ may assign WaitingOn = "owner" outside the narrow owner-only
// helpers and RouteEscalation's no-whale fallback.
func TestNoUnapprovedDirectOwnerWaitingOn(t *testing.T) {
	allow := map[string]bool{
		"drain/blocked.go:recordBlockAnswerWith":                    true,
		"drain/owner_question.go:publishPilotRecoveryOwnerQuestion": true,
		"drain/owner_question.go:recordOwnerQuestionEmptyCut":       true,
		"internal/amendment/left_undone.go:MarkLeftUndoneOwner":     true,
		"internal/amendment/settle.go:MarkCallOwner":                true,
		"internal/escalation/whale.go:RouteEscalation":              true,
	}
	isOwnerLit := func(expr ast.Expr) bool {
		lit, ok := expr.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		s, err := strconv.Unquote(lit.Value)
		return err == nil && s == "owner"
	}
	fset := token.NewFileSet()
	for _, path := range drainProductionFiles(t) {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		slash := filepath.ToSlash(path)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := slash + ":" + fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.AssignStmt:
					for i, lhs := range node.Lhs {
						if i >= len(node.Rhs) {
							break
						}
						if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "WaitingOn" && isOwnerLit(node.Rhs[i]) {
							if !allow[key] {
								pos := fset.Position(node.Pos())
								t.Errorf("%s:%d: unapproved direct WaitingOn = \"owner\" in %s", slash, pos.Line, fn.Name.Name)
							}
						}
					}
				case *ast.KeyValueExpr:
					if id, ok := node.Key.(*ast.Ident); ok && id.Name == "WaitingOn" && isOwnerLit(node.Value) {
						if !allow[key] {
							pos := fset.Position(node.Pos())
							t.Errorf("%s:%d: unapproved direct WaitingOn: \"owner\" in %s", slash, pos.Line, fn.Name.Name)
						}
					}
				}
				return true
			})
		}
	}
}

// TestContractEveryNonTerminalStateHasExecutableHandler enforces D17/D19:
// every non-terminal item state, every non-terminal conflict status, and every
// hold reason in holdrules.Rules maps to a live executable handler, prose-only
// "drain;" movers without a registered LoopHandlerRegistry function are refused,
// and any HandlerHistory reason is AST-verified to have zero live writers.
func TestContractEveryNonTerminalStateHasExecutableHandler(t *testing.T) {
	def, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	itemHandlers := drain.ItemStateHandlers()
	if bad := escalation.NilEntries(itemHandlers); len(bad) != 0 {
		t.Fatalf("ItemStateHandlers has nil entries: %v", bad)
	}
	for _, state := range def.AllStates() {
		if slices.Contains(def.AllFinished(), state) {
			continue
		}
		if h, ok := itemHandlers[state]; !ok || !h.Bound() {
			t.Errorf("non-terminal item state %q lacks a bound executable handler", state)
		}
	}

	conflictHandlers := drain.ConflictStateHandlers()
	if bad := escalation.NilEntries(conflictHandlers); len(bad) != 0 {
		t.Fatalf("ConflictStateHandlers has nil entries: %v", bad)
	}
	for _, status := range []string{"raised", "awaiting", "whale", "owner", "question", "answered"} {
		if h, ok := conflictHandlers[status]; !ok || !h.Bound() {
			t.Errorf("non-terminal conflict status %q lacks a bound executable handler", status)
		}
	}
	if _, ok := conflictHandlers["closed"]; ok {
		t.Errorf("terminal conflict status \"closed\" should not appear in ConflictStateHandlers")
	}
	whaleRoute := escalation.RouteEscalation(escalation.Input{Whale: true})
	noWhaleRoute := escalation.RouteEscalation(escalation.Input{Whale: false})
	for name, route := range map[string]escalation.Route{"whale attached": whaleRoute, "no whale": noWhaleRoute} {
		if route.WaitingOn != "design" || route.Status != "raised" || route.Mover != "" {
			t.Errorf("%s route = %+v, want raised/design without a person waiter", name, route)
		}
	}
	if drain.ReasonConflictWhale == drain.ReasonConflictOwner {
		t.Errorf("ReasonConflictWhale (%q) must be distinct from ReasonConflictOwner (%q)", drain.ReasonConflictWhale, drain.ReasonConflictOwner)
	}

	loopHandlers := drain.LoopHandlerRegistry()
	if bad := escalation.NilEntries(loopHandlers); len(bad) != 0 {
		t.Fatalf("LoopHandlerRegistry has nil entries: %v", bad)
	}
	seatHandlers := drain.SeatHandlerRegistry()
	if bad := escalation.NilEntries(seatHandlers); len(bad) != 0 {
		t.Fatalf("SeatHandlerRegistry has nil entries: %v", bad)
	}

	validKinds := map[holdrules.HandlerKind]bool{}
	for _, k := range holdrules.HandlerKinds {
		validKinds[k] = true
	}

	var historyReasons []string
	for reason, rule := range holdrules.Rules {
		if !validKinds[rule.HandlerKind] {
			t.Errorf("%s: HandlerKind %q is not in closed HandlerKinds", reason, rule.HandlerKind)
			continue
		}
		if rule.HandlerID == "" {
			t.Errorf("%s: empty HandlerID", reason)
			continue
		}
		if strings.HasPrefix(rule.Mover, "drain;") {
			if rule.HandlerKind != holdrules.HandlerDrain {
				t.Errorf("%s: \"drain;\" mover has HandlerKind %q, want %q", reason, rule.HandlerKind, holdrules.HandlerDrain)
			} else if h, ok := loopHandlers[rule.HandlerID]; !ok || !h.Bound() {
				t.Errorf("%s: \"drain;\" mover names %q which is missing or nil in LoopHandlerRegistry", reason, rule.HandlerID)
			}
		}
		switch rule.HandlerKind {
		case holdrules.HandlerDrain:
			if h, ok := loopHandlers[rule.HandlerID]; !ok || !h.Bound() {
				t.Errorf("%s: HandlerDrain %q is missing or nil in LoopHandlerRegistry", reason, rule.HandlerID)
			}
		case holdrules.HandlerWorker, holdrules.HandlerDesigner:
			if h, ok := seatHandlers[rule.HandlerID]; !ok || !h.Bound() {
				t.Errorf("%s: %s handler %q is missing or nil in SeatHandlerRegistry", reason, rule.HandlerKind, rule.HandlerID)
			}
		case holdrules.HandlerWhale:
			if rule.HandlerID != "rung:whale" {
				t.Errorf("%s: HandlerWhale has HandlerID %q, want \"rung:whale\"", reason, rule.HandlerID)
			}
		case holdrules.HandlerOwner:
			if !slices.Contains(holdrules.OwnerHandlerIDs, rule.HandlerID) {
				t.Errorf("%s: HandlerOwner %q is outside OwnerHandlerIDs", reason, rule.HandlerID)
			}
		case holdrules.HandlerHistory:
			if rule.HandlerID != holdrules.HandlerRetired {
				t.Errorf("%s: HandlerHistory has HandlerID %q, want %q", reason, rule.HandlerID, holdrules.HandlerRetired)
			}
			historyReasons = append(historyReasons, reason)
		}
	}

	if len(historyReasons) > 0 {
		if writers := findHistoryReasonWriters(t, historyReasons); len(writers) > 0 {
			for _, w := range writers {
				t.Errorf("HandlerHistory reason has a live production writer: %s", w)
			}
		}
	}

	t.Run("history-ast-negative-control", func(t *testing.T) {
		writers := findHistoryReasonWriters(t, []string{drain.ReasonNodeAnswerUnread})
		if len(writers) == 0 {
			t.Fatalf("negative control failed: expected AST scanner to catch live writer for %q", drain.ReasonNodeAnswerUnread)
		}
		foundWorkflowOrder := false
		for _, w := range writers {
			if strings.Contains(w, "drain/workflow_order.go:") {
				foundWorkflowOrder = true
				break
			}
		}
		if !foundWorkflowOrder {
			t.Errorf("negative control writers = %v, want a hit in drain/workflow_order.go", writers)
		}
	})
}

// findHistoryReasonWriters AST-scans all production Go files in tools/tillr-drain/
// (excluding holdrules/ which is the rule table itself) for any function body that
// constructs or emits one of the given hold reasons, ignoring pure equality
// comparisons and switch case labels used when reading historical rows.
func findHistoryReasonWriters(t *testing.T, reasons []string) []string {
	t.Helper()
	reasonSet := make(map[string]bool, len(reasons))
	for _, r := range reasons {
		reasonSet[r] = true
	}

	fset := token.NewFileSet()
	prodFiles := drainProductionFiles(t)
	parsed := make(map[string]*ast.File, len(prodFiles))
	constNames := map[string]bool{}

	for _, path := range prodFiles {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed[path] = file
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil && reasonSet[s] {
							constNames[name.Name] = true
						}
					}
				}
			}
		}
	}
	// Propagate constant aliases (e.g. drain/docintake_bridge.go: ReasonX = docintake.ReasonX).
	for changed := true; changed; {
		changed = false
		for _, file := range parsed {
			for _, decl := range file.Decls {
				gen, ok := decl.(*ast.GenDecl)
				if !ok || gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if i >= len(vs.Values) || constNames[name.Name] {
							continue
						}
						switch v := vs.Values[i].(type) {
						case *ast.Ident:
							if constNames[v.Name] {
								constNames[name.Name] = true
								changed = true
							}
						case *ast.SelectorExpr:
							if constNames[v.Sel.Name] {
								constNames[name.Name] = true
								changed = true
							}
						}
					}
				}
			}
		}
	}

	var hits []string
	for _, path := range prodFiles {
		slash := filepath.ToSlash(path)
		if strings.HasPrefix(slash, "holdrules/") {
			continue
		}
		file := parsed[path]
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var stack []ast.Node
			var inspect func(ast.Node) bool
			inspect = func(n ast.Node) bool {
				if n == nil {
					return false
				}
				stack = append(stack, n)
				defer func() { stack = stack[:len(stack)-1] }()

				inComparisonOrCase := func() bool {
					if len(stack) < 2 {
						return false
					}
					parent := stack[len(stack)-2]
					switch p := parent.(type) {
					case *ast.BinaryExpr:
						return p.Op == token.EQL || p.Op == token.NEQ
					case *ast.CaseClause:
						return true
					}
					return false
				}

				switch node := n.(type) {
				case *ast.Ident:
					if constNames[node.Name] && !inComparisonOrCase() {
						pos := fset.Position(node.Pos())
						hits = append(hits, slash+":"+strconv.Itoa(pos.Line)+":"+fn.Name.Name+"("+node.Name+")")
					}
				case *ast.SelectorExpr:
					if constNames[node.Sel.Name] && !inComparisonOrCase() {
						pos := fset.Position(node.Pos())
						hits = append(hits, slash+":"+strconv.Itoa(pos.Line)+":"+fn.Name.Name+"("+node.Sel.Name+")")
						return false
					}
				case *ast.BasicLit:
					if node.Kind == token.STRING && !inComparisonOrCase() {
						if s, err := strconv.Unquote(node.Value); err == nil && reasonSet[s] {
							pos := fset.Position(node.Pos())
							hits = append(hits, slash+":"+strconv.Itoa(pos.Line)+":"+fn.Name.Name+"("+node.Value+")")
						}
					}
				}
				return true
			}
			ast.Inspect(fn.Body, inspect)
		}
	}
	sort.Strings(hits)
	return hits
}

func TestContractSeedDispatches(t *testing.T) {
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "seed.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var b strings.Builder
	b.WriteString("-- Seed schema and example row produced by tillr-drain.\n")
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var ddl string
		if err := r.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='dispatches'`).Scan(&ddl); err != nil {
			return fmt.Errorf("read dispatches DDL: %w", err)
		}
		b.WriteString(ddl)
		b.WriteString(";\n")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b.WriteString("INSERT INTO dispatches (decision_id, item_id, lane_id, run_id, action, reason, dispatched_at) VALUES ('dec-seed-01', 'item-seed-01', 'lane-1', 'run-seed-01', 'dispatch', 'ready', 1763251200000);\n")
	checkContractFile(t, "seed/dispatches.sql", []byte(b.String()))
}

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
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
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
	movers := map[string]bool{}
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
		Reason string `json:"reason"`
		Class  string `json:"class"`
		Where  string `json:"where"`
		Mover  string `json:"mover"`
	}
	var rows []row
	for _, reason := range readNameSet(t, "names/hold-reasons.txt") {
		r := holdrules.For(reason)
		rows = append(rows, row{reason, r.Class, r.Where, r.Mover})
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
	if err != nil || len(files) != 16 {
		t.Fatalf("want sixteen reader lists, got %d (%v)", len(files), err)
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
	case drain.ObstacleDelivery:
		return map[string]string{"FORK": "fixture-fork"}, nil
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

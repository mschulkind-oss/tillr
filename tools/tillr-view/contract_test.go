package main

// The view's contract tests (docs/design/tillr-utility-contracts.md, P1 and slice 1b).
// They pin contract/provides and contract/expects against this package's source and
// against the provider's own contract, tools/tillr-drain/contract/, in this process and
// without building or running any other utility. Sentences are never contract (P5).

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const drainImportRoot = "github.com/mschulkind-oss/tillr-drain/"

// contractEntries reads a contract file: one entry per line, comments and blanks skipped.
func contractEntries(t *testing.T, path string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, strings.Fields(line))
	}
	return out
}

func entriesOf(t *testing.T, path, kind string) []string {
	t.Helper()
	var out []string
	for _, e := range contractEntries(t, path) {
		if e[0] == kind {
			out = append(out, strings.Join(e[1:], " "))
		}
	}
	sort.Strings(out)
	return out
}

func sameStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s differ.\ncontract lists:\n%s\nsource has:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// sourceFiles are this package's non-test Go files.
func sourceFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[p] = f
	}
	return files
}

// The faces and routes the view provides are the ones its source registers.
func TestContractProvidedSurface(t *testing.T) {
	faces := strings.NewReplacer(" or ", ", ").Replace(faceList)
	sameStrings(t, "faces", entriesOf(t, "contract/provides", "face"), sortedCopy(strings.Split(faces, ", ")))
	src, err := os.ReadFile("serve.go")
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, m := range regexp.MustCompile(`mux\.HandleFunc\("([A-Z]+ [^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		routes = append(routes, m[1])
	}
	if strings.Contains(string(src), `mux.HandleFunc("POST "+clientTimingPath`) {
		routes = append(routes, "POST "+clientTimingPath)
	}
	sameStrings(t, "routes", entriesOf(t, "contract/provides", "route"), sortedCopy(dedupe(routes)))
	main, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, face := range strings.Split(faces, ", ") {
		if !strings.Contains(string(main), `"`+face+`"`) {
			t.Errorf("main.go does not dispatch the provided face %q", face)
		}
	}
}

// The view calls exactly the tillr-drain reader symbols it lists, and the drain lists
// every one of them in its own contract (RI-07).
func TestContractExpectedReaderSymbols(t *testing.T) {
	used := map[string]bool{}
	for _, f := range sourceFiles(t) {
		local := map[string]string{} // local name -> drain package
		for _, imp := range f.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if rest, ok := strings.CutPrefix(path, drainImportRoot); ok && !strings.Contains(rest, "/") {
				name := rest
				if imp.Name != nil {
					name = imp.Name.Name
				}
				local[name] = rest
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Obj != nil {
				return true
			}
			if pkg, ok := local[id.Name]; ok {
				used[pkg+" "+sel.Sel.Name] = true
			}
			return true
		})
	}
	var got []string
	for symbol := range used {
		got = append(got, symbol)
	}
	sort.Strings(got)
	sameStrings(t, "reader symbols", entriesOf(t, "contract/expects", "symbol"), got)

	packages := map[string]bool{}
	for _, entry := range got {
		pkg, symbol, _ := strings.Cut(entry, " ")
		packages[pkg] = true
		listed := entriesFile(t, filepath.Join(drainContractDir, "readers", pkg+".txt"))
		if !listed[symbol] {
			t.Errorf("tillr-drain/contract/readers/%s.txt does not list %s, which the view calls", pkg, symbol)
		}
	}
	if len(packages) != 16 {
		t.Errorf("the view imports %d tillr-drain reader packages, want the sixteen the drain contract lists", len(packages))
	}
}

func entriesFile(t *testing.T, path string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, line := range strings.Fields(string(raw)) {
		set[line] = true
	}
	return set
}

// Every name set and example the view expects is one the drain provides, and each
// example carries the fields the view reads.
func TestContractExpectedNamesAndExamples(t *testing.T) {
	provided := map[string]bool{}
	for _, e := range contractEntries(t, filepath.Join(drainContractDir, "provides")) {
		provided[e[0]+" "+e[1]+" "+strings.Join(e[2:], " ")] = true
	}
	for _, name := range entriesOf(t, "contract/expects", "name-set") {
		if !provided["name-set "+name+" names/"+name+".txt"] {
			t.Errorf("tillr-drain provides no name-set %q", name)
		}
		if len(drainNameSet(t, name)) == 0 {
			t.Errorf("name-set %q is empty", name)
		}
	}
	rowFields := entriesOf(t, "contract/expects", "field")
	var topFields, itemFields []string
	for _, f := range rowFields {
		kind, name, _ := strings.Cut(f, " ")
		if kind == "why-answer" {
			topFields = append(topFields, name)
		} else {
			itemFields = append(itemFields, name)
		}
	}
	for _, example := range entriesOf(t, "contract/expects", "record") {
		kind, path, _ := strings.Cut(example, " ")
		if !provided["record "+kind+" "+path] {
			t.Errorf("tillr-drain provides no %s example %s", kind, path)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(drainContractDir, path))
		if err != nil {
			t.Fatal(err)
		}
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		for _, f := range topFields {
			if _, ok := answer[f]; !ok {
				t.Errorf("%s has no %q field", path, f)
			}
		}
		var rows []map[string]json.RawMessage
		if err := json.Unmarshal(answer["rows"], &rows); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			for _, f := range itemFields {
				if _, ok := row[f]; !ok {
					t.Errorf("%s has a row with no %q field", path, f)
				}
			}
		}
		// What the view reads decodes into its own row type with these fields set.
		for _, row := range exampleWaitingRows(t, answer2map(t, raw)) {
			if row.ItemID == "" || row.Class == "" || row.Where == "" || row.Mover == "" {
				t.Errorf("%s: the view's waiting row lost a field: %+v", path, row)
			}
		}
	}
}

func answer2map(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The view's own claims about what it writes are true (RI-06): the restart symbols it
// lists are the ones restart.go calls, the package comment states them, and the writer
// routes it delegates to tillr-item are registered.
func TestContractExpectedWrites(t *testing.T) {
	src, err := os.ReadFile("restart.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entriesOf(t, "contract/expects", "store-write") {
		_, symbol, _ := strings.Cut(e, " ")
		if !strings.Contains(string(src), symbol) {
			t.Errorf("restart.go does not call %s, which contract/expects lists as a store write", symbol)
		}
		pkg, name, _ := strings.Cut(symbol, ".")
		if !entriesFile(t, filepath.Join(drainContractDir, "readers", pkg+".txt"))[name] {
			t.Errorf("tillr-drain does not list %s", symbol)
		}
	}
	header, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	comment := string(header)[:strings.Index(string(header), "package main")]
	if strings.Contains(comment, "writes nothing anywhere") {
		t.Error("main.go's package comment still claims the view writes nothing anywhere")
	}
	for _, want := range []string{"restart", "store", "tillr-item", "POST"} {
		if !strings.Contains(comment, want) {
			t.Errorf("main.go's package comment does not state %q", want)
		}
	}
	routes := entriesOf(t, "contract/provides", "route")
	have := map[string]bool{}
	for _, r := range routes {
		have[r] = true
	}
	for _, d := range entriesOf(t, "contract/expects", "delegate") {
		_, route, _ := strings.Cut(d, " ")
		if !have[route] {
			t.Errorf("delegated route %q is not a provided route", route)
		}
	}
}

// Every drain.* event-kind literal in non-test Go source (and SQL queries) is pinned
// against tillr-drain/contract/names/event-kinds.txt, and heartbeat.go uses
// stop.SessionGrace rather than a separate 5000 literal (RI-05).
func TestContractEventKindsAndSessionGrace(t *testing.T) {
	hb, err := os.ReadFile("heartbeat.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hb), "stop.SessionGrace") {
		t.Error("heartbeat.go does not read stop.SessionGrace")
	}
	if regexp.MustCompile(`SessionGraceMS\b[^\n]*\b5000\b`).Match(hb) {
		t.Error("heartbeat.go still hardcodes 5000 for SessionGraceMS")
	}

	kinds := drainNameSet(t, "event-kinds")
	if len(kinds) == 0 {
		t.Fatal("tillr-drain/contract/names/event-kinds.txt is empty")
	}
	planDecisionRaw, err := os.ReadFile(filepath.Join(drainContractDir, "drain", "plan-decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var planDecisions []struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(planDecisionRaw, &planDecisions); err != nil {
		t.Fatal(err)
	}
	if len(planDecisions) == 0 || planDecisions[0].Kind == "" {
		t.Fatal("tillr-drain/contract/drain/plan-decisions.json has no kind")
	}
	planDecisionKind := planDecisions[0].Kind
	re := regexp.MustCompile(`["'](drain\.[a-z0-9._-]+)["']`)
	prefixRe := regexp.MustCompile(`HasPrefix\([^,]+,\s*"(drain\.[a-z0-9._-]+)"\)`)
	for path := range sourceFiles(t) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		prefixes := map[string]bool{}
		for _, m := range prefixRe.FindAllStringSubmatch(string(raw), -1) {
			prefixes[m[1]] = true
		}
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			lit := m[1]
			if lit == "drain.loop" || lit == planDecisionKind {
				// drain.loop is the loop result file record kind; drain.decision is the
				// un-registered plan-decisions record kind in contract/drain/plan-decisions.json.
				continue
			}
			if prefixes[lit] {
				matched := false
				for k := range kinds {
					if strings.HasPrefix(k, lit) {
						matched = true
						break
					}
				}
				if !matched {
					t.Errorf("%s: HasPrefix(%q) matches no kind in tillr-drain/contract/names/event-kinds.txt", path, lit)
				}
				continue
			}
			if !kinds[lit] {
				t.Errorf("%s: drain event kind %q is not listed in tillr-drain/contract/names/event-kinds.txt", path, lit)
			}
		}
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

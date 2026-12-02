package conflictcheck

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func entry(cat, checked, symbol string) Contradiction {
	return Contradiction{
		Category:    cat,
		Path:        "docs/design/example.md",
		Claim:       "claim about " + symbol,
		Checked:     checked,
		SymbolOrKey: symbol,
		Actual:      "actual state of " + symbol,
	}
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func exists(paths ...string) func(string) bool {
	set := map[string]bool{}
	for _, p := range paths {
		set[p] = true
	}
	return func(p string) bool { return set[p] }
}

func TestValidateVerdictAcceptsSpecExample(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
  "verdict": "contradiction",
  "read_paths": ["./docs/design/example.md", "tools/tillr-drain/drain/hooks.go"],
  "contradictions": [
    {
      "category": "wrong-symbol-or-type",
      "path": "docs/design/example.md",
      "claim": "Section 7.2 lists preserve and worktree among the hookFlags entries.",
      "checked": "tools/tillr-drain/drain/hooks.go#hookFlags",
      "symbol_or_key": "hookFlags:preserve,worktree",
      "actual": "hookFlags has no preserve or worktree case; both return nil."
    }
  ]
}`)
	v, err := ValidateVerdict(raw, Inputs{ChangedFiles: []string{"docs/design/example.md"}})
	if err != nil {
		t.Fatalf("ValidateVerdict: %v", err)
	}
	if want := []string{"docs/design/example.md", "tools/tillr-drain/drain/hooks.go"}; !reflect.DeepEqual(v.ReadPaths, want) {
		t.Fatalf("read paths = %v, want %v", v.ReadPaths, want)
	}
}

func TestValidateVerdictRejectsMalformedJSON(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"duplicate key":        `{"verdict":"pass","verdict":"pass","read_paths":[],"contradictions":[]}`,
		"nested duplicate key": `{"verdict":"contradiction","read_paths":[],"contradictions":[{"category":"missing-path","category":"missing-path","path":"a","claim":"b","checked":"c","symbol_or_key":"d","actual":"e"}]}`,
		"trailing tokens":      `{"verdict":"pass","read_paths":[],"contradictions":[]} {}`,
		"trailing scalar":      `{"verdict":"pass","read_paths":[],"contradictions":[]} 1`,
		"unknown field":        `{"verdict":"pass","read_paths":[],"contradictions":[],"note":"x"}`,
		"unknown nested field": `{"verdict":"contradiction","read_paths":[],"contradictions":[{"category":"missing-path","path":"a","claim":"b","checked":"c","symbol_or_key":"d","actual":"e","severity":"high"}]}`,
		"bad verdict":          `{"verdict":"fail","read_paths":[],"contradictions":[]}`,
		"empty verdict":        `{"read_paths":[],"contradictions":[]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ValidateVerdict([]byte(raw), Inputs{}); err == nil {
				t.Fatalf("ValidateVerdict accepted %s", raw)
			}
		})
	}
}

func TestValidateVerdictReadPathsCoverChangedFiles(t *testing.T) {
	t.Parallel()
	changed := []string{"docs/design/a.md", "docs/design/b.md"}
	ok := Verdict{Verdict: OutcomePass, ReadPaths: []string{"docs/design/./a.md", "docs//design/b.md"}, Contradictions: []Contradiction{}}
	if _, err := ValidateVerdict(encode(t, ok), Inputs{ChangedFiles: changed}); err != nil {
		t.Fatalf("normalized read paths refused: %v", err)
	}
	missing := Verdict{Verdict: OutcomePass, ReadPaths: []string{"docs/design/a.md"}}
	_, err := ValidateVerdict(encode(t, missing), Inputs{ChangedFiles: changed})
	if err == nil || !strings.Contains(err.Error(), "docs/design/b.md") {
		t.Fatalf("unread changed file: err = %v", err)
	}
	for _, bad := range []string{"/etc/passwd", "../outside.md", "", "docs/../../x"} {
		v := Verdict{Verdict: OutcomePass, ReadPaths: append([]string{bad}, changed...)}
		if _, err := ValidateVerdict(encode(t, v), Inputs{ChangedFiles: changed}); err == nil {
			t.Fatalf("read path %q accepted", bad)
		}
	}
}

func TestValidateVerdictPassNeedsCodePathWhenDiffCitesCode(t *testing.T) {
	t.Parallel()
	changed := []string{"docs/design/a.md"}
	docsOnly := Verdict{Verdict: OutcomePass, ReadPaths: []string{"docs/design/a.md"}}
	in := Inputs{ChangedFiles: changed, DiffCitesCodeOrConfig: true, Exists: exists("docs/design/a.md", "tools/x.go")}
	if _, err := ValidateVerdict(encode(t, docsOnly), in); err == nil {
		t.Fatal("docs-only pass accepted on a diff citing code")
	}
	missingCode := Verdict{Verdict: OutcomePass, ReadPaths: []string{"docs/design/a.md", "tools/gone.go"}}
	if _, err := ValidateVerdict(encode(t, missingCode), in); err == nil {
		t.Fatal("pass citing only a nonexistent code path accepted")
	}
	withCode := Verdict{Verdict: OutcomePass, ReadPaths: []string{"docs/design/a.md", "tools/x.go"}}
	if _, err := ValidateVerdict(encode(t, withCode), in); err != nil {
		t.Fatalf("pass reading code refused: %v", err)
	}
	if _, err := ValidateVerdict(encode(t, docsOnly), Inputs{ChangedFiles: changed}); err != nil {
		t.Fatalf("docs-only pass refused on a diff citing no code: %v", err)
	}
}

func TestValidateVerdictContradictionsMatchVerdict(t *testing.T) {
	t.Parallel()
	c := entry(CategoryMissingPath, "tools/x.go", "x")
	pass := Verdict{Verdict: OutcomePass, Contradictions: []Contradiction{c}}
	if _, err := ValidateVerdict(encode(t, pass), Inputs{}); err == nil {
		t.Fatal("pass with contradictions accepted")
	}
	empty := Verdict{Verdict: OutcomeContradiction, Contradictions: []Contradiction{}}
	if _, err := ValidateVerdict(encode(t, empty), Inputs{}); err == nil {
		t.Fatal("contradiction without entries accepted")
	}
	for _, cat := range Categories {
		v := Verdict{Verdict: OutcomeContradiction, Contradictions: []Contradiction{entry(cat, "tools/x.go", "x")}}
		if _, err := ValidateVerdict(encode(t, v), Inputs{}); err != nil {
			t.Fatalf("category %s refused: %v", cat, err)
		}
	}
	bad := entry("taste", "tools/x.go", "x")
	if _, err := ValidateVerdict(encode(t, Verdict{Verdict: OutcomeContradiction, Contradictions: []Contradiction{bad}}), Inputs{}); err == nil {
		t.Fatal("unknown category accepted")
	}
	blank := func(mut func(*Contradiction)) Contradiction { e := c; mut(&e); return e }
	for name, e := range map[string]Contradiction{
		"path":          blank(func(e *Contradiction) { e.Path = " " }),
		"claim":         blank(func(e *Contradiction) { e.Claim = "" }),
		"checked":       blank(func(e *Contradiction) { e.Checked = "\t" }),
		"symbol_or_key": blank(func(e *Contradiction) { e.SymbolOrKey = "" }),
		"actual":        blank(func(e *Contradiction) { e.Actual = "\n" }),
	} {
		v := Verdict{Verdict: OutcomeContradiction, Contradictions: []Contradiction{e}}
		if _, err := ValidateVerdict(encode(t, v), Inputs{}); err == nil || !strings.Contains(err.Error(), name) {
			t.Fatalf("blank %s: err = %v", name, err)
		}
	}
}

func TestDiffCitesCodeOrConfig(t *testing.T) {
	t.Parallel()
	cites := []string{
		"+See [`plan.go`](../../tools/tillr-drain/drain/plan.go).",
		"+The rule reads config/tillr/workflows/planned-build@v1.json.",
		"+`settings.go` holds the parser.",
	}
	for _, line := range cites {
		diff := "--- a/docs/x.md\n+++ b/docs/x.md\n@@ -1 +1 @@\n" + line + "\n"
		if !DiffCitesCodeOrConfig(diff) {
			t.Errorf("missed citation in %q", line)
		}
	}
	quiet := "--- a/docs/x.md\n+++ b/tools/x.go\n@@ -1,2 +1,2 @@\n-old tools/x.go line\n context config/y.json\n+Only prose here, see docs/design/other.md.\n"
	if DiffCitesCodeOrConfig(quiet) {
		t.Error("citation found where only removed, context and header lines cite code")
	}
}

func TestContradictionKeyIgnoresWording(t *testing.T) {
	t.Parallel()
	a := entry(CategoryWrongSymbolOrType, "tools/a.go#A", "A")
	b := entry(CategoryMissingPath, "tools/b.go", "tools/b.go")
	base := ContradictionKey([]Contradiction{a, b})
	want := "answer-contradiction\x00missing-path\x00tools/b.go\x00tools/b.go\n" +
		"answer-contradiction\x00wrong-symbol-or-type\x00tools/a.go#A\x00A"
	if base != want {
		t.Fatalf("key = %q, want %q", base, want)
	}
	reworded := a
	reworded.Claim, reworded.Actual, reworded.Path = "a different claim", "a different actual", "docs/other.md"
	if got := ContradictionKey([]Contradiction{b, reworded, a}); got != base {
		t.Fatalf("reworded/reordered/duplicated key = %q, want %q", got, base)
	}
	if ContradictionKey([]Contradiction{a}) == base {
		t.Fatal("removing a tuple left the key unchanged")
	}
	if ContradictionKey([]Contradiction{a, b, entry(CategoryBreaksConfig, "config/x.json", "k")}) == base {
		t.Fatal("adding a tuple left the key unchanged")
	}
	changed := a
	changed.SymbolOrKey = "B"
	if ContradictionKey([]Contradiction{changed, b}) == base {
		t.Fatal("changing a tuple left the key unchanged")
	}
}

func TestFormatContradictionsIsDeterministic(t *testing.T) {
	t.Parallel()
	a := entry(CategoryWrongSymbolOrType, "tools/a.go#A", "A")
	b := entry(CategoryMissingPath, "tools/b.go", "tools/b.go")
	b.Claim = "says | pipes\nand newlines"
	dup := a
	dup.Claim = "second wording"
	got := FormatContradictions([]Contradiction{a, b, dup})
	if again := FormatContradictions([]Contradiction{dup, b, a}); again != got {
		t.Fatalf("order changed output:\n%s\n---\n%s", got, again)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("want header, rule and 3 rows, got:\n%s", got)
	}
	if !strings.HasPrefix(lines[2], "| 1 | missing-path | ") || !strings.Contains(lines[2], `says \| pipes and newlines`) {
		t.Fatalf("first row = %q", lines[2])
	}
	if !strings.Contains(got, "second wording") || !strings.Contains(got, "claim about A") {
		t.Fatalf("an entry is missing:\n%s", got)
	}
}

// TestConflictAnswerWorkflowShape pins the tracked conflict-answer@v1 workflow to
// Section 4.1 of docs/design/tillr-conflict-answer-check.md.
func TestConflictAnswerWorkflowShape(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(findWorkflow(t))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Name   string `json:"name"`
		Stages []struct {
			ID      string            `json:"id"`
			Kind    string            `json:"kind"`
			Seat    string            `json:"seat"`
			Access  string            `json:"access"`
			Outputs map[string]string `json:"outputs"`
		} `json:"stages"`
		Edges []struct {
			From string `json:"from_node"`
			To   string `json:"to_node"`
		} `json:"edges"`
		Exit map[string]any `json:"exit"`
	}
	if err := json.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	if len(wf.Stages) != 2 {
		t.Fatalf("stages = %d", len(wf.Stages))
	}
	ans, chk := wf.Stages[0], wf.Stages[1]
	if ans.ID != "answer" || ans.Kind != "agent" || ans.Seat != "design" || ans.Access != "write" {
		t.Fatalf("answer stage = %+v", ans)
	}
	if chk.ID != "check" || chk.Kind != "agent" || chk.Seat != "review" || chk.Access != "read_only" ||
		!reflect.DeepEqual(chk.Outputs, map[string]string{"verdict": "json"}) {
		t.Fatalf("check stage = %+v", chk)
	}
	if len(wf.Edges) != 1 || wf.Edges[0].From != "answer" || wf.Edges[0].To != "check" {
		t.Fatalf("edges = %+v", wf.Edges)
	}
	wantExit := map[string]any{"requires_nodes": []any{"answer", "check"}, "requires_candidate": "commit_required"}
	if !reflect.DeepEqual(wf.Exit, wantExit) {
		t.Fatalf("exit = %v, want %v (no evaluator_slot)", wf.Exit, wantExit)
	}
}

// findWorkflow walks up from the test directory to the tracked workflow, or to the pack
// copy when this test runs from the pack mirror (whose share/tillr/workflows sits beside
// share/tillr/tillr-drain); the gate's pack-sync check keeps the two identical.
func findWorkflow(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		for _, rel := range []string{
			filepath.Join("config", "tillr", "workflows", "conflict-answer@v1.json"),
			filepath.Join("workflows", "conflict-answer@v1.json"),
		} {
			if _, err := os.Stat(filepath.Join(dir, rel)); err == nil {
				return filepath.Join(dir, rel)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("conflict-answer@v1.json not found above the test directory")
		}
		dir = parent
	}
}

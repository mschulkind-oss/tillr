package conflictcheck

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// lintTree writes a small checkout: a Go package under tools/store, and a docs file.
func lintTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"tools/store/store.go": "package store\n\nfunc NewThing() {}\n\ntype Loop struct{}\n\nfunc (l *Loop) settleNode() {}\n",
		"docs/existing.md":     "# existing\n",

		"tools/store/defaults.toml": "[store]\nname = \"x\"\n",
	}
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// addedDiff renders a unified diff that adds lines to doc at new-file line 1.
func addedDiff(doc string, lines ...string) string {
	var b strings.Builder
	b.WriteString("diff --git a/" + doc + " b/" + doc + "\n--- a/" + doc + "\n+++ b/" + doc + "\n")
	b.WriteString("@@ -0,0 +1," + strconv.Itoa(len(lines)) + " @@\n")
	for _, l := range lines {
		b.WriteString("+" + l + "\n")
	}
	return b.String()
}

func lintLines(t *testing.T, lines ...string) []Contradiction {
	t.Helper()
	root := lintTree(t)
	return LintAnswerDiff(addedDiff("docs/answer.md", lines...), RootLintInputs(root))
}

func expectNone(t *testing.T, lines ...string) {
	t.Helper()
	if got := lintLines(t, lines...); len(got) != 0 {
		t.Fatalf("expected no findings for %q, got %+v", lines, got)
	}
}

func expectOne(t *testing.T, category, checked, sym string, lines ...string) {
	t.Helper()
	got := lintLines(t, lines...)
	if len(got) != 1 {
		t.Fatalf("expected one finding for %q, got %+v", lines, got)
	}
	c := got[0]
	if c.Category != category || c.Checked != checked || c.SymbolOrKey != sym {
		t.Fatalf("finding = %+v, want category %s checked %s key %s", c, category, checked, sym)
	}
	if c.Path != "docs/answer.md" || c.Actual == "" {
		t.Fatalf("finding lacks path or actual: %+v", c)
	}
}

func TestLintPassesValidCitations(t *testing.T) {
	expectNone(t, "See `tools/store/store.go` for the store.")
	expectNone(t, "The entry point is `tools/store/store.go#NewThing`.")
	expectNone(t, "`NewThing` in `tools/store/store.go` builds it.")
	expectNone(t, "`Loop.settleNode` (`tools/store/store.go`) settles a node.")
	expectNone(t, "`(*Loop).settleNode` in `tools/store/store.go` settles a node.")
	expectNone(t, "`store.NewThing` builds the thing.")
	expectNone(t, "See [the store](../tools/store/store.go) for `NewThing` ([store](../tools/store/store.go)).")
	expectNone(t, "`tools/store/store.go` (`NewThing`, `Loop`) holds both.")
	expectNone(t, "`os.Stat` and `context.Context` are stdlib names.")
	expectNone(t, "Run `go test -run Foo ./...` or see `docs/existing.md`.")
	expectNone(t, "Set `$HOME` and pass `--verbose` at https://example.com/a/b.")
}

func TestLintPassesCarvedOutNewOrAbsentNames(t *testing.T) {
	expectNone(t, "`tools/store/new.go` is a new file to create.")
	expectNone(t, "`tools/store/gone.go` was removed in this change.")
	expectNone(t, "`store.NewType` is a new type we will add to the store package.")
	expectNone(t, "The `tools/nothere/x.go` path does not exist and is illustrative.")
}

func TestLintSkipsFencedCodeIncludingMidFenceHunks(t *testing.T) {
	root := lintTree(t)
	doc := "docs/fenced.md"
	body := "# T\n```\n`tools/missing/gone.go`\n```\n"
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(doc)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	diff := "diff --git a/" + doc + " b/" + doc + "\n--- a/" + doc + "\n+++ b/" + doc + "\n" +
		"@@ -0,0 +1,4 @@\n+# T\n+```\n+`tools/missing/gone.go`\n+```\n"
	if got := LintAnswerDiff(diff, RootLintInputs(root)); len(got) != 0 {
		t.Fatalf("fenced line was linted: %+v", got)
	}
	// Outside a fence the same token is a finding.
	diff2 := "diff --git a/" + doc + " b/" + doc + "\n--- a/" + doc + "\n+++ b/" + doc + "\n" +
		"@@ -0,0 +1,1 @@\n+`tools/missing/gone.go` is cited.\n"
	if got := LintAnswerDiff(diff2, RootLintInputs(root)); len(got) != 1 {
		t.Fatalf("unfenced line not linted: %+v", got)
	}
}

func TestLintCatchesMissingPath(t *testing.T) {
	expectOne(t, CategoryMissingPath, "tools/nothere/missing.go", "tools/nothere/missing.go",
		"The loader is in `tools/nothere/missing.go`.")
}

func TestLintCatchesWrongFileAnchoredSymbol(t *testing.T) {
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuchFunc",
		"The entry is `tools/store/store.go#NoSuchFunc`.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuchFunc",
		"`NoSuchFunc` in `tools/store/store.go` builds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuchFunc",
		"`NoSuchFunc` (`tools/store/store.go`) builds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuchFunc",
		"`tools/store/store.go` (`NoSuchFunc`, `NewThing`) builds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuchFunc",
		"`NoSuchFunc` ([store](../tools/store/store.go)) builds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "Loop.NoSuchMethod",
		"`Loop.NoSuchMethod` in `tools/store/store.go` settles a node.")
}

func TestLintCatchesWrongPackageQualifiedSymbol(t *testing.T) {
	expectOne(t, CategoryWrongSymbolOrType, "tools/store", "store.NoSuchType",
		"The type is `store.NoSuchType`.")
}

func TestLintDeduplicatesRepeatedFindings(t *testing.T) {
	got := lintLines(t,
		"The loader is in `tools/nothere/missing.go`.",
		"Again `tools/nothere/missing.go` is cited.",
	)
	if len(got) != 1 {
		t.Fatalf("duplicates not collapsed: %+v", got)
	}
}

func TestLintFindingsFormatAndKeyAreStable(t *testing.T) {
	cs := []Contradiction{
		{Category: CategoryWrongSymbolOrType, Checked: "b.go", SymbolOrKey: "X", Path: "docs/a.md", Claim: "c", Actual: "a"},
		{Category: CategoryMissingPath, Checked: "a/b.go", SymbolOrKey: "a/b.go", Path: "docs/a.md", Claim: "c", Actual: "a"},
	}
	if ContradictionKey(cs) != ContradictionKey([]Contradiction{cs[1], cs[0]}) {
		t.Fatal("contradiction key depends on order")
	}
	if !strings.Contains(FormatContradictions(cs), "missing-path") {
		t.Fatal("formatted table lacks the category")
	}
}

func TestLintCatchesMissingPathWithSymbolFragment(t *testing.T) {
	expectOne(t, CategoryMissingPath, "tools/store/missing.go", "tools/store/missing.go",
		"The loader is `tools/store/missing.go#Load`.")
}

func TestLintCatchesPointerReceiverMissingMethod(t *testing.T) {
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "Loop.NoSuchMethod",
		"The method is `tools/store/store.go#(*Loop).NoSuchMethod`.")
	expectNone(t, "The method is `tools/store/store.go#(*Loop).settleNode`.")
}

func TestLintIgnoresUnboundAdjacentTokens(t *testing.T) {
	expectNone(t, "Compare `API` `tools/store/store.go`.")
}

func TestLintPassesDirectoryCitations(t *testing.T) {
	expectNone(t, "`NewThing` in `tools/store/` builds it.")
	expectNone(t, "`NewThing` (`tools/store/`) builds it.")
	expectNone(t, "`NewThing` ([store](../tools/store)) builds it.")
	expectNone(t, "The entry is `tools/store#NewThing`.")
	expectNone(t, "`tools/store/` (`NewThing`, `Loop`) holds both.")
	// The directory cannot answer for the symbol, but a package-qualified name still can.
	expectOne(t, CategoryWrongSymbolOrType, "tools/store", "store.NoSuch",
		"`store.NoSuch` in `tools/store/` builds it.")
	expectOne(t, CategoryMissingPath, "tools/nothere", "tools/nothere",
		"`NewThing` in `tools/nothere/` builds it.")
}

func TestLintUnreadableFileIsNotEvidenceOfAbsence(t *testing.T) {
	in := RootLintInputs(lintTree(t))
	in.ReadFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
	diff := addedDiff("docs/answer.md", "`NewThing` in `tools/store/store.go` and `tools/store/store.go#NewThing`.")
	if got := LintAnswerDiff(diff, in); len(got) != 0 {
		t.Fatalf("unreadable file reported as a missing symbol: %+v", got)
	}
}

func TestLintDeclarationWordMustPrecedeTheSymbol(t *testing.T) {
	expectNone(t, "`loader` in `tools/store/store.go` handles each type of input.")
	expectNone(t, "Each type is read by `loader` in `tools/store/store.go`.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "loader",
		"The func `loader` in `tools/store/store.go` handles input.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "loader",
		"`tools/store/store.go` (func `loader`) handles input.")
}

func TestLintStripsLineSuffixes(t *testing.T) {
	expectNone(t, "See `tools/store/store.go:3` and `tools/store/store.go:3-5`.")
	expectNone(t, "See `tools/store/store.go#L3`, `tools/store/store.go#L120` and `tools/store/store.go#L3-L5`.")
	expectOne(t, CategoryMissingPath, "tools/store/missing.go", "tools/store/missing.go",
		"See `tools/store/missing.go:3-5`.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch` in `tools/store/store.go:3-5` builds it.")
}

func TestLintReadsReceiverInsideParentheses(t *testing.T) {
	expectNone(t, "`tools/store/store.go` (`(*Loop).settleNode`, `NewThing`) holds both.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "Loop.NoSuch",
		"`tools/store/store.go` (`(*Loop).NoSuch`) settles a node.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`tools/store/store.go` (`(*Loop).settleNode` and `NoSuch`) holds both.")
}

func TestLintParentheticalNamingAnotherFileBindsNothing(t *testing.T) {
	expectNone(t, "`tools/store/store.go` (called by `Elsewhere`) builds it.")
	expectNone(t, "`docs/existing.md` and `tools/store/store.go` (`Elsewhere` from `docs/existing.md`) differ.")
}

func TestLintIgnoresUnanchoredPathsDataKeysAndFormerNames(t *testing.T) {
	expectNone(t, "Go's `cmd/go/internal/test/test.go` replays output.")
	expectNone(t, "See `store/store.go`, a path shortened to its package.")
	expectNone(t, "`drain.lane_root` in `tools/store/defaults.toml` sets it.")
	expectNone(t, "The key is `tools/store/defaults.toml#lane_root`.")
	expectNone(t, "The store (formerly `tools/store/old.go`) moved.")
	expectNone(t, "The loader contains no hardcoded `tools/store/gone.go` literal.")
	expectNone(t, "No default `max_wait` in `tools/store/store.go` applies.")
	expectNone(t, "[`tools/store`](../tools/store/store.go) (`Elsewhere`) holds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch` in [`tools/store/store.go`](../tools/store/store.go) builds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch` in [`store.go`](../tools/store/store.go) builds it.")
}

func TestLintReportsAFileBoundPackageSymbolOnce(t *testing.T) {
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "store.NoSuch",
		"`store.NoSuch` in `tools/store/store.go` builds it.")
}

func TestLintReadsCallFormsAsTheCalledSymbol(t *testing.T) {
	expectNone(t, "`NewThing(cfg)` in `tools/store/store.go` builds it.")
	expectNone(t, "`(*Loop).settleNode(ctx)` in `tools/store/store.go` settles a node.")
	expectNone(t, "`tools/store/store.go` (`NewThing()`, `store.NewThing(cfg)`) builds it.")
	expectNone(t, "The entry is `tools/store/store.go#NewThing(cfg)`.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch(cfg)` in `tools/store/store.go` builds it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "Loop.NoSuch",
		"The method is `tools/store/store.go#(*Loop).NoSuch(ctx)`.")
}

func TestLintSymbolInAListOfFilesIsNotBoundToTheFirst(t *testing.T) {
	expectNone(t, "`Elsewhere` in `tools/store/store.go`, `tools/store/defaults.toml` is read.")
	expectNone(t, "`Elsewhere` in [`store.go`](../tools/store/store.go) and [`defaults.toml`](../tools/store/defaults.toml) is read.")
	// What follows the file here is another symbol or a document, not a second code file.
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch` in `tools/store/store.go` and `NewThing` in `tools/store/store.go` build it.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch` in `tools/store/store.go`, [the page](existing.md) says.")
	expectOne(t, CategoryWrongSymbolOrType, "tools/store/store.go", "NoSuch",
		"`NoSuch` (`tools/store/store.go`), `tools/store/defaults.toml` are read.")
}

func TestLintIgnoresFileNamesAsSymbols(t *testing.T) {
	expectNone(t, "`tools/store/store.go` (`store_test.go`) is covered.")
	expectNone(t, "`store_test.go` in `tools/store/store.go` is a file name.")
}

func TestLintIgnoresLiteralBackticksAndNegatedNames(t *testing.T) {
	expectNone(t, "The form `` `NoSuch` in `tools/store/store.go` `` binds a symbol.")
	expectNone(t, "There is no `NoSuch` in `tools/store/store.go`.")
	expectNone(t, "There is no `tools/store/gone.go`.")
	expectNone(t, "The store lives at `.tillr/policy.json`, outside the checkout.")
	expectNone(t, "Read `origin/main:docs/gone.md` for the old text.")
}

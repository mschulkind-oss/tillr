package item_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func validMethod() item.WorkingMethodEntry {
	return item.WorkingMethodEntry{
		MethodKey:  "pip/offline-wheelhouse",
		Summary:    "Install Python packages from the local wheelhouse without network access",
		Commands:   []string{"pip install", "uv pip install"},
		Paths:      []string{"pyproject.toml", "python"},
		Symptom:    "Temporary failure in name resolution",
		Recipe:     "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt",
		RetireWhen: ".justfile wraps pip install with --find-links by default.",
	}
}

func TestWorkingMethodsSettings(t *testing.T) {
	read := func(body string) (settings.Settings, error) {
		dir := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return settings.Read(dir)
	}
	s, err := read("")
	if err != nil {
		t.Fatal(err)
	}
	want := settings.WorkingMethods{File: "config/tillr/working-methods.md", BriefScope: "all", WorkerActivation: "active", FailureDemotion: "suspect"}
	if s.WorkingMethods != want {
		t.Fatalf("defaults = %+v, want %+v", s.WorkingMethods, want)
	}
	s, err = read("[working_methods]\nfile = \"docs/methods.md\"\nbrief_scope = \"obstacle-only\"\nworker_activation = \"active\"\nfailure_demotion = \"suspect\"\n")
	if err != nil {
		t.Fatal(err)
	}
	want = settings.WorkingMethods{File: "docs/methods.md", BriefScope: "obstacle-only", WorkerActivation: "active", FailureDemotion: "suspect"}
	if s.WorkingMethods != want {
		t.Fatalf("parsed = %+v, want %+v", s.WorkingMethods, want)
	}
	for _, scope := range []string{"all", "same-parent", "obstacle-only"} {
		if s, err := read("[working_methods]\nbrief_scope = \"" + scope + "\"\n"); err != nil || s.WorkingMethods.BriefScope != scope {
			t.Fatalf("brief_scope %q: %+v, %v", scope, s.WorkingMethods, err)
		}
	}
	for _, bad := range []string{
		"[working_methods]\nbrief_scope = \"nearby\"\n",
		"[working_methods]\nworker_activation = \"retired\"\n",
		"[working_methods]\nfailure_demotion = 3\n",
		"[working_methods]\nfile = \"/etc/methods.md\"\n",
		"[working_methods]\nunknown = 1\n",
	} {
		if _, err := read(bad); err == nil {
			t.Fatalf("settings %q parsed without error", bad)
		}
	}
}

func TestValidateEntryBounds(t *testing.T) {
	if err := item.ValidateEntry(validMethod()); err != nil {
		t.Fatalf("valid entry refused: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*item.WorkingMethodEntry)
		ok   bool
	}{
		{"key 64 bytes", func(e *item.WorkingMethodEntry) { e.MethodKey = strings.Repeat("a", 64) }, true},
		{"key 65 bytes", func(e *item.WorkingMethodEntry) { e.MethodKey = strings.Repeat("a", 65) }, false},
		{"key empty", func(e *item.WorkingMethodEntry) { e.MethodKey = "" }, false},
		{"key uppercase", func(e *item.WorkingMethodEntry) { e.MethodKey = "Pip" }, false},
		{"key leading dot", func(e *item.WorkingMethodEntry) { e.MethodKey = ".pip" }, false},
		{"key non-ASCII", func(e *item.WorkingMethodEntry) { e.MethodKey = "pip/é" }, false},
		{"summary 120 bytes", func(e *item.WorkingMethodEntry) { e.Summary = strings.Repeat("s", 120) }, true},
		{"summary 121 bytes", func(e *item.WorkingMethodEntry) { e.Summary = strings.Repeat("s", 121) }, false},
		{"summary empty", func(e *item.WorkingMethodEntry) { e.Summary = "" }, false},
		{"summary newline", func(e *item.WorkingMethodEntry) { e.Summary = "a\nb" }, false},
		{"no commands", func(e *item.WorkingMethodEntry) { e.Commands = nil }, false},
		{"8 commands", func(e *item.WorkingMethodEntry) { e.Commands = []string{"a", "b", "c", "d", "e", "f", "g", "h"} }, true},
		{"9 commands", func(e *item.WorkingMethodEntry) { e.Commands = []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"} }, false},
		{"command 80 bytes", func(e *item.WorkingMethodEntry) { e.Commands = []string{strings.Repeat("c", 80)} }, true},
		{"command 81 bytes", func(e *item.WorkingMethodEntry) { e.Commands = []string{strings.Repeat("c", 81)} }, false},
		{"command blank", func(e *item.WorkingMethodEntry) { e.Commands = []string{"  "} }, false},
		{"no paths", func(e *item.WorkingMethodEntry) { e.Paths = nil }, true},
		{"16 paths", func(e *item.WorkingMethodEntry) { e.Paths = strings.Split(strings.Repeat("p,", 16), ",")[:16] }, true},
		{"17 paths", func(e *item.WorkingMethodEntry) { e.Paths = strings.Split(strings.Repeat("p,", 17), ",")[:17] }, false},
		{"absolute path", func(e *item.WorkingMethodEntry) { e.Paths = []string{"/etc"} }, false},
		{"parent path", func(e *item.WorkingMethodEntry) { e.Paths = []string{"../x"} }, false},
		{"dot path", func(e *item.WorkingMethodEntry) { e.Paths = []string{"."} }, false},
		{"symptom empty", func(e *item.WorkingMethodEntry) { e.Symptom = "" }, true},
		{"symptom 160 bytes", func(e *item.WorkingMethodEntry) { e.Symptom = strings.Repeat("s", 160) }, true},
		{"symptom 161 bytes", func(e *item.WorkingMethodEntry) { e.Symptom = strings.Repeat("s", 161) }, false},
		{"symptom newline", func(e *item.WorkingMethodEntry) { e.Symptom = "a\nb" }, false},
		{"recipe 600 bytes", func(e *item.WorkingMethodEntry) { e.Recipe = strings.Repeat("r", 600) }, true},
		{"recipe 601 bytes", func(e *item.WorkingMethodEntry) { e.Recipe = strings.Repeat("r", 601) }, false},
		{"recipe empty", func(e *item.WorkingMethodEntry) { e.Recipe = "" }, false},
		{"recipe 8 lines", func(e *item.WorkingMethodEntry) { e.Recipe = strings.Repeat("x\n", 7) + "x" }, true},
		{"recipe 9 lines", func(e *item.WorkingMethodEntry) { e.Recipe = strings.Repeat("x\n", 8) + "x" }, false},
		{"retire_when 200 bytes", func(e *item.WorkingMethodEntry) { e.RetireWhen = strings.Repeat("w", 200) }, true},
		{"retire_when 201 bytes", func(e *item.WorkingMethodEntry) { e.RetireWhen = strings.Repeat("w", 201) }, false},
		{"retire_when empty", func(e *item.WorkingMethodEntry) { e.RetireWhen = "" }, false},
		{"retire_when newline", func(e *item.WorkingMethodEntry) { e.RetireWhen = "a\nb" }, false},
	}
	for _, c := range cases {
		e := validMethod()
		c.mut(&e)
		if err := item.ValidateEntry(e); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestValidateEntryForbiddenTokens(t *testing.T) {
	for name, mut := range map[string]func(*item.WorkingMethodEntry){
		"item id in summary": func(e *item.WorkingMethodEntry) { e.Summary = "found while building item-tillr-working-methods-wm1" },
		"run id in recipe":   func(e *item.WorkingMethodEntry) { e.Recipe = "see run-req-x-a1-n2 for the flags" },
		"run id in retire":   func(e *item.WorkingMethodEntry) { e.RetireWhen = "after run-abc-a3 lands" },
		"run id with node":   func(e *item.WorkingMethodEntry) { e.Commands = []string{"tillr-run run-req-x-a1-n2"} },
		"run id with digest": func(e *item.WorkingMethodEntry) { e.Symptom = "run-req-part-7d08ab-ed6056-a1-n1 failed" },
		"scratch path":       func(e *item.WorkingMethodEntry) { e.Recipe = "cp wheels .yolo/durable/wheels" },
		"scratch env":        func(e *item.WorkingMethodEntry) { e.Recipe = "pip install --find-links $YOLO_DURABLE_DIR/w" },
		"item id in command": func(e *item.WorkingMethodEntry) { e.Commands = []string{"tillr item-foo"} },
		"item id in symptom": func(e *item.WorkingMethodEntry) { e.Symptom = "item-abc failed" },
		"item id in path":    func(e *item.WorkingMethodEntry) { e.Paths = []string{"docs/item-abc"} },
		"item id in method":  func(e *item.WorkingMethodEntry) { e.MethodKey = "item-abc" },
	} {
		e := validMethod()
		mut(&e)
		if err := item.ValidateEntry(e); err == nil {
			t.Errorf("%s: entry accepted", name)
		}
	}
	// Words that merely contain the prefix are fine.
	e := validMethod()
	e.Summary = "Reuse the build cache; the items list is unaffected"
	if err := item.ValidateEntry(e); err != nil {
		t.Errorf("plain prose refused: %v", err)
	}
	// Hyphenated run-<word> prose is not a run id: only the run-<slug>-a<N> shape is.
	for _, text := range []string{"run-commit", "run-ref", "see run-commit and run-ref", "run-ref-a", "run-only"} {
		e := validMethod()
		e.Recipe = "use " + text + " to inspect the tree"
		if err := item.ValidateEntry(e); err != nil {
			t.Errorf("prose %q refused: %v", text, err)
		}
	}
}

func TestValidateEntriesPerRunCap(t *testing.T) {
	mk := func(keys ...string) []item.WorkingMethodEntry {
		var out []item.WorkingMethodEntry
		for _, k := range keys {
			e := validMethod()
			e.MethodKey = k
			out = append(out, e)
		}
		return out
	}
	if item.MaxWorkingMethodsPerRun != 3 {
		t.Fatalf("MaxWorkingMethodsPerRun = %d", item.MaxWorkingMethodsPerRun)
	}
	if err := item.ValidateEntries(mk("a", "b", "c")); err != nil {
		t.Fatalf("three entries refused: %v", err)
	}
	if err := item.ValidateEntries(mk("a", "b", "c", "d")); err == nil {
		t.Fatal("four entries accepted")
	}
	if err := item.ValidateEntries(mk("a", "a")); err == nil {
		t.Fatal("repeated key accepted")
	}
}

func TestWorkingMethodsMarkdownRoundTrip(t *testing.T) {
	second := item.WorkingMethodEntry{
		MethodKey:  "go/offline-modcache",
		Summary:    "Build with the vendored module cache",
		Commands:   []string{"go build", "go test `-run`"},
		Symptom:    "dial tcp: lookup `proxy.golang.org`",
		Recipe:     "GOFLAGS=-mod=mod go build ./...\n\n  indented continuation",
		RetireWhen: "GOFLAGS is set in the justfile.",
	}
	entries := []item.WorkingMethodEntry{validMethod(), second}
	md := item.RenderWorkingMethods(entries)
	if strings.Contains(md, "item-") || strings.Contains(md, "run-") {
		t.Fatalf("rendered file carries an id:\n%s", md)
	}
	parsed, problems := item.ParseWorkingMethods([]byte(md))
	if len(problems) != 0 {
		t.Fatalf("problems: %+v", problems)
	}
	want := []item.WorkingMethodEntry{item.NormalizeEntry(second), item.NormalizeEntry(validMethod())}
	// The canonical file orders by method_key.
	if !reflect.DeepEqual(parsed, want) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", parsed, want)
	}
	if again := item.RenderWorkingMethods(parsed); again != md {
		t.Fatalf("render is not stable:\n%s\n--\n%s", md, again)
	}
	if item.EntryHash(entries[0]) == item.EntryHash(second) || len(item.EntryHash(second)) != 64 {
		t.Fatal("entry hash is not a distinct sha256")
	}
}

func TestParseWorkingMethodsReportsProblems(t *testing.T) {
	md := "# Notes\n\nprose is ignored\n\n" + item.RenderEntry(validMethod()) +
		"\n### Bad Key: has a bad key\n\n- **Commands:** `x`\n- **Retire when:** never\n- **Recipe:**\n    x\n" +
		"\n### pip/offline-wheelhouse: a repeat\n\n- **Commands:** `x`\n- **Retire when:** never\n- **Recipe:**\n    x\n" +
		"\n### no/recipe: lacks a recipe\n\n- **Commands:** `x`\n- **Retire when:** never\n"
	entries, problems := item.ParseWorkingMethods([]byte(md))
	if len(entries) != 1 || entries[0].MethodKey != "pip/offline-wheelhouse" {
		t.Fatalf("entries = %+v", entries)
	}
	if len(problems) != 3 {
		t.Fatalf("problems = %+v", problems)
	}
	if problems[2].Key != "no/recipe" {
		t.Fatalf("a heading with a broken body must keep its key: %+v", problems[2])
	}
}

func syncMethods(t *testing.T, s *store.Store, root string, at time.Time) item.SyncReport {
	t.Helper()
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{Root: root, At: at})
		return err
	}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	return report
}

type methodRow struct{ origin, state, hash, reason, summary string }

func wmExec(s *store.Store, query string, args ...any) (any, error) {
	return nil, s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	})
}

func wmCount(t *testing.T, s *store.Store, query string) (n int, err error) {
	t.Helper()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error { return r.QueryRow(query).Scan(&n) })
	return n, err
}

func readMethod(t *testing.T, s *store.Store, key string) (methodRow, bool) {
	t.Helper()
	var r methodRow
	err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT origin, state, content_hash, retired_reason, summary FROM working_methods WHERE method_key = ?`, key).Scan(&r.origin, &r.state, &r.hash, &r.reason, &r.summary)
	})
	if err != nil {
		return methodRow{}, false
	}
	return r, true
}

func TestWorkingMethodsSyncProjection(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)

	// Cold store, no tracked file: empty set, no error, no rows.
	syncMethods(t, s, root, at)
	if n, err := wmCount(t, s, `SELECT count(*) FROM working_methods`); err != nil || n != 0 {
		t.Fatalf("rows with no file = %d, %v", n, err)
	}
	for _, table := range []string{"working_method_reports", "working_method_deliveries", "working_method_failures"} {
		if _, err := wmCount(t, s, `SELECT count(*) FROM `+table); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}

	// A run-staged row exists for the key the tracked file is about to define.
	if _, err := wmExec(s, `INSERT INTO working_methods (method_key, origin, state, summary, commands_json, paths_json, recipe, retire_when, content_hash, created_at, updated_at) VALUES ('pip/offline-wheelhouse','run-staged','candidate','staged summary','["pip"]','[]','staged recipe','later','stagedhash',1,1)`); err != nil {
		t.Fatal(err)
	}

	other := validMethod()
	other.MethodKey = "go/offline-modcache"
	other.Summary = "Build offline"
	file := filepath.Join(root, "config", "tillr", "working-methods.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(entries ...item.WorkingMethodEntry) {
		t.Helper()
		if err := os.WriteFile(file, []byte(item.RenderWorkingMethods(entries)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(validMethod(), other)
	syncMethods(t, s, root, at)

	row, ok := readMethod(t, s, "pip/offline-wheelhouse")
	if !ok || row.origin != "tracked" || row.state != "active" || row.hash != item.EntryHash(validMethod()) || row.summary != validMethod().Summary {
		t.Fatalf("tracked must win over run-staged: %+v ok=%v", row, ok)
	}
	if row, ok := readMethod(t, s, "go/offline-modcache"); !ok || row.origin != "tracked" || row.state != "active" {
		t.Fatalf("second tracked row: %+v ok=%v", row, ok)
	}

	// Repeating the sync changes nothing; editing an entry advances its hash.
	syncMethods(t, s, root, at.Add(time.Minute))
	edited := validMethod()
	edited.Recipe = "pip install --no-index -r requirements.txt"
	write(edited, other)
	syncMethods(t, s, root, at.Add(2*time.Minute))
	row, _ = readMethod(t, s, "pip/offline-wheelhouse")
	if row.hash != item.EntryHash(edited) {
		t.Fatalf("hash did not advance: %+v", row)
	}

	// A malformed body keeps its row and warns; it is not a deletion.
	raw := item.RenderEntry(edited) + "\n### go/offline-modcache: broken\n\n- **Commands:** `x`\n"
	if err := os.WriteFile(file, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	report := syncMethods(t, s, root, at.Add(3*time.Minute))
	if row, _ := readMethod(t, s, "go/offline-modcache"); row.state != "active" {
		t.Fatalf("malformed section must not retire its row: %+v", row)
	}
	found := false
	for _, w := range report.Warnings {
		if w.Rule == "working-method-malformed" && w.Heading == "go/offline-modcache" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no malformed warning in %+v", report.Warnings)
	}

	// Deleting a heading retires the tracked row.
	write(edited)
	syncMethods(t, s, root, at.Add(4*time.Minute))
	row, _ = readMethod(t, s, "go/offline-modcache")
	if row.state != "retired" || row.reason != "removed-from-tracked-file" || row.origin != "tracked" {
		t.Fatalf("deleted heading: %+v", row)
	}
	if row, _ := readMethod(t, s, "pip/offline-wheelhouse"); row.state != "active" {
		t.Fatalf("kept heading retired: %+v", row)
	}

	// Removing the whole file retires the rest; run-staged rows are never touched by it.
	if _, err := wmExec(s, `INSERT INTO working_methods (method_key, origin, state, summary, commands_json, paths_json, recipe, retire_when, content_hash, created_at, updated_at) VALUES ('staged/only','run-staged','active','s','["x"]','[]','r','w','h',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	syncMethods(t, s, root, at.Add(5*time.Minute))
	if row, _ := readMethod(t, s, "pip/offline-wheelhouse"); row.state != "retired" {
		t.Fatalf("missing file must retire tracked rows: %+v", row)
	}
	if row, _ := readMethod(t, s, "staged/only"); row.state != "active" {
		t.Fatalf("run-staged row touched by tracked sync: %+v", row)
	}
}

func TestWorkingMethodReportsUniquePerRunAndEntry(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ins := `INSERT INTO working_method_reports (report_id, method_key, source_item_id, source_run_id, entry_hash, disposition, created_at) VALUES (?, 'k', 'i', 'r1', 'h', 'new', 1)`
	if _, err := wmExec(s, ins, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := wmExec(s, ins, "b"); err == nil {
		t.Fatal("duplicate (source_run_id, entry_hash) accepted")
	}
}

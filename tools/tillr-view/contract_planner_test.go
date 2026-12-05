package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// The view's tests never run tillr-drain. They replay its contract examples
// (tools/tillr-drain/contract/why/<name>/why.json, docs/design/tillr-utility-contracts.md
// P1) through a stub planner script, and assert contracted names (reason, class, where,
// mover owner), never the drain's sentences (P5).

const drainContractDir = "../tillr-drain/contract"

// drainNameSet reads one of the drain's closed name lists.
func drainNameSet(t *testing.T, name string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(drainContractDir, "names", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		set[line] = true
	}
	return set
}

// drainExample decodes a drain why example.
func drainExample(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(drainContractDir, "why", name, "why.json"))
	if err != nil {
		t.Fatalf("the drain's contract example %s: %v", name, err)
	}
	var answer map[string]any
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

func exampleRows(answer map[string]any) []map[string]any {
	var rows []map[string]any
	for _, r := range answer["rows"].([]any) {
		rows = append(rows, r.(map[string]any))
	}
	return rows
}

// exampleWaitingRows is an example's rows as the view reads them.
func exampleWaitingRows(t *testing.T, answer map[string]any) []waitingRow {
	t.Helper()
	raw, err := json.Marshal(answer["rows"])
	if err != nil {
		t.Fatal(err)
	}
	var rows []waitingRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// renameExampleItem points an example row at the item a fixture store holds.
func renameExampleItem(answer map[string]any, from, to string) {
	for _, row := range exampleRows(answer) {
		if row["item_id"] == from {
			row["item_id"] = to
		}
	}
}

// moverOwner is the contracted owner a mover names: the text before its first semicolon,
// or the whole mover when it has none.
func moverOwner(mover string) string {
	owner, _, _ := strings.Cut(mover, ";")
	return owner
}

// assertContractedHold checks a held row names only contracted values: a class, a
// reason and a mover owner from the drain's name sets.
func assertContractedHold(t *testing.T, reason, class, mover string) {
	t.Helper()
	if !drainNameSet(t, "hold-classes")[class] {
		t.Errorf("class %q is not in the drain's hold-classes", class)
	}
	if !drainNameSet(t, "hold-reasons")[reason] {
		t.Errorf("reason %q is not in the drain's hold-reasons", reason)
	}
	if !drainNameSet(t, "mover-owners")[moverOwner(mover)] {
		t.Errorf("mover %q names an owner outside the drain's mover-owners", mover)
	}
}

// stubPlannerAnswering writes a `tillr-drain` at path that answers every call with the
// given why answer. Builtins only, so it works under an empty PATH.
func stubPlannerAnswering(t *testing.T, path string, answer map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	quoted := strings.ReplaceAll(string(raw), "'", `'\''`)
	writeScript(t, path, "printf '%s\\n' '"+quoted+"'\n")
	return path
}

// contractPlanner is stubPlannerAnswering for a named example in dir/tillr-drain.
// edit may change the answer first.
func contractPlanner(t *testing.T, dir, example string, edit ...func(map[string]any)) string {
	t.Helper()
	answer := drainExample(t, example)
	for _, e := range edit {
		e(answer)
	}
	return stubPlannerAnswering(t, filepath.Join(dir, "tillr-drain"), answer)
}

var (
	unstampedViewOnce sync.Once
	unstampedViewBin  string
	unstampedViewErr  error

	stampedViewOnce sync.Once
	stampedViewBin  string
	stampedViewErr  error
)

func viewBuildDir() (string, error) {
	parent := os.Getenv("YOLO_DURABLE_DIR")
	if parent != "" {
		if info, err := os.Stat(parent); err != nil || !info.IsDir() {
			parent = ""
		}
	}
	return os.MkdirTemp(parent, "view-built-")
}

// unstampedView is a view with no build stamp: it compares nothing with its planner,
// so a stub planner is accepted.
func unstampedView(t *testing.T) string {
	t.Helper()
	unstampedViewOnce.Do(func() {
		dir, err := viewBuildDir()
		if err != nil {
			unstampedViewErr = err
			return
		}
		bin := filepath.Join(dir, "tillr-view")
		if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".").CombinedOutput(); err != nil {
			unstampedViewErr = fmt.Errorf("%v: %s", err, out)
			return
		}
		unstampedViewBin = bin
	})
	if unstampedViewErr != nil {
		t.Fatalf("building unstamped tillr-view: %v", unstampedViewErr)
	}
	return unstampedViewBin
}

// stampedView is a view built with the checkout's VCS stamp.
func stampedView(t *testing.T) string {
	t.Helper()
	// The default build stamps VCS info inside a checkout, as -buildvcs=true does.
	if bin := os.Getenv("TILLR_VIEW_TEST_SHARED_BIN"); bin != "" {
		return bin
	}
	stampedViewOnce.Do(func() {
		dir, err := viewBuildDir()
		if err != nil {
			stampedViewErr = err
			return
		}
		bin := filepath.Join(dir, "tillr-view")
		if out, err := exec.Command("go", "build", "-buildvcs=true", "-o", bin, ".").CombinedOutput(); err != nil {
			stampedViewErr = fmt.Errorf("%v: %s", err, out)
			return
		}
		stampedViewBin = bin
	})
	if stampedViewErr != nil {
		t.Fatalf("building stamped tillr-view: %v", stampedViewErr)
	}
	return stampedViewBin
}

// copyExecutable copies an executable.
func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	raw, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, raw, 0o755); err != nil {
		t.Fatal(err)
	}
}

// viewWithPlanner puts an unstamped view and a stub planner replaying example side by
// side in dir, the layout `just observatory` produces.
func viewWithPlanner(t *testing.T, dir, example string, edit ...func(map[string]any)) (view, planner string) {
	t.Helper()
	view = filepath.Join(dir, "tillr-view")
	copyExecutable(t, unstampedView(t), view)
	return view, contractPlanner(t, dir, example, edit...)
}

// currentStore creates a store with the view's own copy of the tables its reads need
// (testdata/serve-fixture.sql, plus the columns and tables the queue faces read): the view
// reads a store, so it must not link the drain's schema to have one to read.
func currentStore(t *testing.T, path string) {
	t.Helper()
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("testdata", "serve-fixture.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		string(schema),
		`ALTER TABLE runs ADD COLUMN end_cause TEXT`,
		`CREATE TABLE IF NOT EXISTS retries (retry_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, supersedes_run_id TEXT NOT NULL, requested_by TEXT NOT NULL, reason TEXT NOT NULL, requested_at INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS backend_windows (backend TEXT PRIMARY KEY, kind TEXT, fraction REAL, status TEXT, reset_at INTEGER, run_id TEXT)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("seeding the view's store: %v\n%s", err, stmt)
		}
	}
}

// withEdit applies edits to an answer and returns it.
func withEdit(answer map[string]any, edits ...func(map[string]any)) map[string]any {
	for _, e := range edits {
		e(answer)
	}
	return answer
}

// sameContractedRows reports whether the view showed the planner's rows: the same
// items, classes, locations and reasons, in order.
func sameContractedRows(got, want []waitingRow) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].ItemID != want[i].ItemID || got[i].Class != want[i].Class || got[i].Where != want[i].Where || got[i].Why != want[i].Why {
			return false
		}
	}
	return true
}

// TestHoldRulesContract verifies tillr-view reads the drain's updated hold-rules.json
// (with handler_kind and handler_id) and mover-owners.txt (including whale) cleanly.
func TestHoldRulesContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(drainContractDir, "holds", "hold-rules.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Reason      string `json:"reason"`
		Class       string `json:"class"`
		Where       string `json:"where"`
		Mover       string `json:"mover"`
		HandlerKind string `json:"handler_kind"`
		HandlerID   string `json:"handler_id"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("decoding hold-rules.json: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("hold-rules.json is empty")
	}
	for _, r := range rows {
		if r.Reason == "" || r.Class == "" || r.Where == "" || r.Mover == "" || r.HandlerKind == "" || r.HandlerID == "" {
			t.Errorf("incomplete hold-rules.json row: %+v", r)
		}
	}
	owners := drainNameSet(t, "mover-owners")
	if !owners["whale"] {
		t.Errorf("mover-owners.txt does not include \"whale\"")
	}
}

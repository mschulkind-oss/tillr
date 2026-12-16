package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

// TestEvalMineAttachesCriteriaAndLanded checks that mineEval reads the item's
// criteria and the matching landing from an optional-table store, and leaves
// the store file byte-identical.
func TestEvalMineAttachesCriteriaAndLanded(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "state.db")
	loop := filepath.Join(dir, "loop")
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY, item_id TEXT, seat TEXT, state TEXT, exit_code INTEGER,
		started_at INTEGER, finished_at INTEGER, usage_tokens INTEGER, usage_cost_usd REAL, parent_search_bash_calls INTEGER);
		INSERT INTO runs VALUES ('run-1','item-1','build','done',0,1000,1060,500,0.5,7);
		INSERT INTO runs VALUES ('run-2','item-2','build','done',0,1000,1060,500,0.5,7);
		CREATE TABLE item_criteria (item_id TEXT, criterion_id TEXT, text TEXT);
		INSERT INTO item_criteria VALUES ('item-1','c2','second'),('item-1','c1','first'),('item-2','c1','other');
		CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT, run_id TEXT, result TEXT,
		trunk_before TEXT, trunk_after TEXT, landed_tree TEXT, event_seq INTEGER);
		INSERT INTO landings VALUES ('l1','item-1','run-1','landed','aaa','bbb','ttt',5);
		INSERT INTO landings VALUES ('l2','item-2','other-run','landed','ccc','ddd','uuu',7);
		INSERT INTO landings VALUES ('l3','item-2','run-x','refused','eee','fff','vvv',9);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, r := range []string{"run-1", "run-2"} {
		d := filepath.Join(loop, r)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(d, "base_sha"), []byte("deadbeef\n"), 0o644)
		os.WriteFile(filepath.Join(d, "brief.md"), []byte("brief"), 0o644)
	}
	before, _ := os.ReadFile(store)
	sum := sha256.Sum256(before)

	c, err := mineEval(store, loop, []string{"build"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Tasks) != 2 {
		t.Fatalf("want 2 tasks, got %d", len(c.Tasks))
	}
	t1 := c.Tasks[0]
	wantCrit := []EvalCriterion{{CriterionID: "c1", Text: "first"}, {CriterionID: "c2", Text: "second"}}
	if !reflect.DeepEqual(t1.Criteria, wantCrit) {
		t.Fatalf("criteria = %+v", t1.Criteria)
	}
	wantLanded := &EvalLanded{Result: "landed", TrunkBefore: "aaa", TrunkAfter: "bbb", LandedTree: "ttt"}
	if !reflect.DeepEqual(t1.Landed, wantLanded) {
		t.Fatalf("landed = %+v", t1.Landed)
	}
	// run-2 has no run-matched landing, so it falls back to the latest landed
	// row for its item (l2); the refused row l3 is never used as an anchor.
	wantFallback := &EvalLanded{Result: "landed", TrunkBefore: "ccc", TrunkAfter: "ddd", LandedTree: "uuu"}
	if !reflect.DeepEqual(c.Tasks[1].Landed, wantFallback) {
		t.Fatalf("fallback landed = %+v", c.Tasks[1].Landed)
	}
	after, _ := os.ReadFile(store)
	if sha256.Sum256(after) != sum || !bytes.Equal(before, after) {
		t.Fatal("eval-mine mutated the store")
	}
}

func TestEvalCgroupLimitParsing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cgroup files are Linux-only")
	}
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := map[string]string{
		write("max.cpu", "max 100000\n"):     "unlimited",
		write("quota.cpu", "50000 100000\n"): "50000 100000",
		write("max.mem", "max\n"):            "unlimited",
		write("bytes.mem", "1073741824\n"):   "1073741824",
		write("empty", "  \n"):               "unknown",
		filepath.Join(dir, "absent"):         "unknown",
	}
	for path, want := range cases {
		if got := cgroupLimit(path); got != want {
			t.Errorf("cgroupLimit(%s) = %q, want %q", filepath.Base(path), got, want)
		}
	}
}

func TestEvalCompactionModeDefaults(t *testing.T) {
	cases := []struct{ explicit, dag, want string }{
		{"", "", "disabled"},
		{"", "disabled", "disabled"},
		{"", "abc123", "unspecified"},
		{"full", "", "full"},
		{"full", "abc123", "full"},
	}
	for _, c := range cases {
		if got := resolveCompactionMode(c.explicit, c.dag); got != c.want {
			t.Errorf("resolveCompactionMode(%q,%q) = %q, want %q", c.explicit, c.dag, got, c.want)
		}
	}
}

func TestEvalProvenanceHashesBriefTemplateAndReportsCompaction(t *testing.T) {
	repo, _ := evalGitRepo(t)
	tmpl := filepath.Join(repo, "config", "tillr", "brief-template.md")
	if err := os.MkdirAll(filepath.Dir(tmpl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmpl, []byte("template"), 0o644); err != nil {
		t.Fatal(err)
	}
	corpus := &EvalCorpus{CorpusSHA: "c"}
	p, err := collectProvenance(evalRunOpts{Repo: repo, Config: "x"}, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if p.BriefingHashes[tmpl] != hashFile(tmpl) || p.BriefingHashes[tmpl] == "missing" {
		t.Fatalf("brief template not hashed: %v", p.BriefingHashes)
	}
	if p.CompactionMode != "disabled" {
		t.Fatalf("compaction mode = %q", p.CompactionMode)
	}
	if _, ok := p.Environment["cpu_limit"]; !ok {
		t.Fatal("cpu_limit missing from environment")
	}
	if _, ok := p.Environment["memory_limit"]; !ok {
		t.Fatal("memory_limit missing from environment")
	}

	other := filepath.Join(t.TempDir(), "other.md")
	os.WriteFile(other, []byte("other"), 0o644)
	p2, err := collectProvenance(evalRunOpts{Repo: repo, Config: "x", BriefTemplate: other, ContextDAG: "abc", CompactionMode: ""}, corpus)
	if err != nil {
		t.Fatal(err)
	}
	if p2.BriefingHashes[other] != hashFile(other) {
		t.Fatalf("override not hashed: %v", p2.BriefingHashes)
	}
	if _, ok := p2.BriefingHashes[tmpl]; ok {
		t.Fatal("default template should be replaced by the explicit override")
	}
	if p2.CompactionMode != "unspecified" {
		t.Fatalf("compaction mode = %q", p2.CompactionMode)
	}
}

func TestEvalDiffSurfacesCompactionModeDifference(t *testing.T) {
	a := EvalProvenance{CompactionMode: "disabled"}
	b := EvalProvenance{CompactionMode: "unspecified"}
	fa, fb := provenanceFields(a), provenanceFields(b)
	if fa["compaction_mode"] == fb["compaction_mode"] {
		t.Fatalf("compaction_mode fields equal: %q", fa["compaction_mode"])
	}
}

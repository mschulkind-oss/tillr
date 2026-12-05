package drain

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/workingmethods"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func wmRevParse(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", ref).Output()
	if err != nil {
		t.Fatalf("git rev-parse %s: %v", ref, err)
	}
	return strings.TrimSpace(string(out))
}

func wmSeedItem(t *testing.T, ctx context.Context, dbPath, itemID, title, bodyRef string) {
	t.Helper()
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, body_ref, state, allowed_paths, updated_at) VALUES (?, ?, ?, 'in-queue', '[]', ?)`,
			itemID, title, bodyRef, time.Now().UTC().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES (?, 'c1', 'build passes', 'not-done')`, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func runPreflightCheckOnBrief(t *testing.T, briefPath string) {
	t.Helper()
	absPreflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	absBrief, err := filepath.Abs(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `. "$1" && PROG=test && preflight_brief "$2"`, "sh", absPreflight, absBrief)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preflight_brief failed on %s: %v\n%s", briefPath, err, out)
	}
}

// TestWorkingMethodRecordedByRunAppearsInLaterRunBrief settles a method reported by a landed
// run, then stages a different item and checks the brief, preflight, delivery row and cap.
func TestWorkingMethodRecordedByRunAppearsInLaterRunBrief(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-alpha")
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[working_methods]\nworker_activation = \"active\"\nbrief_scope = \"all\"\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure working_methods")
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}

	sample := item.WorkingMethodEntry{
		MethodKey: "pip/offline-wheelhouse", Summary: "Install from /opt/wheelhouse offline",
		Commands: []string{"pip install"}, Symptom: "Temporary failure in name resolution",
		Recipe:     "# comment line\npip install --no-index --find-links /opt/wheelhouse -r requirements.txt # {{literal}}\n## not a heading",
		RetireWhen: "wheelhouse flag wired into .justfile",
	}
	cfg := settings.WorkingMethods{WorkerActivation: settings.WorkingMethodActive, BriefScope: settings.BriefScopeAll}
	if err := workingmethods.SettleLandedReports(ctx, f.storePath, "item-alpha", "run-alpha", "sha1", []item.WorkingMethodEntry{sample}, "", "", cfg, time.Now()); err != nil {
		t.Fatal(err)
	}

	stage := func(id, runID string) string {
		t.Helper()
		wmSeedItem(t, ctx, f.storePath, id, "Build "+id, "docs/"+id+".md")
		if err := stager.Stage(ctx, StageSpec{ItemID: id, LaneID: id, RunID: runID, WorkingDir: WorktreeDir,
			BaseSHA: wmRevParse(t, f.root, "HEAD"), Backend: "fixture"}); err != nil {
			t.Fatalf("Stage %s: %v", id, err)
		}
		p := filepath.Join(f.laneRoot, id, BriefFile)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		runPreflightCheckOnBrief(t, p)
		return string(raw)
	}

	brief := stage("item-bravo", "run-item-bravo-a1-n1")
	for _, want := range []string{"### Recorded working methods", "pip/offline-wheelhouse", "> pip install --no-index --find-links /opt/wheelhouse -r requirements.txt", "> ## not a heading"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("bravo brief missing %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "item-alpha") || strings.Contains(brief, "run-alpha") {
		t.Fatalf("bravo brief leaked source item/run id:\n%s", brief)
	}
	count := func(q string, args ...any) int {
		s, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var n int
		if err := s.ReadTx(ctx, func(r *store.Reader) error { return r.QueryRow(q, args...).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM working_method_deliveries WHERE run_id = 'run-item-bravo-a1-n1' AND item_id = 'item-bravo' AND method_key = 'pip/offline-wheelhouse' AND delivery_kind = 'staged-brief'`); n != 1 {
		t.Fatalf("deliveries = %d, want 1", n)
	}

	// Many large methods overflow the 2048-byte section: summarized, event emitted.
	// One ending call carries at most three entries and 600 recipe bytes each, so two calls.
	for call, keys := range [][]string{{"m/one", "m/two", "m/three"}, {"m/four", "m/five"}} {
		var many []item.WorkingMethodEntry
		for _, k := range keys {
			many = append(many, item.WorkingMethodEntry{MethodKey: k, Summary: "big " + k, Commands: []string{"tool " + k},
				Recipe: strings.Repeat("step with text; ", 30) + k, RetireWhen: "never"})
		}
		runID := "run-alpha-more-" + string(rune('a'+call))
		if err := workingmethods.SettleLandedReports(ctx, f.storePath, "item-alpha", runID, "sha2", many, "", "", cfg, time.Now()); err != nil {
			t.Fatal(err)
		}
		if n := count(`SELECT count(*) FROM working_methods WHERE method_key LIKE 'm/%'`); n != 3 && n != 5 {
			t.Fatalf("settled %d overflow methods after call %d (malformed entry?)", n, call)
		}
	}
	brief = stage("item-charlie", "run-item-charlie-a1-n1")
	section := brief[strings.Index(brief, "### Recorded working methods"):]
	// The section is the header plus every following paragraph the renderer produced; the
	// template text after {{METHOD}} starts a paragraph that is none of those.
	var kept []string
	for _, para := range strings.Split(section, "\n\n") {
		if len(kept) > 0 && !strings.HasPrefix(para, "- ") && !strings.HasPrefix(para, "Additional matching") {
			break
		}
		kept = append(kept, para)
	}
	section = strings.Join(kept, "\n\n")
	if len(section) > workingmethods.MaxBriefMethodsBytes {
		t.Fatalf("section is %d bytes, cap %d:\n%s", len(section), workingmethods.MaxBriefMethodsBytes, section)
	}
	if !strings.Contains(brief, "Additional matching methods (summarized)") {
		t.Fatalf("overflow not summarized:\n%s", section)
	}
	if n := count(`SELECT count(*) FROM events WHERE kind = ?`, workingmethods.WorkingMethodsOverBudgetKind); n != 1 {
		t.Fatalf("over-budget events = %d, want 1", n)
	}
}

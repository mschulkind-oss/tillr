package shards

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wholeSuiteRig is a repository (a directory with .git) holding tools/mod, a loop store and a
// TMPDIR outside it, with TILLR_RUN_ID set the way a lane worker has it.
func wholeSuiteRig(t *testing.T) (module, store, log string) {
	t.Helper()
	base := resolvePath(t.TempDir())
	repo := filepath.Join(base, "repo")
	module = filepath.Join(repo, "tools", "mod")
	store = filepath.Join(repo, ".tillr")
	for _, d := range []string{filepath.Join(repo, ".git"), module, store, filepath.Join(base, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log = filepath.Join(base, "shim-refusals.jsonl")
	t.Setenv("TMPDIR", filepath.Join(base, "tmp"))
	t.Setenv("YOLO_DURABLE_DIR", "")
	t.Setenv("TILLR_REPO_ROOT", repo)
	t.Setenv("TILLR_RUN_ID", "run-7")
	t.Setenv("TILLR_LANE_ID", "lane-01")
	t.Setenv("TILLR_LOOP_STORE", store)
	t.Setenv("TILLR_SHIM_LOG", log)
	return module, store, log
}

func TestWholeSuiteRefusedWithoutGrantAndLogged(t *testing.T) {
	module, _, log := wholeSuiteRig(t)
	err := CheckWholeSuiteWorkerRefusal(module)
	if err == nil {
		t.Fatal("expected a refusal for a repository module with no grant")
	}
	for _, want := range []string{"tillr-gate/whole-suite", "go test -exec true ./...", "tillr-gate shards tools/mod", "Remedy:"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
	data, _ := os.ReadFile(log)
	for _, want := range []string{`"kind":"shim.refusal"`, `"rule":"whole-suite"`, `"tool":"tillr-gate"`, `"target":"tools/mod"`, `"run_id":"run-7"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("log lacks %s: %s", want, data)
		}
	}
	if _, err := Run(module, 1, nil, t.TempDir(), "", RunOptions{}); err == nil || !strings.Contains(err.Error(), "whole-suite") {
		t.Fatalf("Run did not refuse: %v", err)
	}
}

func TestWholeSuiteIgnoresSelfBypassVariables(t *testing.T) {
	module, _, _ := wholeSuiteRig(t)
	t.Setenv("TILLR_SHIM_BYPASS_GO_WHOLE_SUITE", "I need the whole module to finish this task")
	t.Setenv("TILLR_SHIM_BYPASS_TILLR_GATE_WHOLE_SUITE", "same")
	if err := CheckWholeSuiteWorkerRefusal(module); err == nil {
		t.Fatal("a bypass variable lifted the whole-suite refusal")
	}
}

func TestWholeSuiteGrantIsSingleUse(t *testing.T) {
	module, store, _ := wholeSuiteRig(t)
	grant := filepath.Join(store, "suite-grants", "run-7", "tools__mod.json")
	if err := os.MkdirAll(filepath.Dir(grant), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grant, []byte(`{"module":"tools/mod","reason":"broad change","granted_by":"drain"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckWholeSuiteWorkerRefusal(module); err != nil {
		t.Fatalf("a granted run was refused: %v", err)
	}
	if _, err := os.Stat(grant + ".used"); err != nil {
		t.Fatalf("the grant was not marked spent: %v", err)
	}
	if err := CheckWholeSuiteWorkerRefusal(module); err == nil {
		t.Fatal("a spent grant allowed a second run")
	}
}

func TestWholeSuiteGrantIsPerRunAndModule(t *testing.T) {
	module, store, _ := wholeSuiteRig(t)
	for _, name := range []string{filepath.Join("run-8", "tools__mod.json"), filepath.Join("run-7", "tools__other.json")} {
		p := filepath.Join(store, "suite-grants", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckWholeSuiteWorkerRefusal(module); err == nil {
		t.Fatal("another run's or module's grant allowed this run")
	}
}

func TestWholeSuiteRefusesForksAndAllowsFixtures(t *testing.T) {
	module, _, _ := wholeSuiteRig(t)
	forks := filepath.Join(filepath.Dir(filepath.Dir(module)), ".forks", "pi", "mod")
	if err := CheckWholeSuiteWorkerRefusal(forks); err == nil {
		t.Fatal("a .forks/ module was allowed")
	}
	fixture := filepath.Join(os.Getenv("TMPDIR"), "fixture")
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckWholeSuiteWorkerRefusal(fixture); err != nil {
		t.Fatalf("a fixture under TMPDIR was refused: %v", err)
	}
	t.Setenv("TILLR_RUN_ID", "")
	if err := CheckWholeSuiteWorkerRefusal(module); err != nil {
		t.Fatalf("a run with no TILLR_RUN_ID was refused: %v", err)
	}
}

func TestProofSlotRefusedEvenWithGrantAndFixtureExempt(t *testing.T) {
	module, store, log := wholeSuiteRig(t)
	grant := suiteGrantPath(store, "run-7", "tools/mod")
	if err := os.MkdirAll(filepath.Dir(grant), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grant, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := CheckProofSlotWorkerRefusal(module)
	if err == nil || !strings.Contains(err.Error(), "--slot-class proof") {
		t.Fatalf("proof class not refused: %v", err)
	}
	if _, serr := os.Stat(grant); serr != nil {
		t.Fatalf("a refused proof run spent the grant: %v", serr)
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), `"rule":"whole-suite"`) {
		t.Errorf("proof refusal not logged: %s", data)
	}
	if code := RunCLI([]string{"--slot-class", "proof", module}); code != 1 {
		t.Fatalf("RunCLI exit = %d, want 1", code)
	}
	fixture := filepath.Join(os.Getenv("TMPDIR"), "fixture")
	if err := os.MkdirAll(fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckProofSlotWorkerRefusal(fixture); err != nil {
		t.Fatalf("fixture refused: %v", err)
	}
	t.Setenv("TILLR_RUN_ID", "")
	if err := CheckProofSlotWorkerRefusal(module); err != nil {
		t.Fatalf("operator run refused: %v", err)
	}
}

func TestRefusalPrintsEvidenceReproduceRemedy(t *testing.T) {
	module, _, _ := wholeSuiteRig(t)
	ev := filepath.Join(t.TempDir(), "evidence.json")
	if err := os.WriteFile(ev, []byte(`{"failures":[{"reproduce":"cd tools/mod && go test ./p -run '^TestC$'"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_EVIDENCE_FILE", ev)
	err := CheckWholeSuiteWorkerRefusal(module)
	if err == nil {
		t.Fatal("expected refusal")
	}
	for _, want := range []string{"1. Check", "2. Run every test", "3. Reproduce", "-run '^TestC$'"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
}

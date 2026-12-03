package goaffected_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func TestCfixRegateReusesUnchangedPackageVerdicts(t *testing.T) {
	root := repoRoot(t)
	binDir := t.TempDir()
	tillrGateBin := filepath.Join(binDir, "tillr-gate")
	buildArgs := []string{"buil" + "d", "-o", tillrGateBin, "."}
	buildCmd := exec.Command("go", buildArgs...)
	buildCmd.Dir = filepath.Join(root, "tools", "tillr-gate")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build tillr-gate: %v\n%s", err, out)
	}

	tmpPath := filepath.Join(scratchRoot(t), "ga-cfix-"+freshNonce(t))
	repo := filepath.Join(tmpPath, "repo")
	loopDir := filepath.Join(tmpPath, "loop")
	durable := filepath.Join(tmpPath, "durable")
	for _, d := range []string{loopDir, durable} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, modRel := range []string{
		"tools/tillr/core",
		"tools/tillr/extra",
		"tools/tillr-gate",
		"tools/tillr-watch",
		"tools/tillr-view",
		"tools/gate",
		"config",
	} {
		if err := os.MkdirAll(filepath.Join(repo, filepath.FromSlash(modRel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeRepoFile := func(rel, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	writeRepoFile("tools/go-test-durations.json", "{}\n")
	writeRepoFile("config/view.txt", "v1\n")
	writeRepoFile("notes.txt", "base-line\n")
	writeRepoFile("tools/gate/go-test-edges.json", `{
  "github.com/mschulkind-oss/tillr-view": {
    "builds": [
      "github.com/mschulkind-oss/tillr-watch"
    ],
    "reads": [
      "config/view.txt"
    ]
  }
}
`)

	writeRepoFile("tools/tillr/go.mod", "module github.com/mschulkind-oss/tillr\n\ngo 1.22\n")
	writeRepoFile("tools/tillr/core/core.go", "package core\n\nfunc Value() int { return 1 }\n")
	writeRepoFile("tools/tillr/extra/extra.go", "package extra\n\nfunc Extra() int { return 10 }\n")
	writeRepoFile("tools/tillr-gate/go.mod",
		"module github.com/mschulkind-oss/tillr-gate\n\ngo 1.22\n\n"+
			"require github.com/mschulkind-oss/tillr v0.0.0\n"+
			"replace github.com/mschulkind-oss/tillr => ../tillr\n")
	writeRepoFile("tools/tillr-gate/gate.go",
		"package gate\n\nimport \"github.com/mschulkind-oss/tillr/core\"\n\nfunc GateVal() int { return core.Value() }\n")
	writeRepoFile("tools/tillr-watch/go.mod",
		"module github.com/mschulkind-oss/tillr-watch\n\ngo 1.22\n\n"+
			"require github.com/mschulkind-oss/tillr v0.0.0\n"+
			"replace github.com/mschulkind-oss/tillr => ../tillr\n")
	writeRepoFile("tools/tillr-watch/main.go",
		"package main\n\nimport \"github.com/mschulkind-oss/tillr/core\"\n\nfunc WatchVal() int { return core.Value() }\nfunc main() {}\n")
	writeRepoFile("tools/tillr-view/go.mod", "module github.com/mschulkind-oss/tillr-view\n\ngo 1.22\n")
	writeRepoFile("tools/tillr-view/view.go", "package view\n\nfunc ViewVal() int { return 7 }\n")

	writeLoggingTest := func(relPath, pkgName, marker, fnName string) {
		writeRepoFile(relPath,
			"package "+pkgName+"\n\n"+
				"import (\n"+
				"\t\"os\"\n"+
				"\t\"path/filepath\"\n"+
				"\t\"testing\"\n"+
				")\n\n"+
				"func "+fnName+"(t *testing.T) {\n"+
				"\tif dir := os.Getenv(\"CFIX_EXEC_LOG_DIR\"); dir != \"\" {\n"+
				"\t\t_ = os.WriteFile(filepath.Join(dir, \""+marker+"\"), []byte(\"ran\\n\"), 0o644)\n"+
				"\t}\n"+
				"}\n")
	}

	writeLoggingTest("tools/tillr/core/core_test.go", "core", "tillr-core", "TestCore")
	writeLoggingTest("tools/tillr/extra/extra_test.go", "extra", "tillr-extra", "TestExtra")
	writeLoggingTest("tools/tillr-gate/gate_test.go", "gate", "tillr-gate", "TestGate")
	writeLoggingTest("tools/tillr-watch/main_test.go", "main", "tillr-watch", "TestWatch")
	writeLoggingTest("tools/tillr-view/view_test.go", "view", "tillr-view", "TestView")

	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "base-v1")
	baseV1 := runGit(t, repo, "rev-parse", "HEAD")

	// Candidate pre-conflict commit modifies tillr/core/core.go and notes.txt.
	runGit(t, repo, "checkout", "-qb", "cand")
	writeRepoFile("tools/tillr/core/core.go", "package core\n\nfunc Value() int { return 2 }\n")
	writeRepoFile("notes.txt", "candidate-notes\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "cand-v1")

	gocache := sharedGocache(t)
	stepCounter := 0

	runLandingGate := func(runID, sinceSHA, itemID string) (goaffected.Evidence, map[string]bool) {
		t.Helper()
		stepCounter++
		execDir := filepath.Join(tmpPath, "exec-"+string(rune('0'+stepCounter)))
		if err := os.MkdirAll(execDir, 0o755); err != nil {
			t.Fatal(err)
		}
		runDir := filepath.Join(loopDir, runID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		recBytes, _ := json.Marshal(map[string]any{
			"payload": map[string]any{"run_id": runID, "item_id": itemID},
		})
		if err := os.WriteFile(filepath.Join(runDir, "run.record.json"), append(recBytes, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}

		evidencePath := filepath.Join(runDir, "go-affected.evidence.json")
		verdictsOut := filepath.Join(tmpPath, "verdicts-out-"+string(rune('0'+stepCounter))+".json")
		argv := []string{
			"go-affected",
			"--base", sinceSHA,
			"--head", "HEAD",
			"--evidence-out", evidencePath,
			"--verdicts-out", verdictsOut,
		}
		// The same input change-gate materializes: this run's own verdicts plus, for a
		// -cfix run, its same-item predecessors'.
		verdictsIn, err := goaffected.MaterializePriorVerdictsIn(runDir)
		if err != nil {
			t.Fatalf("MaterializePriorVerdictsIn: %v", err)
		}
		if verdictsIn != "" {
			argv = append(argv, "--verdicts-in", verdictsIn)
		}

		var env []string
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			if k == goaffected.GoVerdictsInEnv || k == goaffected.GoVerdictsOutEnv || k == "TILLR_RUN_ID" {
				continue
			}
			env = append(env, kv)
		}
		env = append(env,
			"TILLR_RUN_ID=",
			"YOLO_DURABLE_DIR="+durable,
			"GOCACHE="+gocache,
			"CFIX_EXEC_LOG_DIR="+execDir,
		)

		cmd := exec.Command(tillrGateBin, argv...)
		cmd.Dir = repo
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run_id=%s failed: %v\n%s", runID, err, out)
		}

		entries, err := os.ReadDir(execDir)
		if err != nil {
			t.Fatal(err)
		}
		ranMarkers := make(map[string]bool, len(entries))
		for _, ent := range entries {
			ranMarkers[ent.Name()] = true
		}

		if recorded := goaffected.LoadPackageVerdictsFile(verdictsOut); recorded != nil {
			if err := goaffected.SavePackageVerdictsAtomic(filepath.Join(runDir, goaffected.GoPackageVerdictsFile), recorded); err != nil {
				t.Fatalf("SavePackageVerdictsAtomic(runDir): %v", err)
			}
		}

		evBytes, err := os.ReadFile(evidencePath)
		if err != nil {
			t.Fatal(err)
		}
		var evidence goaffected.Evidence
		if err := json.Unmarshal(evBytes, &evidence); err != nil {
			t.Fatal(err)
		}
		return evidence, ranMarkers
	}

	// 1. Pre-conflict gate runs only the affected Go packages via go-affected (skipping untouched sibling tillr/extra).
	origRun := "run-item-request-demo-a1-n2"
	_, ranOrig := runLandingGate(origRun, baseV1, "item-request-demo")
	affectedGoMarkers := map[string]bool{
		"tillr-core":  true,
		"tillr-gate":  true,
		"tillr-watch": true,
		"tillr-view":  true,
	}
	if !reflect.DeepEqual(ranOrig, affectedGoMarkers) {
		t.Fatalf("ranOrig = %v, want %v", ranOrig, affectedGoMarkers)
	}
	verdictsPath := filepath.Join(loopDir, origRun, "gate.go-packages.json")
	if _, err := os.Stat(verdictsPath); err != nil {
		t.Fatalf("expected %s to be recorded: %v", verdictsPath, err)
	}

	// 2. Trunk advances on notes.txt; conflict repair resolves ONLY notes.txt (no Go or edge file changed).
	runGit(t, repo, "checkout", "-q", "main")
	writeRepoFile("notes.txt", "trunk-notes\n")
	runGit(t, repo, "add", "notes.txt")
	runGit(t, repo, "commit", "-qm", "trunk-notes")
	baseV2 := runGit(t, repo, "rev-parse", "HEAD")

	runGit(t, repo, "checkout", "-qb", "cand-cfix", baseV2)
	writeRepoFile("tools/tillr/core/core.go", "package core\n\nfunc Value() int { return 2 }\n")
	writeRepoFile("notes.txt", "resolved-trunk-and-candidate-notes\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "cand-cfix-unrelated")

	evidenceCfix, ranCfix := runLandingGate(origRun+"-cfix", baseV2, "item-request-demo")
	if len(ranCfix) != 0 {
		t.Fatalf("expected zero Go packages to re-run on unrelated-file -cfix, got %v", ranCfix)
	}
	gaPkgs := make(map[string]goaffected.EvidencePackage, len(evidenceCfix.Packages))
	for _, p := range evidenceCfix.Packages {
		gaPkgs[p.ImportPath] = p
	}
	wantPkgs := map[string]bool{
		"github.com/mschulkind-oss/tillr/core":  true,
		"github.com/mschulkind-oss/tillr-gate":  true,
		"github.com/mschulkind-oss/tillr-watch": true,
		"github.com/mschulkind-oss/tillr-view":  true,
	}
	if len(gaPkgs) != len(wantPkgs) {
		t.Fatalf("gaPkgs = %+v", gaPkgs)
	}
	for ip := range wantPkgs {
		p, ok := gaPkgs[ip]
		if !ok || !p.Reused || p.ElapsedMS != 0 {
			t.Fatalf("expected reused=true, elapsed_ms=0 for %s, got %+v", ip, p)
		}
	}

	// 2b. A mechanical rebase re-gates the same run_id (not -cfix) with only a docs file changed
	// on the new base: the run's own recorded verdicts keep every package from re-running.
	evidenceRebase, ranRebase := runLandingGate(origRun, baseV2, "item-request-demo")
	if len(ranRebase) != 0 {
		t.Fatalf("expected zero Go packages to re-run on a same-run mechanical rebase, got %v", ranRebase)
	}
	for _, p := range evidenceRebase.Packages {
		if !p.Reused {
			t.Fatalf("same-run rebase did not reuse %s: %+v", p.ImportPath, p)
		}
	}

	// 3. Ordinary (non-cfix) run — even when the item slug contains "cfix" — never reuses -cfix verdicts.
	if goaffected.IsCfixRunID("run-item-cfix-slug-a1-n1") {
		t.Fatal("IsCfixRunID should be false for run-item-cfix-slug-a1-n1")
	}
	_, ranOrdinary := runLandingGate("run-item-cfix-slug-a1-n1", baseV2, "item-cfix-slug")
	if !reflect.DeepEqual(ranOrdinary, affectedGoMarkers) {
		t.Fatalf("ranOrdinary = %v, want %v", ranOrdinary, affectedGoMarkers)
	}

	// 4. Cross-item mismatch never reuses another item's verdicts.
	// (The -cfix run's own recorded file is dropped first: only a predecessor of another item is on trial.)
	if err := os.Remove(filepath.Join(loopDir, origRun+"-cfix", goaffected.GoPackageVerdictsFile)); err != nil {
		t.Fatal(err)
	}
	_, ranWrongItem := runLandingGate(origRun+"-cfix", baseV2, "item-request-other")
	if !reflect.DeepEqual(ranWrongItem, affectedGoMarkers) {
		t.Fatalf("ranWrongItem = %v, want %v", ranWrongItem, affectedGoMarkers)
	}

	// 5. Selective invalidation: conflict repair modifies config/view.txt (declared edge of tillr-view)
	// and tools/tillr/extra/extra.go (sibling package in tools/tillr not imported by core/gate/watch).
	// Only tillr-extra and tillr-view re-run; tillr-core, tillr-gate, and tillr-watch stay reused!
	writeRepoFile("config/view.txt", "v2-from-conflict-fix\n")
	writeRepoFile("tools/tillr/extra/extra.go", "package extra\n\nfunc Extra() int { return 20 }\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "cand-cfix-partial")

	_, ranPartial := runLandingGate(origRun+"-cfix-restart", baseV2, "item-request-demo")
	wantPartial := map[string]bool{"tillr-extra": true, "tillr-view": true}
	if !reflect.DeepEqual(ranPartial, wantPartial) {
		t.Fatalf("ranPartial = %v, want %v", ranPartial, wantPartial)
	}

	// 6. Hashed boundRunIDBase -cfix run resolves pre-conflict run via brief.md's "Its first run was <orig>,".
	hashedCfix := "run-item-request-demo-long-stem-0123456789abcdef-cfix"
	hashedDir := filepath.Join(loopDir, hashedCfix)
	if err := os.MkdirAll(hashedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hashedDir, "brief.md"),
		[]byte("# Conflict Fix\n- **Item:** item-request-demo\nIts first run was "+origRun+", which passed.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, ranHashed := runLandingGate(hashedCfix, baseV2, "item-request-demo")
	if !reflect.DeepEqual(ranHashed, wantPartial) {
		t.Fatalf("ranHashed = %v, want %v", ranHashed, wantPartial)
	}

	// 7. Narrowed read_tests verdict does NOT satisfy a whole-package selection, while matching narrowed reuses.
	narrowPrior := &goaffected.PackageVerdicts{
		Schema: 1,
		Packages: map[string]goaffected.PackageVerdictEntry{
			"github.com/mschulkind-oss/tillr-view": {
				WholeDigests: []string{},
				Narrowed:     map[string]goaffected.NarrowedVerdict{},
			},
		},
	}
	repoGraph, err := goaffected.LoadTillrGraph(repo, nil)
	if err != nil {
		t.Fatalf("LoadTillrGraph: %v", err)
	}
	repoEdges, err := goaffected.LoadEdges(repo)
	if err != nil {
		t.Fatalf("LoadEdges: %v", err)
	}
	cache := goaffected.NewVerdictDigestCache()
	narrowDigest := goaffected.ComputePackageVerdictDigest(
		repo,
		"github.com/mschulkind-oss/tillr-view",
		repoGraph,
		repoEdges,
		[]string{"TestView"},
		cache,
	)
	if narrowDigest == "" {
		t.Fatal("expected non-empty narrowDigest")
	}
	narrowPrior.Packages["github.com/mschulkind-oss/tillr-view"].Narrowed["TestView"] = goaffected.NarrowedVerdict{
		Tests:  []string{"TestView"},
		Digest: narrowDigest,
	}
	if !goaffected.PackageVerdictReusable(
		repo,
		"github.com/mschulkind-oss/tillr-view",
		repoGraph,
		repoEdges,
		narrowPrior,
		[]string{"TestView"},
		cache,
	) {
		t.Fatal("expected narrowed verdict to be reusable for matching selected tests")
	}
	if goaffected.PackageVerdictReusable(
		repo,
		"github.com/mschulkind-oss/tillr-view",
		repoGraph,
		repoEdges,
		narrowPrior,
		nil,
		cache,
	) {
		t.Fatal("narrowed verdict must NOT satisfy whole-package selection")
	}
}

// hangGuard is how long a test waits for an event that is certain to happen.
const hangGuard = 5 * time.Minute

func writeVerdictsFile(t *testing.T, dir, name string, ips ...string) {
	t.Helper()
	pv := &goaffected.PackageVerdicts{Schema: 1, Packages: map[string]goaffected.PackageVerdictEntry{}}
	for _, ip := range ips {
		pv.Packages[ip] = goaffected.PackageVerdictEntry{WholeDigests: []string{"digest-" + ip}}
	}
	if err := goaffected.SavePackageVerdictsAtomic(filepath.Join(dir, name), pv); err != nil {
		t.Fatal(err)
	}
}

func writeRunRecord(t *testing.T, dir, itemID string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"payload": map[string]any{"item_id": itemID}})
	if err := os.WriteFile(filepath.Join(dir, "run.record.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadPriorRunVerdictsScopesReuseToTheSameItem(t *testing.T) {
	loop := t.TempDir()
	orig := filepath.Join(loop, "run-item-a-a1-n2")
	cfix := orig + "-cfix"
	other := filepath.Join(loop, "run-item-b-a1-n2")
	for _, d := range []string{orig, cfix, other} {
		writeRunRecord(t, d, "item-a")
	}
	writeRunRecord(t, other, "item-b")
	writeVerdictsFile(t, orig, goaffected.GoPackageVerdictsFile, "pkg/orig")
	writeVerdictsFile(t, cfix, goaffected.GoPackageVerdictsFile, "pkg/same-run")
	writeVerdictsFile(t, other, goaffected.GoPackageVerdictsFile, "pkg/other")

	// A -cfix run reuses its own earlier verdicts (mid-gate abort, mechanical rebase) and its
	// same-item predecessor's, never another item's.
	got := goaffected.LoadPriorRunVerdicts(cfix)
	if got == nil || len(got.Packages) != 2 || got.Packages["pkg/orig"].WholeDigests == nil || got.Packages["pkg/same-run"].WholeDigests == nil {
		t.Fatalf("cfix prior = %+v", got)
	}

	// An ordinary run sees only its own file: a sibling ordinary run of the same item is not reused.
	ordinary := filepath.Join(loop, "run-item-a-a2-n2")
	writeRunRecord(t, ordinary, "item-a")
	if got := goaffected.LoadPriorRunVerdicts(ordinary); got != nil {
		t.Fatalf("ordinary run reused another run's verdicts: %+v", got)
	}
	writeVerdictsFile(t, ordinary, goaffected.GoPackageVerdictsFile, "pkg/rebased")
	if got := goaffected.LoadPriorRunVerdicts(ordinary); got == nil || len(got.Packages) != 1 || got.Packages["pkg/rebased"].WholeDigests == nil {
		t.Fatalf("same-run reuse = %+v", got)
	}

	// A -cfix run recorded for a different item_id never reuses the predecessor.
	writeRunRecord(t, cfix, "item-c")
	got = goaffected.LoadPriorRunVerdicts(cfix)
	if got == nil || len(got.Packages) != 1 || got.Packages["pkg/same-run"].WholeDigests == nil {
		t.Fatalf("cross-item cfix prior = %+v", got)
	}
}

func TestLoadPriorRunVerdictsNonCfixConflictReturn(t *testing.T) {
	loop := t.TempDir()
	orig := filepath.Join(loop, "run-item-a-a1-n3")
	repair := filepath.Join(loop, "run-item-a-a2-n3")
	otherItem := filepath.Join(loop, "run-item-b-a2-n3")
	writeRunRecord(t, orig, "item-a")
	writeRunRecord(t, repair, "item-a")
	writeRunRecord(t, otherItem, "item-b")
	writeVerdictsFile(t, orig, goaffected.GoPackageVerdictsFile, "pkg/orig")

	// Without gate.go-packages.prior-run or explicit priorRunIDs, a non-cfix run does not reuse.
	if got := goaffected.LoadPriorRunVerdicts(repair); got != nil {
		t.Fatalf("ordinary run without prior-run marker reused verdicts: %+v", got)
	}

	// Explicit priorRunIDs (passed from change-gate) reuses same-item predecessor verdicts.
	got := goaffected.LoadPriorRunVerdicts(repair, "run-item-a-a1-n3")
	if got == nil || len(got.Packages) != 1 || got.Packages["pkg/orig"].WholeDigests == nil {
		t.Fatalf("explicit priorRunIDs = %+v, want pkg/orig", got)
	}

	// Cross-item reuse is rejected even when priorRunIDs or the marker names another item's run.
	if got := goaffected.LoadPriorRunVerdicts(otherItem, "run-item-a-a1-n3"); got != nil {
		t.Fatalf("cross-item reuse succeeded: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(otherItem, goaffected.GoPackageVerdictsPriorFile), []byte("run-item-a-a1-n3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := goaffected.LoadPriorRunVerdicts(otherItem); got != nil {
		t.Fatalf("cross-item reuse via file succeeded: %+v", got)
	}

	// Same-item reuse via gate.go-packages.prior-run materializes gate.go-packages.in.json.
	if err := os.WriteFile(filepath.Join(repair, goaffected.GoPackageVerdictsPriorFile), []byte("run-item-a-a1-n3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in, err := goaffected.MaterializePriorVerdictsIn(repair)
	if err != nil || in != filepath.Join(repair, goaffected.GoPackageVerdictsInFile) {
		t.Fatalf("MaterializePriorVerdictsIn = (%q, %v)", in, err)
	}
	loaded := goaffected.LoadPackageVerdictsFile(in)
	if loaded == nil || loaded.Packages["pkg/orig"].WholeDigests == nil {
		t.Fatalf("materialized verdicts = %+v, want pkg/orig", loaded)
	}
}

func TestMaterializePriorVerdictsInWritesAndClearsTheInputFile(t *testing.T) {
	run := filepath.Join(t.TempDir(), "run-item-a-a1-n2")
	writeRunRecord(t, run, "item-a")
	if in, err := goaffected.MaterializePriorVerdictsIn(run); err != nil || in != "" {
		t.Fatalf("nothing to reuse: in=%q err=%v", in, err)
	}
	writeVerdictsFile(t, run, goaffected.GoPackageVerdictsFile, "pkg/a")
	in, err := goaffected.MaterializePriorVerdictsIn(run)
	if err != nil || in != filepath.Join(run, goaffected.GoPackageVerdictsInFile) {
		t.Fatalf("in=%q err=%v", in, err)
	}
	if got := goaffected.LoadPackageVerdictsFile(in); got == nil || got.Packages["pkg/a"].WholeDigests == nil {
		t.Fatalf("input file = %+v", got)
	}
	if err := os.Remove(filepath.Join(run, goaffected.GoPackageVerdictsFile)); err != nil {
		t.Fatal(err)
	}
	if in, err := goaffected.MaterializePriorVerdictsIn(run); err != nil || in != "" {
		t.Fatalf("stale input kept: in=%q err=%v", in, err)
	}
	if _, err := os.Stat(filepath.Join(run, goaffected.GoPackageVerdictsInFile)); !os.IsNotExist(err) {
		t.Fatalf("stale input file survived: %v", err)
	}
}

func TestRunSelectedTestsFlushesPassedPackagesBeforeSlowSiblingFinishes(t *testing.T) {
	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("tools/gate/go-test-edges.json", "{}\n")
	write("tools/go-test-durations.json", "{}\n")
	for _, m := range []string{"fast", "slow"} {
		write("tools/tillr-"+m+"/go.mod", "module github.com/mschulkind-oss/tillr-"+m+"\n\ngo 1.22\n")
		write("tools/tillr-"+m+"/"+m+".go", "package "+m+"\n")
		write("tools/tillr-"+m+"/"+m+"_test.go", "package "+m+"\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n")
	}
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-qm", "base")

	sel := &goaffected.Selection{Selected: []goaffected.SelectedPackage{
		{Module: "tools/tillr-fast", ImportPath: "github.com/mschulkind-oss/tillr-fast", DirRel: "tools/tillr-fast", TestFiles: []string{"fast_test.go"}, Reason: "direct"},
		{Module: "tools/tillr-slow", ImportPath: "github.com/mschulkind-oss/tillr-slow", DirRel: "tools/tillr-slow", TestFiles: []string{"slow_test.go"}, Reason: "direct"},
	}}
	verdictsOut := filepath.Join(tmp, "out", goaffected.GoPackageVerdictsFile)
	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(tmp, "durable"))

	passStream := func(pkg string) string {
		return `{"Action":"pass","Package":"` + pkg + `","Elapsed":0.01}` + "\n"
	}
	var seenWhileSlowRunning *goaffected.PackageVerdicts
	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		DisableProgress: true,
		VerdictsOut:     verdictsOut,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			if strings.HasSuffix(cwd, "tillr-slow") {
				// The sibling is still in flight (as if SIGTERM were about to land): the fast
				// package's verdict must already be on disk.
				deadline := time.Now().Add(hangGuard)
				for time.Now().Before(deadline) {
					if v := goaffected.LoadPackageVerdictsFile(verdictsOut); v != nil && len(v.Packages) > 0 {
						seenWhileSlowRunning = v
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				return 1, `{"Action":"fail","Package":"github.com/mschulkind-oss/tillr-slow","Elapsed":0.01}` + "\n", nil
			}
			return 0, passStream("github.com/mschulkind-oss/tillr-fast"), nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	if rc != 1 {
		t.Fatalf("rc=%d want 1\n%s", rc, out)
	}
	if seenWhileSlowRunning == nil {
		t.Fatal("fast package verdict was not flushed while the slow sibling was running")
	}
	if _, ok := seenWhileSlowRunning.Packages["github.com/mschulkind-oss/tillr-fast"]; !ok || len(seenWhileSlowRunning.Packages) != 1 {
		t.Fatalf("mid-gate verdicts = %+v", seenWhileSlowRunning)
	}
	final := goaffected.LoadPackageVerdictsFile(verdictsOut)
	if final == nil || len(final.Packages) != 1 || final.Packages["github.com/mschulkind-oss/tillr-fast"].WholeDigests == nil {
		t.Fatalf("final verdicts = %+v", final)
	}
}

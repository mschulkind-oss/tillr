package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func evidenceFailCheck(marker string) PlanCheck {
	check := memoryCheck(marker)
	check.Command[2] += `; printf -- '--- FAIL: TestThing/sub (0.00s)\n    thing_test.go:12: want 1, got 2\nFAIL\texample.com/pkg\t0.1s\n'; exit 1`
	return check
}

func TestEvidenceFormat3EntriesOnFailureAndPass(t *testing.T) {
	root, tree := memoryRepo(t)
	marker := filepath.Join(t.TempDir(), "marker")
	got, err := memoryRun(t, root, tree, evidenceFailCheck(marker))
	if err == nil || got.Result != ResultFail {
		t.Fatalf("fail: %+v %v", got, err)
	}
	store := memoryStore(t, root)
	_, fail, err := store.read(got.Fingerprint)
	if err != nil || fail == nil {
		t.Fatalf("fail record: %+v %v", fail, err)
	}
	if fail.Format != 3 || fail.Fingerprint != got.Fingerprint || len(fail.Cases) != 1 {
		t.Fatalf("format 3 fail record: %+v", fail)
	}
	want := failingCase{Name: "TestThing/sub", Where: "thing_test.go:12", Assertion: "want 1, got 2",
		Reproduce: "go test example.com/pkg -run '^TestThing$/^sub$'"}
	if fail.Cases[0] != want {
		t.Fatalf("case: %+v", fail.Cases[0])
	}
	if !strings.Contains(fail.Excerpt, "want 1, got 2") || len(fail.Excerpt) > maxEvidenceExcerpt {
		t.Fatalf("excerpt: %q", fail.Excerpt)
	}
	body, err := os.ReadFile(fail.LogCopy)
	if err != nil || !strings.HasPrefix(fail.LogCopy, store.logDir()+string(filepath.Separator)+got.Fingerprint+"-") {
		t.Fatalf("log copy %q: %v", fail.LogCopy, err)
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != fail.LogSHA256 {
		t.Fatalf("log_sha256 %s does not match the copied log", fail.LogSHA256)
	}
	if _, err := os.Stat(filepath.Join(store.keyDir(), got.Fingerprint+".fail.json")); err != nil {
		t.Fatal(err)
	}
	commit := memoryGit(t, root, "rev-parse", "HEAD")
	raw, err := os.ReadFile(filepath.Join(store.commitDir(), commit+".json"))
	if err != nil {
		t.Fatalf("by-commit manifest: %v", err)
	}
	var manifest commitManifest
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Format != 3 ||
		manifest.Checks["tree-check"].Fingerprint != got.Fingerprint || manifest.Checks["tree-check"].Result != ResultFail {
		t.Fatalf("manifest: %s %v", raw, err)
	}
}

func TestEvidenceWorkerRunPublishesNothing(t *testing.T) {
	t.Setenv("TILLR_RUN_ID", "run-test-1")
	root, tree := memoryRepo(t)
	marker := filepath.Join(t.TempDir(), "marker")
	got, err := memoryRun(t, root, tree, memoryCheck(marker))
	if err != nil || got.Result != ResultPass || got.Memory != "not remembered" {
		t.Fatalf("worker run: %+v %v", got, err)
	}
	store := memoryStore(t, root)
	if _, err := os.Stat(store.evidenceRoot()); !os.IsNotExist(err) {
		t.Fatalf("registry written inside a worker run: %v", err)
	}
	if code := forgetFace([]string{"--fingerprint", "abc", "--worktree", root}); code == 0 {
		t.Fatal("forget accepted inside a worker run")
	}
}

func TestEvidenceForgetForcesRerunWithoutContradiction(t *testing.T) {
	root, tree := memoryRepo(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	switchFile := filepath.Join(dir, "pass")
	check := memoryCheck(marker)
	check.Command[2] += "; test -f '" + switchFile + "'"
	failed, _ := memoryRun(t, root, tree, check)
	if failed.Result != ResultFail {
		t.Fatalf("setup: %+v", failed)
	}
	memoryWrite(t, switchFile, "pass")
	flaky, err := memoryRun(t, root, tree, check)
	if err != nil || flaky.Memory != "flaky" {
		t.Fatalf("pass beside fail: %+v %v", flaky, err)
	}
	if code := forgetFace([]string{"--fingerprint", failed.Fingerprint, "--worktree", root}); code != 0 {
		t.Fatalf("forget exit %d", code)
	}
	store := memoryStore(t, root)
	pass, fail, err := store.read(failed.Fingerprint)
	if err != nil || pass != nil || fail != nil {
		t.Fatalf("records survived a tombstone: %+v %+v %v", pass, fail, err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, "disabled")); !os.IsNotExist(err) {
		t.Fatalf("forget created disabled directory: %v", err)
	}
	again, err := memoryRun(t, root, tree, check)
	if err != nil || again.Memory != "passed" || again.FailTime != "" {
		t.Fatalf("re-execution after forget: %+v %v", again, err)
	}
	raw, _ := os.ReadFile(marker)
	if strings.Count(string(raw), "ran") != 3 {
		t.Fatalf("executions: %q", raw)
	}
}

func TestEvidenceForgetUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"--fingerprint", "../x"}, {"--fingerprint", "a", "extra"}} {
		if code := forgetFace(args); code == 0 {
			t.Fatalf("forget %v accepted", args)
		}
	}
	if code := forgetFace([]string{"--help"}); code != 0 {
		t.Fatalf("--help exit %d", code)
	}
}

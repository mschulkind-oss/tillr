package packsync

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/packdocs"
	"github.com/mschulkind-oss/tillr/packmirror"
)

func TestCaseBuildOutputs(t *testing.T) {
	var out bytes.Buffer
	if err := CaseBuildOutputs(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok   a Python bytecode cache is a build output") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCaseCopyBuildOutputs(t *testing.T) {
	var out bytes.Buffer
	if err := CaseCopyBuildOutputs(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok   a bytecode cache on the pack side is ignored") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCaseDocsTransform(t *testing.T) {
	var out bytes.Buffer
	if err := CaseDocsTransform(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok   the documentation transform re-resolves links") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCaseDocsDeclaration(t *testing.T) {
	root := findRepoRoot()
	var out bytes.Buffer
	if err := CaseDocsDeclaration(root, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok   the index declares exactly its `shipped` rows") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCaseDocsStaleRule(t *testing.T) {
	var out bytes.Buffer
	if err := CaseDocsStaleRule(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok   a delivered source changed or deleted at HEAD reads as stale") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCaseLaunchers(t *testing.T) {
	root := findRepoRoot()
	var out bytes.Buffer
	if err := CaseLaunchers(root, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ok   the launchers are one body") {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCaseProgramDeclarations(t *testing.T) {
	root := findRepoRoot()
	var out bytes.Buffer
	if err := CaseProgramDeclarations(root, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `ok   the pack declares all 14 programs`) {
		t.Fatalf("unexpected output: %s", out.String())
	}
}

func TestCheckProgramDeclarationsRefusesDrift(t *testing.T) {
	expected := map[string]string{"tillr-drain": "tillr-drain", "tillr-view": "tillr-view", "statemap": "statemap"}
	const good = `{"contributes": [
  // a comment line is ignored
  {"kind": "program", "bin": "tillr-drain", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-drain build -trimpath -ldflags='-s -w' -o ../.bin/tillr-drain .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-drain/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-drain"},
  {"kind": "program", "bin": "tillr-view", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-view build -trimpath -ldflags=\"-s -w -X main.buildRevision=${YOLO_PACK_COMMIT:-$(cut -c8-15 tillr/buildstamp/support-revision)}\" -tags observatory -o ../.bin/tillr-view .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-view/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-view"},
  {"kind": "program", "bin": "statemap", "via": "pack", "from": "files/local/share/tillr/statemap", "build": "GOCACHE=\"$PWD/.gocache\" go build -trimpath -ldflags='-s -w' -o .bin/statemap ./cmd/statemap", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/statemap"}
]}`
	if err := CheckProgramDeclarations([]byte(good), expected); err != nil {
		t.Fatalf("well-formed declarations refused: %v", err)
	}
	cases := map[string]string{
		"missing -trimpath":                  strings.Replace(good, " -trimpath", "", 1),
		"missing -ldflags='-s -w'":           strings.Replace(good, " -ldflags='-s -w'", "", 1),
		"missing GOCACHE":                    strings.Replace(good, `GOCACHE=\"$PWD/.gocache\" `, "", 1),
		"missing build_caches":               strings.Replace(good, `"build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-drain/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], `, "", 1),
		"statemap build_caches wrong sum":    strings.Replace(good, `checksum \"go.sum\"`, `checksum \"statemap/go.sum\"`, 1),
		"tillr-view without build revision":  strings.Replace(good, `-ldflags=\"-s -w -X main.buildRevision=${YOLO_PACK_COMMIT:-$(cut -c8-15 tillr/buildstamp/support-revision)}\"`, `-ldflags='-s -w'`, 1),
		"tillr-view without observatory tag": strings.Replace(good, "-tags observatory ", "", 1),
		"launcher source still declared":     strings.Replace(good, `"from": "files/local/share/tillr", "build"`, `"from": "programs/tillr-drain", "build"`, 1),
		"statemap broad from":                strings.Replace(good, `"from": "files/local/share/tillr/statemap"`, `"from": "files/local/share/tillr"`, 1),
		"run names the directory":            strings.Replace(good, `"run": ".bin/tillr-drain"`, `"run": "tillr-drain"`, 1),
		"program missing":                    strings.Replace(good, `{"kind": "program", "bin": "tillr-view"`, `{"kind": "files", "bin": "tillr-view"`, 1),
		"broad files entry stages go source": `{"contributes": [` + "\n" +
			`  {"kind": "files", "from": "files/local/share/tillr", "into": ".local/share/tillr"},` + "\n" +
			`  {"kind": "program", "bin": "tillr-drain", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-drain build -trimpath -ldflags='-s -w' -o ../.bin/tillr-drain .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-drain/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-drain"},` + "\n" +
			`  {"kind": "program", "bin": "tillr-view", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-view build -trimpath -ldflags=\"-s -w -X main.buildRevision=${YOLO_PACK_COMMIT:-$(cut -c8-15 tillr/buildstamp/support-revision)}\" -tags observatory -o ../.bin/tillr-view .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-view/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-view"},` + "\n" +
			`  {"kind": "program", "bin": "statemap", "via": "pack", "from": "files/local/share/tillr/statemap", "build": "GOCACHE=\"$PWD/.gocache\" go build -trimpath -ldflags='-s -w' -o .bin/statemap ./cmd/statemap", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/statemap"}` + "\n]}",
		"module files entry stages go source": `{"contributes": [` + "\n" +
			`  {"kind": "files", "from": "files/local/share/tillr/tillr-drain", "into": ".local/share/tillr/tillr-drain"},` + "\n" +
			`  {"kind": "program", "bin": "tillr-drain", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-drain build -trimpath -ldflags='-s -w' -o ../.bin/tillr-drain .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-drain/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-drain"},` + "\n" +
			`  {"kind": "program", "bin": "tillr-view", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-view build -trimpath -ldflags=\"-s -w -X main.buildRevision=${YOLO_PACK_COMMIT:-$(cut -c8-15 tillr/buildstamp/support-revision)}\" -tags observatory -o ../.bin/tillr-view .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-view/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-view"},` + "\n" +
			`  {"kind": "program", "bin": "statemap", "via": "pack", "from": "files/local/share/tillr/statemap", "build": "GOCACHE=\"$PWD/.gocache\" go build -trimpath -ldflags='-s -w' -o .bin/statemap ./cmd/statemap", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/statemap"}` + "\n]}",
	}
	for name, manifest := range cases {
		if err := CheckProgramDeclarations([]byte(manifest), expected); err == nil {
			t.Errorf("%s: drifted manifest accepted", name)
		}
	}

	goodWithNarrowFiles := `{"contributes": [
  {"kind": "files", "from": "files/local/share/tillr/docs", "into": ".local/share/tillr/docs"},
  {"kind": "files", "from": "files/local/share/tillr/workflows", "into": ".local/share/tillr/workflows"},
  {"kind": "files", "from": "files/local/share/tillr/tillr/examples", "into": ".local/share/tillr/tillr/examples"},
  {"kind": "files", "from": "files/local/share/tillr/tillr-drain/README.md", "into": ".local/share/tillr/tillr-drain/README.md"},
  {"kind": "files", "from": "files/extensions/tillr-status.ts", "into": ".pi/agent/extensions/tillr-status.ts"},
  {"kind": "program", "bin": "tillr-drain", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-drain build -trimpath -ldflags='-s -w' -o ../.bin/tillr-drain .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-drain/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-drain"},
  {"kind": "program", "bin": "tillr-view", "via": "pack", "from": "files/local/share/tillr", "build": "GOCACHE=\"$PWD/.gocache\" go -C tillr-view build -trimpath -ldflags=\"-s -w -X main.buildRevision=${YOLO_PACK_COMMIT:-$(cut -c8-15 tillr/buildstamp/support-revision)}\" -tags observatory -o ../.bin/tillr-view .", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"tillr-view/go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/tillr-view"},
  {"kind": "program", "bin": "statemap", "via": "pack", "from": "files/local/share/tillr/statemap", "build": "GOCACHE=\"$PWD/.gocache\" go build -trimpath -ldflags='-s -w' -o .bin/statemap ./cmd/statemap", "build_caches": [{"key": "v1-{{ .Platform }}-{{ checksum \"go.sum\" }}", "restore_keys": ["v1-{{ .Platform }}-"], "paths": [".gocache"]}], "run": ".bin/statemap"}
]}`
	if err := CheckProgramDeclarations([]byte(goodWithNarrowFiles), expected); err != nil {
		t.Fatalf("narrow files declarations refused: %v", err)
	}
}

func TestCaseTreeBytesModesAndCandidate(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")

	for _, mod := range Modules {
		modDir := filepath.Join(repo, "tools", mod)
		if err := os.MkdirAll(modDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modDir, "README.md"), []byte("[doc](../../docs/a.md)\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modDir, "bin.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGit("add", ".")

	var syncOut, syncErr bytes.Buffer
	if code := packmirror.Main([]string{"--sync", repo}, &syncOut, &syncErr); code != 0 {
		t.Fatalf("packmirror.Main exit = %d: %s", code, syncErr.String())
	}

	var out bytes.Buffer
	if err := CaseTreeMatchesSource(repo, false, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseBytes(repo, false, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseModes(repo, false, &out); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := CaseTreeMatchesSource(repo, true, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseBytes(repo, true, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseModes(repo, true, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseLoopAdapter(repo, true, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseDocsDelivered(repo, true, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "n/a  ") != 5 {
		t.Fatalf("expected 5 n/a lines in candidate mode, got:\n%s", out.String())
	}
}

func TestCaseLoopAdapterAndDocsDeliveredAndFresh(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")

	loopDir := filepath.Join(repo, "tools", "tillr-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "go.mod"), []byte("module example.com/tillr-loop\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "docs", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	indexContent := "# Status\n\n| Doc | Pack |\n| :--- | :--- |\n| [A](../design/a.md) | shipped |\n"
	if err := os.WriteFile(filepath.Join(repo, packdocs.Index), []byte(indexContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "design", "a.md"), []byte("# A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	var buf, errBuf bytes.Buffer
	if code := packmirror.Sync(repo, []string{packmirror.LoopModule}, &buf, &errBuf); code != 0 {
		t.Fatalf("packmirror.Sync = %d: %s", code, errBuf.String())
	}
	if code := packdocs.Sync(repo, "HEAD", &buf, &errBuf); code != 0 {
		t.Fatalf("packdocs.Sync = %d: %s", code, errBuf.String())
	}

	var out bytes.Buffer
	if err := CaseLoopAdapter(repo, false, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseDocsDelivered(repo, false, &out); err != nil {
		t.Fatal(err)
	}
	if err := CaseDocsFresh(repo, &out); err != nil {
		t.Fatal(err)
	}

	// Modify a.md at HEAD and verify CaseDocsFresh fails.
	if err := os.WriteFile(filepath.Join(repo, "docs", "design", "a.md"), []byte("# A\n\nupdated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "docs/design/a.md")
	runGit("commit", "-m", "update a")
	if err := CaseDocsFresh(repo, &out); err == nil || !strings.Contains(err.Error(), "changed at HEAD since the snapshot") {
		t.Fatalf("expected CaseDocsFresh to fail on stale snapshot, got %v", err)
	}
}

// pack-sync and pack-docs share tools/tillr-loop/README.md: pack-docs owns the delivered copy
// and its snapshot, and pack-sync must leave that copy alone so running it never invalidates
// the snapshot.
func TestPackSyncLeavesDocsOwnedLoopReadme(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")

	loopDir := filepath.Join(repo, "tools", "tillr-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "go.mod"), []byte("module example.com/tillr-loop\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loopReadme := "# tillr-loop\n\nSee [the design](../../docs/design/a.md).\n"
	if err := os.WriteFile(filepath.Join(loopDir, "README.md"), []byte(loopReadme), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "docs", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	indexContent := "# Status\n\n| Doc | Pack |\n| :--- | :--- |\n| [A](../design/a.md) | shipped |\n| [Loop](../../tools/tillr-loop/README.md) | shipped |\n"
	if err := os.WriteFile(filepath.Join(repo, packdocs.Index), []byte(indexContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "design", "a.md"), []byte("# A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	var buf, errBuf bytes.Buffer
	if code := packdocs.Sync(repo, "HEAD", &buf, &errBuf); code != 0 {
		t.Fatalf("packdocs.Sync = %d: %s", code, errBuf.String())
	}
	delivered := filepath.Join(repo, filepath.FromSlash(packdocs.DeliveredPrefix), "tillr-loop", "README.md")
	docsCopy, err := os.ReadFile(delivered)
	if err != nil {
		t.Fatal(err)
	}

	if code := packmirror.Sync(repo, []string{packmirror.LoopModule}, &buf, &errBuf); code != 0 {
		t.Fatalf("packmirror.Sync = %d: %s", code, errBuf.String())
	}
	afterSync, err := os.ReadFile(delivered)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterSync, docsCopy) {
		t.Fatalf("pack-sync rewrote the pack-docs copy of tillr-loop/README.md:\n%s", afterSync)
	}

	var out bytes.Buffer
	if err := CaseDocsDelivered(repo, false, &out); err != nil {
		t.Fatalf("pack-sync left the delivered tillr-loop README stale against the snapshot: %v", err)
	}
	if err := CaseLoopAdapter(repo, false, &out); err != nil {
		t.Fatal(err)
	}
}

func TestCaseWorkflows(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	wfDir := filepath.Join(repo, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "planned-build@v1.json"), []byte(`{"name":"planned-build","version":1}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")

	var out, errBuf bytes.Buffer
	if err := CaseWorkflows(repo, true, &out); err != nil {
		t.Fatalf("candidate mode failed: %v", err)
	}
	if err := CaseWorkflows(repo, false, &out); err == nil || !strings.Contains(err.Error(), "missing=[planned-build@v1.json]") {
		t.Fatalf("expected missing workflow error, got %v", err)
	}
	if code := packmirror.Sync(repo, []string{packmirror.WorkflowsMount}, &out, &errBuf); code != 0 {
		t.Fatalf("packmirror.Sync = %d: %s", code, errBuf.String())
	}
	out.Reset()
	if err := CaseWorkflows(repo, false, &out); err != nil {
		t.Fatalf("CaseWorkflows after sync failed: %v", err)
	}
}

func TestLaunchersHashTomlAndJSON(t *testing.T) {
	root := findRepoRoot()
	matches, err := filepath.Glob(filepath.Join(root, "yolo-packs", "tillr", "programs", "*", "run"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) == 0 {
		t.Fatal("expected launcher scripts under yolo-packs/tillr/programs/*/run")
	}
	const want = "*.go | *.toml | *.json | go.mod | go.sum | support-revision)"
	for _, path := range matches {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if !strings.Contains(text, want) {
			t.Fatalf("%s: expected *.toml, *.json, and support-revision in launcher input patterns", path)
		}
		if strings.Count(text, want) != 2 {
			t.Fatalf("%s: expected both newer() and sources() to include *.toml, *.json, and support-revision", path)
		}
	}
}

func TestCaseSupportRevision(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	if err := os.MkdirAll(filepath.Join(repo, "tools", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr", "README.md"), []byte("tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "config", "tillr", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "config", "tillr", "workflows", "x@v1.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")

	var out, errBuf bytes.Buffer
	if err := CaseSupportRevision(repo, true, &out); err != nil {
		t.Fatalf("candidate mode failed: %v", err)
	}
	if err := CaseSupportRevision(repo, false, &out); err == nil {
		t.Fatal("expected error when support-revision is missing")
	}
	if code := packmirror.Sync(repo, []string{"tillr"}, &out, &errBuf); code != 0 {
		t.Fatalf("packmirror.Sync = %d: %s", code, errBuf.String())
	}
	out.Reset()
	if err := CaseSupportRevision(repo, false, &out); err != nil {
		t.Fatalf("CaseSupportRevision after sync failed: %v", err)
	}
}

func TestCaseWebDist(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")

	webDir := filepath.Join(repo, "tools", "tillr-view", "web")
	for rel, content := range map[string]string{
		"package.json":      `{"name":"test"}` + "\n",
		"package-lock.json": `{}` + "\n",
		"index.html":        "<!doctype html>\n",
		"tsconfig.json":     "{}\n",
		"vite.config.ts":    "export default {}\n",
		"src/App.tsx":       "export const App = () => null;\n",
	} {
		p := filepath.Join(webDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit("add", ".")

	var out bytes.Buffer
	if err := CaseWebDist(repo, true, &out); err != nil {
		t.Fatalf("candidate mode failed: %v", err)
	}
	if err := CaseWebDist(repo, false, &out); err == nil {
		t.Fatal("expected error when shipped web/dist is missing")
	}

	digest, err := packmirror.ComputeWebSourceDigest(repo)
	if err != nil {
		t.Fatal(err)
	}
	copyWeb := filepath.Join(copyDir(repo), "tillr-view", "web")
	if err := os.MkdirAll(filepath.Join(copyWeb, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyWeb, "dist", "index.html"), []byte("<!doctype html>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyWeb, "dist-source-digest"), []byte(digest+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := CaseWebDist(repo, false, &out); err != nil {
		t.Fatalf("CaseWebDist with matching dist failed: %v", err)
	}

	// Changing a web source makes the shipped front end older than its sources, so the gate fails.
	if err := os.WriteFile(filepath.Join(webDir, "src", "App.tsx"), []byte("export const App = () => 'newer';\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CaseWebDist(repo, false, &out); err == nil || !strings.Contains(err.Error(), "older than its sources") {
		t.Fatalf("expected stale web/dist error, got %v", err)
	}
}

func TestShippedPackWorkflowsAreRepoAgnostic(t *testing.T) {
	root := findRepoRoot()
	wfDir := filepath.Join(root, "yolo-packs", "tillr", "files", "local", "share", "tillr", "workflows")
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		t.Fatalf("read %s: %v", wfDir, err)
	}
	if len(entries) == 0 {
		t.Fatalf("no workflows found in %s", wfDir)
	}
	forbidden := []string{
		"just fast-checks",
		"tools/tillr",
		"TestArchitecture",
		"TestClassificationScanGoSites",
		"TestEdgesFileHonestAndEnvRead",
		"TestNameOnlyInOneConstantAndOnlyLifecycleConsumers",
		"TestEveryStoreProgramFlushesTheSQLiteTraceOnExit",
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		p := filepath.Join(wfDir, entry.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		text := string(raw)
		for _, bad := range forbidden {
			if strings.Contains(text, bad) {
				t.Errorf("shipped workflow %s hardcodes tillr-repo-only reference %q", entry.Name(), bad)
			}
		}
	}
}

// A run lists each module once; a direct call never reuses a listing, since a test may
// change the tree between calls.
func TestCommittableCacheIsOnlyForARun(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	write := func(name string) {
		p := filepath.Join(root, "tools", "m", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt")
	first, err := committable(root, "m")
	if err != nil || len(first) != 1 {
		t.Fatalf("first = %v, %v", first, err)
	}
	write("b.txt")
	second, _ := committable(root, "m")
	if len(second) != 2 {
		t.Fatalf("a direct call reused a listing: %v", second)
	}

	committableMu.Lock()
	committableCache = make(map[string]map[string]string)
	committableMu.Unlock()
	defer func() {
		committableMu.Lock()
		committableCache = nil
		committableMu.Unlock()
	}()
	warm, _ := committable(root, "m")
	write("c.txt")
	again, _ := committable(root, "m")
	if len(warm) != 2 || len(again) != 2 {
		t.Fatalf("a run should list once: warm=%v again=%v", warm, again)
	}
}

func TestCaseStatemap(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")

	srcDir := filepath.Join(repo, "tools", "statemap")
	if err := os.MkdirAll(filepath.Join(srcDir, "cmd", "statemap"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module example.com/statemap\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "cmd", "statemap", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "yolo-packs", "statemap", "programs", "statemap"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "statemap", "pack.json"), []byte(`{"name":"statemap"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "statemap", "programs", "statemap", "run"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	skillSrc := filepath.Join(repo, filepath.FromSlash(packmirror.StatemapSkillSrc))
	if err := os.MkdirAll(filepath.Dir(skillSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillSrc, []byte("# statemap skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "yolo-packs", "tillr", "programs", "statemap"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "yolo-packs", "tillr", "programs", "statemap", "run"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")

	var syncOut, syncErr bytes.Buffer
	if code := packmirror.Main([]string{"--sync", repo, packmirror.StatemapModule}, &syncOut, &syncErr); code != 0 {
		t.Fatalf("packmirror.Main exit = %d: %s", code, syncErr.String())
	}

	var out bytes.Buffer
	if err := CaseStatemap(repo, false, &out); err != nil {
		t.Fatalf("CaseStatemap failed: %v", err)
	}
	if !strings.Contains(out.String(), "ok   both the statemap pack and the tillr pack deliver 2 file(s)") {
		t.Fatalf("unexpected output: %s", out.String())
	}

	out.Reset()
	if err := CaseStatemap(repo, true, &out); err != nil {
		t.Fatalf("CaseStatemap candidate failed: %v", err)
	}
	if !strings.Contains(out.String(), "n/a  the statemap pack's tree") {
		t.Fatalf("unexpected candidate output: %s", out.String())
	}

	// Drift in mirrored file in statemap pack must fail.
	mirrorMain := filepath.Join(repo, filepath.FromSlash(packmirror.StatemapMirrorRoot), "cmd", "statemap", "main.go")
	if err := os.WriteFile(mirrorMain, []byte("package main\n// drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CaseStatemap(repo, false, &out); err == nil {
		t.Fatalf("expected CaseStatemap to fail on drifted statemap pack file")
	}

	// Re-sync restores clean state.
	syncOut.Reset()
	syncErr.Reset()
	if code := packmirror.Main([]string{"--sync", repo, packmirror.StatemapModule}, &syncOut, &syncErr); code != 0 {
		t.Fatalf("re-sync failed: %d: %s", code, syncErr.String())
	}
	if err := CaseStatemap(repo, false, &out); err != nil {
		t.Fatalf("CaseStatemap after re-sync failed: %v", err)
	}

	// Drift in mirrored file in tillr pack must fail.
	tillrMirrorMain := filepath.Join(repo, filepath.FromSlash(packmirror.MirrorRoot), packmirror.StatemapModule, "cmd", "statemap", "main.go")
	if err := os.WriteFile(tillrMirrorMain, []byte("package main\n// drifted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CaseStatemap(repo, false, &out); err == nil {
		t.Fatalf("expected CaseStatemap to fail on drifted tillr pack statemap file")
	}

	// Re-sync, then drift in synced skill must fail.
	if code := packmirror.Main([]string{"--sync", repo, packmirror.StatemapModule}, &syncOut, &syncErr); code != 0 {
		t.Fatalf("re-sync failed: %d: %s", code, syncErr.String())
	}
	tillrSkill := filepath.Join(repo, filepath.FromSlash(packmirror.TillrStatemapSkillDst))
	if err := os.WriteFile(tillrSkill, []byte("# drifted skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CaseStatemap(repo, false, &out); err == nil {
		t.Fatalf("expected CaseStatemap to fail on drifted tillr statemap skill")
	}

	// Re-sync restores clean state.
	syncOut.Reset()
	syncErr.Reset()
	if code := packmirror.Main([]string{"--sync", repo, packmirror.StatemapModule}, &syncOut, &syncErr); code != 0 {
		t.Fatalf("re-sync failed: %d: %s", code, syncErr.String())
	}
	if err := CaseStatemap(repo, false, &out); err != nil {
		t.Fatalf("CaseStatemap after skill re-sync failed: %v", err)
	}
}

func TestCaseTreeMatchesSourceExcludesTestsAndFlagsStrayTestFiles(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, mod := range Modules {
		writeFile("tools/"+mod+"/go.mod", "module example.com/"+mod+"\n")
		writeFile("tools/"+mod+"/keep.go", "package main\n")
		writeFile("tools/"+mod+"/keep_test.go", "package main\n")
		writeFile("tools/"+mod+"/testdata/case.txt", "fixture\n")
		writeFile("yolo-packs/tillr/files/local/share/tillr/"+mod+"/go.mod", "module example.com/"+mod+"\n")
		writeFile("yolo-packs/tillr/files/local/share/tillr/"+mod+"/keep.go", "package main\n")
	}
	runGit("add", "tools")

	var out bytes.Buffer
	if err := CaseTreeMatchesSource(repo, false, &out); err != nil {
		t.Fatalf("CaseTreeMatchesSource should ignore *_test.go and testdata/ in source: %v", err)
	}

	// Leaving a stray *_test.go in the pack copy must fail as extra drift.
	strayTest := filepath.Join(repo, "yolo-packs", "tillr", "files", "local", "share", "tillr", Modules[0], "stray_test.go")
	if err := os.WriteFile(strayTest, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CaseTreeMatchesSource(repo, false, &out); err == nil {
		t.Fatalf("expected CaseTreeMatchesSource to reject stray *_test.go in pack copy")
	}
	if err := os.Remove(strayTest); err != nil {
		t.Fatal(err)
	}

	// Leaving a stray testdata/ file in the pack copy must fail as extra drift.
	strayFixture := filepath.Join(repo, "yolo-packs", "tillr", "files", "local", "share", "tillr", Modules[0], "testdata", "stray.txt")
	if err := os.MkdirAll(filepath.Dir(strayFixture), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strayFixture, []byte("stray\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CaseTreeMatchesSource(repo, false, &out); err == nil {
		t.Fatalf("expected CaseTreeMatchesSource to reject stray testdata/ file in pack copy")
	}
}

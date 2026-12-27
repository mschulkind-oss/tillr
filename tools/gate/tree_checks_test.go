package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func initTempRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("git", "init", "-q", root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return root
}

func trackFile(t *testing.T, root, name, content string) {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", root, "add", "--", name)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add %s: %v: %s", name, err, out)
	}
}

func TestScratchProseFencesAndFileSpecificExceptions(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	trackFile(t, root, "guide.md", "# Guide\nEvidence `.yolo/durable/report.md`.\n")
	findings, err := scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) == 0 || !strings.Contains(findings[0], "guide.md:2") {
		t.Fatalf("expected guide.md:2 finding, got %v", findings)
	}

	trackFile(t, root, "guide.md", "```sh\ncat .yolo/durable/report.md\n```\n")
	findings, err = scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected no findings inside fence, got %v", findings)
	}

	location := "build into `$YOLO_DURABLE_DIR/bin` and prepend it to PATH.\n"
	trackFile(t, root, "docs/reference/tillr-distribution.md", location)
	findings, err = scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected exception for tillr-distribution.md, got %v", findings)
	}

	trackFile(t, root, "guide.md", location)
	findings, err = scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) == 0 {
		t.Fatalf("expected finding for guide.md, got none")
	}
}

func TestScratchExceptionFollowsDeliveredCopyToItsSource(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	line := "build into `$YOLO_DURABLE_DIR/bin` and prepend it to PATH.\n"
	copyPath := "yolo-packs/tillr/files/local/share/tillr/docs/reference/tillr-distribution.md"
	trackFile(t, root, copyPath, line)
	findings, err := scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected delivered copy exception, got %v", findings)
	}

	other := "yolo-packs/tillr/files/local/share/tillr/docs/design/other.md"
	trackFile(t, root, other, line)
	findings, err = scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) == 0 || !strings.Contains(findings[0], other+":1") {
		t.Fatalf("expected %s:1 finding, got %v", other, findings)
	}
	if err := os.Remove(filepath.Join(root, other)); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "rm", "-q", "--cached", other).CombinedOutput(); err != nil {
		t.Fatalf("git rm: %v: %s", err, out)
	}

	mirror := "yolo-packs/tillr/files/local/share/tillr/tillr-view/README.md"
	trackFile(t, root, mirror, "under `tillr-observatory/<key>/`, where `<key>` names it. $YOLO_DURABLE_DIR\n")
	findings, err = scratchCitations(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected mirror exception, got %v", findings)
	}
	if got := excusedAs(mirror); got != "tools/tillr-view/README.md" {
		t.Fatalf("excusedAs(%q) = %q, want tools/tillr-view/README.md", mirror, got)
	}
}

func TestTrackedMarkdownFromIndexMatchesGit(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	trackFile(t, root, "README.md", "# Root\n")
	trackFile(t, root, "docs/guide.md", "# Guide\n")
	trackFile(t, root, "src/main.go", "package main\n")
	if out, err := exec.Command("git", "-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-q", "-m", "init").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}

	got, ok := trackedMarkdownFromIndex(root)
	if !ok {
		t.Fatal("trackedMarkdownFromIndex(root) returned ok=false")
	}
	want, err := trackedMarkdownViaGit(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("trackedMarkdownFromIndex(root) = %v, want %v", got, want)
	}

	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := exec.Command("git", "-C", root, "worktree", "add", "-q", wt).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	wtGot, wtOK := trackedMarkdownFromIndex(wt)
	if !wtOK {
		t.Fatal("trackedMarkdownFromIndex(wt) returned ok=false")
	}
	wtWant, err := trackedMarkdownViaGit(wt)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wtGot, wtWant) {
		t.Fatalf("trackedMarkdownFromIndex(wt) = %v, want %v", wtGot, wtWant)
	}

	repoRoot, _ := loadTestContext(t)
	repoGot, repoOK := trackedMarkdownFromIndex(repoRoot)
	if !repoOK {
		t.Fatal("trackedMarkdownFromIndex(repoRoot) returned ok=false")
	}
	repoWant, err := trackedMarkdownViaGit(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repoGot, repoWant) {
		t.Fatalf("trackedMarkdownFromIndex(repoRoot) mismatch: got %d entries, want %d", len(repoGot), len(repoWant))
	}
}

func TestScratchScriptProseFencesExceptionsAndEdgeCases(t *testing.T) {
	t.Parallel()
	repoRoot, _ := loadTestContext(t)
	script := filepath.Join(repoRoot, "tools", "gate", "scratch.sh")

	runScript := func(dir string, extraEnv ...string) (int, string, string) {
		cmd := exec.Command("sh", script)
		cmd.Dir = dir
		if len(extraEnv) > 0 {
			cmd.Env = extraEnv
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			return 0, stdout.String(), stderr.String()
		}
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run scratch.sh: %v", err)
		}
		return exitErr.ExitCode(), stdout.String(), stderr.String()
	}

	root := initTempRepo(t)
	if code, out, errOut := runScript(root); code != 0 {
		t.Fatalf("empty repo: expected exit 0, got %d (out=%q err=%q)", code, out, errOut)
	}

	trackFile(t, root, "guide.md", "# Guide\nEvidence `.yolo/durable/report.md`.\n")
	if code, out, _ := runScript(root); code != 1 || !strings.Contains(out, "guide.md:2") {
		t.Fatalf("prose citation: expected exit 1 with guide.md:2, got %d (%q)", code, out)
	}

	trackFile(t, root, "guide.md", "```sh\ncat .yolo/durable/report.md\n```\n")
	if code, out, errOut := runScript(root); code != 0 {
		t.Fatalf("fenced citation: expected exit 0, got %d (out=%q err=%q)", code, out, errOut)
	}

	location := "build into `$YOLO_DURABLE_DIR/bin` and prepend it to PATH.\n"
	trackFile(t, root, "docs/reference/tillr-distribution.md", location)
	if code, out, errOut := runScript(root); code != 0 {
		t.Fatalf("distribution exception: expected exit 0, got %d (out=%q err=%q)", code, out, errOut)
	}

	copyPath := "yolo-packs/tillr/files/local/share/tillr/docs/reference/tillr-distribution.md"
	trackFile(t, root, copyPath, location)
	if code, out, errOut := runScript(root); code != 0 {
		t.Fatalf("delivered copy exception: expected exit 0, got %d (out=%q err=%q)", code, out, errOut)
	}

	// Non-ASCII, quoted/backslash, and leading-dash filenames must be scanned, not skipped.
	specialNames := []string{
		"café-\"quote\"-\\slash.md",
		"-leading-dash.md",
	}
	for _, name := range specialNames {
		trackFile(t, root, name, "line1\r\nEvidence `.yolo/durable/special.md`.\r\n")
		if code, out, errOut := runScript(root); code != 1 || !strings.Contains(out, name+":2:") {
			t.Fatalf("special filename %q: expected exit 1 with %s:2:, got %d (out=%q err=%q)", name, name, code, out, errOut)
		}
		trackFile(t, root, name, "# clean\n")
	}

	// Missing tracked file on disk must fail with exit 4 ('could not judge'), not silently pass.
	trackFile(t, root, "missing.md", "# clean\n")
	if err := os.Remove(filepath.Join(root, "missing.md")); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := runScript(root); code != 4 || !strings.Contains(errOut, "could not judge") {
		t.Fatalf("missing tracked file: expected exit 4 with 'could not judge', got %d (out=%q err=%q)", code, out, errOut)
	}

	if code, _, errOut := runScript(root, "PATH=/not-a-tool-directory"); code != 4 || !strings.Contains(errOut, "could not judge") {
		t.Fatalf("missing git: expected exit 4 with 'could not judge', got %d (%q)", code, errOut)
	}
}

func TestDesignCitationsDocumentAndAnchorResolution(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	trackFile(t, root, "docs/design/target.md", "# Target\n## 3. The section\n<a id=\"html\"></a>\n<!-- vantage: question id=Q1 -->\n")
	for _, citation := range []string{"target.md", "target.md#3-the-section", "target.md#html", "target.md#q1"} {
		trackFile(t, root, "docs/design/citing.md", "---\ndepends-on: "+citation+"\nsupersedes: a framing\n---\n")
		findings, err := designCitationFindings(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) != 0 {
			t.Fatalf("citation %q: unexpected findings %v", citation, findings)
		}
	}
	for _, tc := range []struct {
		citation string
		needle   string
	}{
		{"target.md#gone", "no such section"},
		{"gone.md", "names no tracked document"},
	} {
		trackFile(t, root, "docs/design/citing.md", "---\ndepends-on:\n - "+tc.citation+"\n---\n")
		findings, err := designCitationFindings(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) == 0 || !strings.Contains(findings[0], tc.needle) {
			t.Fatalf("citation %q: expected %q, got %v", tc.citation, tc.needle, findings)
		}
	}
	trackFile(t, root, "docs/design/citing.md", "---\ndepends-on: [target.md#html, 'target.md#q1']\n---\n")
	findings, err := designCitationFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("inline list: unexpected findings %v", findings)
	}
}

func TestDesignCitationsSkipDeliveredPackDocsSnapshot(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	snapshotCopy := "yolo-packs/tillr/files/local/share/tillr/docs/design/shipped.md"
	trackFile(t, root, snapshotCopy, "---\ndepends-on:\n  - graduated-design.md\n---\n# Copy\n")
	findings, err := designCitationFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("expected snapshot copy skipped, got %v", findings)
	}

	trackFile(t, root, "docs/design/live.md", "---\ndepends-on:\n  - graduated-design.md\n---\n")
	findings, err = designCitationFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], "docs/design/live.md:3") || !strings.Contains(findings[0], "names no tracked document") {
		t.Fatalf("expected 1 finding for live.md:3, got %v", findings)
	}
}

func TestDesignCitationsReportsUnreadableMarkdownFile(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent/target.md", filepath.Join(root, "docs", "broken.md")); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "add", "docs/broken.md").CombinedOutput(); err != nil {
		t.Fatalf("git add docs/broken.md: %v: %s", err, out)
	}
	findings, err := designCitationFindings(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], "docs/broken.md") || !strings.Contains(findings[0], "cannot read tracked Markdown file") {
		t.Fatalf("expected 1 unreadable finding for docs/broken.md, got %v", findings)
	}
}

func TestTrackedTillrRefusesTrackedPathUnderDotTillr(t *testing.T) {
	t.Parallel()
	root := initTempRepo(t)
	findings, err := trackedTillrPaths(root)
	if err != nil {
		t.Fatalf("clean repo: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("clean repo findings = %v, want none", findings)
	}
	exempt := filepath.Join(".tillr", "lanes", "lane-4", "durable", "run-item-request-aab6839c65-a1-n2", "tmp", "go-shards-1n3lyhlr", "package-3-shard-1", "TestLandingCallDeliversRefusalsA-4118807249", "001", "lanes", "item-a", "worktree", ".forks", "outside.txt")
	trackFile(t, root, exempt, "pre-existing\n")
	findings, err = trackedTillrPaths(root)
	if err != nil {
		t.Fatalf("exempted repo: %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("exempted path findings = %v, want none", findings)
	}
	stray := filepath.Join(".tillr", "lanes", "lane-4", "outside.txt")
	trackFile(t, root, stray, "stray\n")
	findings, err = trackedTillrPaths(root)
	if err != nil {
		t.Fatalf("dirty repo: %v", err)
	}
	if len(findings) != 1 || !strings.Contains(findings[0], stray) {
		t.Fatalf("findings = %v, want one naming %s", findings, stray)
	}
}

func TestTreeMissingGitIsCouldNotJudge(t *testing.T) {
	t.Parallel()
	bin := buildRepoGateForTest(t)
	root := initTempRepo(t)
	for _, name := range []string{"scratch", "tracked-tillr", "design-citations"} {
		cmd := exec.Command(bin, name)
		cmd.Dir = root
		cmd.Env = []string{"PATH=/not-a-tool-directory"}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err == nil {
			t.Fatalf("%s: expected exit 4, got 0", name)
		}
		exitErr, ok := err.(*exec.ExitError)
		if !ok || exitErr.ExitCode() != 4 {
			t.Fatalf("%s: expected exit 4, got %v (stderr: %s)", name, err, stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not judge") {
			t.Fatalf("%s: expected 'could not judge' in stderr, got %q", name, stderr.String())
		}
	}
}

func TestTreeTenFastChecksFitAndExtraDeclarationFails(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		t.Fatal(err)
	}
	fastCount := 0
	total := 0
	tmpDir := t.TempDir()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var decl struct {
			ID       string `json:"id"`
			Tier     string `json:"tier"`
			BudgetMS int    `json:"budget_ms"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil {
			t.Fatal(err)
		}
		if decl.Tier == "fast" {
			total += decl.BudgetMS
			if decl.ID != "gate-budget" {
				fastCount++
			}
		}
		if err := os.WriteFile(filepath.Join(tmpDir, decl.ID+".json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if fastCount == 0 {
		t.Fatal("expected at least one fast check besides gate-budget, got none")
	}
	bin := buildRepoGateForTest(t)
	if out, err := exec.Command(bin, "gate-budget", checksDir).CombinedOutput(); err != nil {
		t.Fatalf("gate-budget failed: %v: %s", err, out)
	}
	extra, _ := json.Marshal(map[string]any{"tier": "fast", "budget_ms": 9001 - total})
	if err := os.WriteFile(filepath.Join(tmpDir, "extra.json"), extra, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "gate-budget", tmpDir)
	out, err := cmd.CombinedOutput()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 1 || !strings.Contains(string(out), "9001") {
		t.Fatalf("expected exit 1 with 9001, got err=%v out=%s", err, out)
	}
}

func TestTreeEveryGoModuleIsBuiltAndHasDeclaredSuite(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--", "tools").Output()
	if err != nil {
		t.Fatal(err)
	}
	modules := make(map[string]bool)
	for _, p := range strings.Split(string(out), "\x00") {
		if strings.HasSuffix(p, "/go.mod") {
			modules[path.Dir(p)] = true
		}
	}
	// tools/gate/go.mod may be untracked until committed, so check filesystem too.
	if _, err := os.Stat(filepath.Join(root, "tools", "gate", "go.mod")); err == nil {
		modules["tools/gate"] = true
	}
	expected := make(map[string]bool, len(goToolDirs))
	for _, d := range goToolDirs {
		expected[d] = true
	}
	if len(modules) != len(expected) {
		t.Fatalf("modules=%v want=%v", modules, expected)
	}
	for m := range modules {
		if !expected[m] {
			t.Fatalf("module %s missing from goToolDirs", m)
		}
	}

	checksDir := filepath.Join(root, "tools", "gate", "checks")
	buildRaw, err := os.ReadFile(filepath.Join(checksDir, "go-build-tree.json"))
	if err != nil {
		t.Fatal(err)
	}
	var buildDecl struct {
		Tier  string   `json:"tier"`
		Scope string   `json:"scope"`
		Reads []string `json:"reads"`
	}
	if err := json.Unmarshal(buildRaw, &buildDecl); err != nil {
		t.Fatal(err)
	}
	if buildDecl.Tier != "heavy" || buildDecl.Scope != "tree" {
		t.Fatalf("go-build-tree tier=%q scope=%q", buildDecl.Tier, buildDecl.Scope)
	}
	readDirs := make(map[string]bool)
	for _, r := range buildDecl.Reads {
		if strings.HasSuffix(r, "/") {
			readDirs[r] = true
		}
	}
	for m := range modules {
		if !readDirs[m+"/"] {
			t.Fatalf("go-build-tree.json reads missing %s/", m)
		}
		suiteName := "go-test-" + path.Base(m)
		suiteRaw, err := os.ReadFile(filepath.Join(checksDir, suiteName+".json"))
		if err != nil {
			t.Fatalf("missing %s.json: %v", suiteName, err)
		}
		var suite struct {
			ID      string   `json:"id"`
			Scope   string   `json:"scope"`
			Tier    string   `json:"tier"`
			Reads   []string `json:"reads"`
			Command []string `json:"command"`
		}
		if err := json.Unmarshal(suiteRaw, &suite); err != nil {
			t.Fatal(err)
		}
		if suite.ID != suiteName || suite.Scope != "tree" || suite.Tier != "heavy" {
			t.Fatalf("%s: unexpected metadata %+v", suiteName, suite)
		}
		hasRead := false
		for _, r := range suite.Reads {
			if r == m+"/" {
				hasRead = true
				break
			}
		}
		if !hasRead || !strings.Contains(strings.Join(suite.Command, " "), m) {
			t.Fatalf("%s: missing module read or command", suiteName)
		}
	}
}

func missingGoReads(reads []string, root string) map[string][]string {
	covered := func(p string) bool {
		for _, r := range reads {
			if p == r || (strings.HasSuffix(r, "/") && strings.HasPrefix(p, r)) {
				return true
			}
			// A dependency whose go.mod is read by exact path is a narrowed read: the
			// declaration names the dependency's packages itself instead of the whole module.
			if r == p+"go.mod" {
				return true
			}
		}
		return false
	}
	missing := make(map[string][]string)
	for _, r := range reads {
		if !strings.HasSuffix(r, "/") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(r), "go.mod"))
		if err != nil {
			continue
		}
		for _, line := range splitLines(string(raw)) {
			code, _, _ := strings.Cut(line, "//")
			if !strings.Contains(code, "=>") {
				continue
			}
			_, rhs, _ := strings.Cut(code, "=>")
			fields := strings.Fields(rhs)
			if len(fields) == 0 || (!strings.HasPrefix(fields[0], "./") && !strings.HasPrefix(fields[0], "../")) {
				continue
			}
			dep := path.Clean(path.Join(r, fields[0])) + "/"
			if !strings.HasPrefix(dep, "..") && !covered(dep) {
				missing[r] = append(missing[r], dep)
			}
		}
	}
	return missing
}

func TestTreeDeclarationReadingGoModuleReadsInRepoDependencies(t *testing.T) {
	t.Parallel()
	fixture := t.TempDir()
	for _, d := range []string{"tools/app", "tools/lib"} {
		if err := os.MkdirAll(filepath.Join(fixture, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fixture, "tools", "app", "go.mod"), []byte("module x/app\n\nreplace x/lib => ../lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := missingGoReads([]string{"tools/app/"}, fixture)
	if len(m["tools/app/"]) != 1 || m["tools/app/"][0] != "tools/lib/" {
		t.Fatalf("missingGoReads = %v", m)
	}
	if m2 := missingGoReads([]string{"tools/app/", "tools/lib/"}, fixture); len(m2) != 0 {
		t.Fatalf("expected empty, got %v", m2)
	}
	if m3 := missingGoReads([]string{"tools/app/", "tools/lib/pkg/", "tools/lib/go.mod"}, fixture); len(m3) != 0 {
		t.Fatalf("a dependency narrowed to exact paths plus its go.mod is covered, got %v", m3)
	}

	root, _ := loadTestContext(t)
	checksDir := filepath.Join(root, "tools", "gate", "checks")
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var decl struct {
			Reads []string `json:"reads"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil {
			t.Fatal(err)
		}
		if got := missingGoReads(decl.Reads, root); len(got) != 0 {
			t.Fatalf("%s: missing Go dependencies in reads: %v", e.Name(), got)
		}
	}
}

func loadShardRunnerFlags(t *testing.T, root string) map[string]bool {
	t.Helper()
	runner := buildTillrGateForTest(t, root)
	cmd := exec.Command(runner, "shards", "--help")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("tillr-gate shards --help: %v: %s", err, out)
	}
	flags := make(map[string]bool)
	inOptions := false
	for _, line := range splitLines(string(out)) {
		if strings.TrimSpace(line) == "options:" {
			inOptions = true
			continue
		}
		if !inOptions || !strings.HasPrefix(line, "  -") {
			continue
		}
		head := strings.TrimSpace(line)
		if idx := strings.Index(head, "  "); idx >= 0 {
			head = head[:idx]
		}
		for _, part := range strings.Split(head, ",") {
			tok := strings.Fields(strings.TrimSpace(part))
			if len(tok) > 0 && strings.HasPrefix(tok[0], "-") {
				flags[tok[0]] = true
			}
		}
	}
	if len(flags) == 0 {
		t.Fatalf("parsed no flags from tillr-gate shards --help:\n%s", out)
	}
	return flags
}

func checkShardRunnerCommandFlags(command []string, accepted map[string]bool) error {
	var tokens []string
	if len(command) >= 3 && command[0] == "sh" && command[1] == "-c" {
		tokens = strings.Fields(command[2])
	} else {
		tokens = command
	}
	for i := 0; i < len(tokens); i++ {
		tok := strings.Trim(tokens[i], "\"'()")
		isShards := tok == "shards" && i > 0 && (strings.Trim(tokens[i-1], "\"'()") == "." || strings.HasSuffix(strings.Trim(tokens[i-1], "\"'()"), "tillr-gate"))
		if !isShards {
			continue
		}
		for j := i + 1; j < len(tokens); j++ {
			raw := tokens[j]
			if raw == "&&" || raw == "||" || raw == ";" || raw == "|" {
				break
			}
			arg := strings.Trim(raw, "\"'()")
			if strings.HasPrefix(arg, "-") {
				flag := arg
				if eq := strings.IndexByte(flag, '='); eq >= 0 {
					flag = flag[:eq]
				}
				if !accepted[flag] {
					return fmt.Errorf("unrecognized tillr-gate shards flag %q", flag)
				}
			}
			if strings.Contains(raw, ")") {
				break
			}
		}
	}
	return nil
}

func TestTreeGoTestShardsDeclarationsUseAcceptedFlags(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	accepted := loadShardRunnerFlags(t, root)

	if err := checkShardRunnerCommandFlags([]string{
		"sh", "-c", "CGO_ENABLED=0 go run -C tools/tillr-gate . shards tools/gate -k 6 --cache --slot-class proof --timeout 0",
	}, accepted); err != nil {
		t.Fatalf("expected valid shard command to pass, got: %v", err)
	}
	if err := checkShardRunnerCommandFlags([]string{
		"sh", "-c", "CGO_ENABLED=0 go run -C tools/tillr-gate . shards tools/gate -k 6 --cache --no-such-flag x --timeout 0",
	}, accepted); err == nil {
		t.Fatal("expected --no-such-flag to fail validation, got nil")
	}

	checksDir := filepath.Join(root, "tools", "gate", "checks")
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var decl struct {
			Command []string `json:"command"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(decl.Command, " ")
		if strings.Contains(joined, "tillr-gate") && strings.Contains(joined, " shards ") {
			checked++
			if err := checkShardRunnerCommandFlags(decl.Command, accepted); err != nil {
				t.Fatalf("%s: %v", e.Name(), err)
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one check declaration invoking tillr-gate shards")
	}
}

func TestGoTestTillrDrainUsesBoundedShards(t *testing.T) {
	t.Parallel()
	root, _ := loadTestContext(t)
	raw, err := os.ReadFile(filepath.Join(root, "tools", "gate", "checks", "go-test-tillr-drain.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decl struct {
		Command []string `json:"command"`
	}
	if err := json.Unmarshal(raw, &decl); err != nil {
		t.Fatal(err)
	}
	if len(decl.Command) != 3 || decl.Command[0] != "sh" || decl.Command[1] != "-c" {
		t.Fatalf("unexpected command shape: %q", decl.Command)
	}
	fields := strings.Fields(decl.Command[2])
	joined := strings.Join(fields, " ")
	for _, want := range []string{"tillr-gate . shards", " tools/tillr-drain ", " -k 6 ", " --cache "} {
		if !strings.Contains(" "+joined+" ", want) && !strings.Contains(joined, want) {
			t.Fatalf("go-test-tillr-drain command lacks %q: %s", want, joined)
		}
	}
	var shardTimeout float64
	for i, field := range fields {
		if field != "--shard-timeout" || i+1 >= len(fields) {
			continue
		}
		shardTimeout, err = strconv.ParseFloat(fields[i+1], 64)
		if err != nil {
			t.Fatalf("invalid --shard-timeout %q: %v", fields[i+1], err)
		}
		break
	}
	if shardTimeout < 120 || shardTimeout > 180 {
		t.Fatalf("--shard-timeout = %g, want a bounded 120-180 second deadline", shardTimeout)
	}
}

func TestExcusedAsAnswersEveryPathOnItsOwnLine(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = w
	code := cmdExcusedAs([]string{"docs/design/a.md", "yolo-packs/matt/README.md"})
	os.Stdout = saved
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 || string(out) != "docs/design/a.md\nyolo-packs/matt/README.md\n" {
		t.Fatalf("cmdExcusedAs = %d, %q", code, out)
	}
	if cmdExcusedAs(nil) != 2 {
		t.Fatal("no path must be a usage error")
	}
}

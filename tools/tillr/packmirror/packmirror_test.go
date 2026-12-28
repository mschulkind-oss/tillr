package packmirror

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRewrite(t *testing.T) {
	cases := []struct {
		name string
		dir  string
		in   string
		want string
	}{
		{
			name: "escaping link from root",
			dir:  ".",
			in:   "[doc](../../docs/design/x.md)",
			want: "[doc](" + Repository + "docs/design/x.md)",
		},
		{
			name: "escaping link with anchor from subdir",
			dir:  "sub/dir",
			in:   "[doc](../../../docs/a.md#sec-1)",
			want: "[doc](" + Repository + "docs/a.md#sec-1)",
		},
		{
			name: "sibling inside module is untouched",
			dir:  "sub",
			in:   "[sibling](../brief-template.md)",
			want: "[sibling](../brief-template.md)",
		},
		{
			name: "absolute, scheme, and fragment untouched",
			dir:  ".",
			in:   "[web](https://example.com) [abs](/etc/hosts) [frag](#local)",
			want: "[web](https://example.com) [abs](/etc/hosts) [frag](#local)",
		},
		{
			name: "empty anchor omitted",
			dir:  ".",
			in:   "[doc](../docs/x.md#)",
			want: "[doc](" + Repository + "docs/x.md)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Rewrite(tc.in, tc.dir)
			if got != tc.want {
				t.Fatalf("Rewrite(%q, %q) = %q, want %q", tc.in, tc.dir, got, tc.want)
			}
		})
	}
}

func TestRewriteReadmesAndMainLinkMode(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("[x](../../docs/a.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "README.md"), []byte("[y](../README.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := Main([]string{dir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("Main exit = %d, stderr = %s", code, errBuf.String())
	}
	wantOut := "pack-mirror-links: rewrote 1 README(s) under " + dir + "\n"
	if out.String() != wantOut {
		t.Fatalf("stdout = %q, want %q", out.String(), wantOut)
	}
	gotRoot, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotRoot) != "[x]("+Repository+"docs/a.md)\n" {
		t.Fatalf("rewritten root README = %q", string(gotRoot))
	}
	gotSub, err := os.ReadFile(filepath.Join(sub, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotSub) != "[y](../README.md)\n" {
		t.Fatalf("sub README should be unchanged, got %q", string(gotSub))
	}
}

func TestCheckDestinationRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "yolo-packs")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, filepath.FromSlash(MirrorRoot), "tillr")
	err := CheckDestination(root, dest)
	if err == nil || !strings.Contains(err.Error(), "refusing symlinked destination ancestor:") {
		t.Fatalf("expected symlink refusal error, got %v", err)
	}
}

func TestSyncAndExecBitPreservation(t *testing.T) {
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

	modDir := filepath.Join(repo, "tools", "tillr")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "README.md"), []byte("[d](../../docs/a.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	loopDir := filepath.Join(repo, "tools", LoopModule)
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(loopDir, "README.md"), []byte("source readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	destLoop := filepath.Join(repo, filepath.FromSlash(MirrorRoot), LoopModule)
	if err := os.MkdirAll(destLoop, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destLoop, "README.md"), []byte("pack-docs readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "tools/tillr/README.md", "tools/tillr/run.sh", "tools/tillr-loop/main.go", "tools/tillr-loop/README.md")

	var out, errBuf bytes.Buffer
	code := Main([]string{"--sync", repo, "tillr", LoopModule}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("Main(--sync) = %d, stderr = %s", code, errBuf.String())
	}

	destMod := filepath.Join(repo, filepath.FromSlash(MirrorRoot), "tillr")
	info, err := os.Stat(filepath.Join(destMod, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected exec bit preserved on run.sh, mode = %v", info.Mode())
	}
	if !strings.Contains(out.String(), "pack-sync: mirrored tools/tillr -> ") {
		t.Fatalf("unexpected stdout: %s", out.String())
	}
	if !strings.Contains(out.String(), "pack-sync: mirrored tools/tillr-loop -> ") {
		t.Fatalf("unexpected stdout for loop adapter: %s", out.String())
	}
	if got, err := os.ReadFile(filepath.Join(destLoop, "main.go")); err != nil || string(got) != "package main\n" {
		t.Fatalf("mirrored tillr-loop/main.go = %q, err = %v", string(got), err)
	}
	if got, err := os.ReadFile(filepath.Join(destLoop, "README.md")); err != nil || string(got) != "pack-docs readme\n" {
		t.Fatalf("tillr-loop/README.md should be preserved for pack-docs, got %q, err = %v", string(got), err)
	}
}

func TestMainExitCodes(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Main(nil, &out, &errBuf); code != 2 {
		t.Fatalf("Main(nil) = %d, want 2", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Main([]string{"--sync"}, &out, &errBuf); code != 2 {
		t.Fatalf("Main(--sync) = %d, want 2", code)
	}
	out.Reset()
	errBuf.Reset()
	if code := Main([]string{"--sync", t.TempDir(), "bogus"}, &out, &errBuf); code != 2 {
		t.Fatalf("Main(unknown module) = %d, want 2", code)
	}
	if !strings.Contains(errBuf.String(), "pack-sync: unknown module: bogus") {
		t.Fatalf("stderr = %q", errBuf.String())
	}
}

func TestComputeWebSourceDigestAndPreservation(t *testing.T) {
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
		"package.json":       `{"name":"test"}` + "\n",
		"package-lock.json":  `{}` + "\n",
		"index.html":         "<!doctype html>\n",
		"tsconfig.json":      "{}\n",
		"vite.config.ts":     "export default {}\n",
		"src/App.tsx":        "export const App = () => null;\n",
		"tests/app.test.tsx": "test('a', () => {});\n",
		"README.md":          "# Web\n",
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

	d1, err := ComputeWebSourceDigest(repo)
	if err != nil {
		t.Fatal(err)
	}
	// Editing a test file or README must not change the build-input digest.
	if err := os.WriteFile(filepath.Join(webDir, "tests", "app.test.tsx"), []byte("test('b', () => {});\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(webDir, "README.md"), []byte("# Updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d2, err := ComputeWebSourceDigest(repo)
	if err != nil {
		t.Fatal(err)
	}
	if d2 != d1 {
		t.Fatalf("non-build input changed digest: %s != %s", d2, d1)
	}

	// Pre-populate a matching pack copy dist and verify MirrorModule preserves it without npm.
	destWeb := filepath.Join(repo, filepath.FromSlash(MirrorRoot), "tillr-view", "web")
	if err := os.MkdirAll(filepath.Join(destWeb, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destWeb, "dist", "index.html"), []byte("<!doctype html>built"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destWeb, "dist-source-digest"), []byte(d1+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	distIndex := filepath.Join(destWeb, "dist", "index.html")
	distDigest := filepath.Join(destWeb, "dist-source-digest")
	for _, p := range []string{distIndex, distDigest} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	beforeIndex, err := os.Stat(distIndex)
	if err != nil {
		t.Fatal(err)
	}
	beforeDigest, err := os.Stat(distDigest)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := MirrorModule(repo, "tillr-view", &out); err != nil {
		t.Fatalf("MirrorModule with matching web dist failed: %v", err)
	}
	gotHTML, err := os.ReadFile(distIndex)
	if err != nil || string(gotHTML) != "<!doctype html>built" {
		t.Fatalf("preserved index.html = %q, err = %v", string(gotHTML), err)
	}
	afterIndex, err := os.Stat(distIndex)
	if err != nil || !os.SameFile(beforeIndex, afterIndex) || !afterIndex.ModTime().Equal(past) {
		t.Fatalf("expected preserved web/dist/index.html to remain untouched in place")
	}
	afterDigest, err := os.Stat(distDigest)
	if err != nil || !os.SameFile(beforeDigest, afterDigest) || !afterDigest.ModTime().Equal(past) {
		t.Fatalf("expected matching web/dist-source-digest to remain untouched in place")
	}

	// Editing a build input under src/ must change the digest.
	if err := os.WriteFile(filepath.Join(webDir, "src", "App.tsx"), []byte("export const App = () => 'v2';\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3, err := ComputeWebSourceDigest(repo)
	if err != nil {
		t.Fatal(err)
	}
	if d3 == d1 {
		t.Fatalf("changing src/App.tsx did not change digest (%s)", d3)
	}
}

func TestSupportRevisionDeterministicAndExclusions(t *testing.T) {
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

	writeFile("tools/tillr-run/backends/brief-template.md", "# brief\n")
	writeFile("tools/tillr-trace/bash-shim.sh", "#!/bin/sh\n")
	writeFile("tools/tillr-gate/change-gate.py", "# gate\n")
	writeFile("config/tillr/workflows/planned-build@v1.json", "{}\n")
	// Excluded files:
	writeFile("tools/tillr-run/backends/README.md", "ignored\n")
	writeFile("tools/tillr-run/backends/testdata/fixture.txt", "ignored\n")
	writeFile("tools/tillr-run/backends/__pycache__/x.pyc", "ignored\n")
	writeFile("tools/tillr-gate/change-gate.test.py", "ignored\n")
	runGit("add", ".")

	rev1, err := ComputeSupportRevision(repo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rev1, "sha256:") || len(rev1) != len("sha256:")+64 {
		t.Fatalf("unexpected SupportRevision format: %q", rev1)
	}

	// Changing excluded files must not change SupportRevision.
	writeFile("tools/tillr-run/backends/README.md", "changed\n")
	writeFile("tools/tillr-run/backends/testdata/fixture.txt", "changed\n")
	writeFile("tools/tillr-gate/change-gate.test.py", "changed\n")
	rev2, err := ComputeSupportRevision(repo)
	if err != nil {
		t.Fatal(err)
	}
	if rev2 != rev1 {
		t.Fatalf("excluded file edit changed SupportRevision: %q -> %q", rev1, rev2)
	}

	// Changing a support file must change SupportRevision.
	writeFile("tools/tillr-gate/change-gate.py", "# gate v2\n")
	rev3, err := ComputeSupportRevision(repo)
	if err != nil {
		t.Fatal(err)
	}
	if rev3 == rev1 {
		t.Fatalf("support file edit did not change SupportRevision (%q)", rev3)
	}

	// WriteSupportRevision + Sync mirrors support-revision into tillr pack copy.
	writeFile("tools/tillr/README.md", "tillr\n")
	runGit("add", ".")
	var out, errBuf bytes.Buffer
	if code := Main([]string{"--sync", repo, "tillr"}, &out, &errBuf); code != 0 {
		t.Fatalf("Sync failed: %s", errBuf.String())
	}
	gotSrc, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(SupportRevisionRelPath)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(gotSrc)) != rev3 {
		t.Fatalf("wrote %q, want %q", strings.TrimSpace(string(gotSrc)), rev3)
	}
	gotMirror, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(MirrorRoot), filepath.FromSlash(SupportRevisionBuildstampRelPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotSrc, gotMirror) {
		t.Fatalf("mirror %q != source %q", string(gotMirror), string(gotSrc))
	}
}

func TestSupportRevisionIncludesRunShims(t *testing.T) {
	for rel, want := range map[string]string{
		"tools/tillr-run/shims/lane-bash-env.sh": "tillr-run/shims/lane-bash-env.sh",
		"tools/tillr-run/shims/lib/shim-lib.sh":  "tillr-run/shims/lib/shim-lib.sh",
		"tools/tillr-run/shims/bin/kill":         "tillr-run/shims/bin/kill",
	} {
		got, ok := SupportFileLogicalPath(rel)
		if !ok || got != want {
			t.Errorf("SupportFileLogicalPath(%q) = %q, %v; want %q", rel, got, ok, want)
		}
	}
	for _, rel := range []string{
		"tools/tillr-run/shims/embed.go",
		"tools/tillr-run/shims/shims_test.go",
		"tools/tillr-run/shims/README.md",
		"tools/tillr-run/shims/testdata/x.sh",
	} {
		if got, ok := SupportFileLogicalPath(rel); ok {
			t.Errorf("SupportFileLogicalPath(%q) = %q; want not a support file", rel, got)
		}
	}

	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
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
	run("init")
	write("tools/tillr-run/shims/lane-bash-env.sh", "# v1\n")
	write("tools/tillr-run/shims/embed.go", "package shims\n")
	run("add", ".")
	rev1, err := ComputeSupportRevision(repo)
	if err != nil {
		t.Fatal(err)
	}
	write("tools/tillr-run/shims/embed.go", "package shims // changed\n")
	if rev, _ := ComputeSupportRevision(repo); rev != rev1 {
		t.Fatalf("a Go source edit changed SupportRevision")
	}
	write("tools/tillr-run/shims/lane-bash-env.sh", "# v2\n")
	if rev, _ := ComputeSupportRevision(repo); rev == rev1 {
		t.Fatalf("a shim edit did not change SupportRevision")
	}
}

func TestMirrorStatemap(t *testing.T) {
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
	skillSrc := filepath.Join(repo, filepath.FromSlash(StatemapSkillSrc))
	if err := os.MkdirAll(filepath.Dir(skillSrc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillSrc, []byte("# statemap skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")

	var out, errBuf bytes.Buffer
	if code := Main([]string{"--sync", repo, StatemapModule}, &out, &errBuf); code != 0 {
		t.Fatalf("Main failed (%d): %s", code, errBuf.String())
	}

	dst := filepath.Join(repo, filepath.FromSlash(StatemapMirrorRoot), "cmd", "statemap", "main.go")
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read mirrored file: %v", err)
	}
	if string(got) != "package main\nfunc main() {}\n" {
		t.Fatalf("mirrored content = %q", string(got))
	}

	tillrDst := filepath.Join(repo, filepath.FromSlash(MirrorRoot), StatemapModule, "cmd", "statemap", "main.go")
	gotTillr, err := os.ReadFile(tillrDst)
	if err != nil {
		t.Fatalf("read tillr mirrored file: %v", err)
	}
	if string(gotTillr) != "package main\nfunc main() {}\n" {
		t.Fatalf("tillr mirrored content = %q", string(gotTillr))
	}

	skillDst := filepath.Join(repo, filepath.FromSlash(TillrStatemapSkillDst))
	gotSkill, err := os.ReadFile(skillDst)
	if err != nil {
		t.Fatalf("read tillr synced skill: %v", err)
	}
	if string(gotSkill) != "# statemap skill\n" {
		t.Fatalf("tillr synced skill content = %q", string(gotSkill))
	}

	// Removing a source file and re-syncing removes the stale mirrored file from both packs.
	if err := os.Remove(filepath.Join(srcDir, "cmd", "statemap", "main.go")); err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"--sync", repo, StatemapModule}, &out, &errBuf); code != 0 {
		t.Fatalf("re-sync failed (%d): %s", code, errBuf.String())
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("expected stale mirrored file %s to be removed", dst)
	}
	if _, err := os.Stat(tillrDst); !os.IsNotExist(err) {
		t.Fatalf("expected stale mirrored file %s to be removed", tillrDst)
	}
}

func TestIncrementalDiffSync(t *testing.T) {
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

	writeFile := func(rel, content string, perm os.FileMode) {
		t.Helper()
		p := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil {
			t.Fatal(err)
		}
	}

	writeFile("tools/tillr/README.md", "[doc](../../docs/a.md)\n", 0o644)
	writeFile("tools/tillr/keep.go", "package tillr\n", 0o644)
	writeFile("tools/tillr/edit.go", "package tillr // v1\n", 0o644)
	writeFile("tools/tillr/sub/deep/delete_me.go", "package deep\n", 0o644)
	writeFile("tools/tillr/script.sh", "#!/bin/sh\necho hi\n", 0o644)
	writeFile("tools/tillr-loop/main.go", "package main\n", 0o644)
	writeFile("config/tillr/workflows/wf.json", "{}\n", 0o644)
	writeFile("tools/statemap/go.mod", "module example.com/statemap\n", 0o644)
	writeFile(StatemapSkillSrc, "# skill\n", 0o644)
	runGit("add", ".")

	// Pre-create preserved README.md for tillr-loop.
	destLoopReadme := filepath.Join(repo, filepath.FromSlash(MirrorRoot), LoopModule, "README.md")
	if err := os.MkdirAll(filepath.Dir(destLoopReadme), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destLoopReadme, []byte("owned by pack-docs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	syncAll := func() {
		t.Helper()
		var out, errBuf bytes.Buffer
		if code := Main([]string{"--sync", repo, "tillr", LoopModule, WorkflowsMount, StatemapModule}, &out, &errBuf); code != 0 {
			t.Fatalf("Main(--sync) = %d, stderr = %s", code, errBuf.String())
		}
	}

	// First sync populates all destinations.
	syncAll()

	destTillr := filepath.Join(repo, filepath.FromSlash(MirrorRoot), "tillr")
	destReadme := filepath.Join(destTillr, "README.md")
	destKeep := filepath.Join(destTillr, "keep.go")
	destEdit := filepath.Join(destTillr, "edit.go")
	destDelete := filepath.Join(destTillr, "sub", "deep", "delete_me.go")
	destScript := filepath.Join(destTillr, "script.sh")
	destLoopMain := filepath.Join(repo, filepath.FromSlash(MirrorRoot), LoopModule, "main.go")
	destWf := filepath.Join(repo, filepath.FromSlash(MirrorRoot), WorkflowsMount, "wf.json")
	destStatemap := filepath.Join(repo, filepath.FromSlash(StatemapMirrorRoot), "go.mod")
	destSkill := filepath.Join(repo, filepath.FromSlash(TillrStatemapSkillDst))

	// Verify README link rewriting happened on first sync.
	if got, err := os.ReadFile(destReadme); err != nil || string(got) != "[doc]("+Repository+"docs/a.md)\n" {
		t.Fatalf("dest README = %q, err = %v", string(got), err)
	}

	// Backdate all destination files so any rewrite is immediately observable via mtime.
	past := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	tracked := []string{
		destReadme, destKeep, destEdit, destDelete, destScript,
		destLoopMain, destLoopReadme, destWf, destStatemap, destSkill,
	}
	beforeInfo := make(map[string]os.FileInfo, len(tracked))
	for _, p := range tracked {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("Chtimes(%s): %v", p, err)
		}
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("Stat(%s): %v", p, err)
		}
		beforeInfo[p] = fi
	}

	assertUntouched := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			after, err := os.Stat(p)
			if err != nil {
				t.Fatalf("Stat(%s): %v", p, err)
			}
			before := beforeInfo[p]
			if !os.SameFile(before, after) {
				t.Fatalf("%s inode changed on no-op sync", p)
			}
			if !after.ModTime().Equal(before.ModTime()) {
				t.Fatalf("%s mtime changed: %v -> %v", p, before.ModTime(), after.ModTime())
			}
		}
	}

	// 1. Re-running sync with no source changes leaves every file's inode and mtime untouched.
	syncAll()
	assertUntouched(tracked...)

	// 2. Modifying 1 source file rewrites ONLY that 1 destination file.
	writeFile("tools/tillr/edit.go", "package tillr // v2\n", 0o644)
	syncAll()
	if got, err := os.ReadFile(destEdit); err != nil || string(got) != "package tillr // v2\n" {
		t.Fatalf("updated destEdit = %q, err = %v", string(got), err)
	}
	if after, err := os.Stat(destEdit); err != nil || after.ModTime().Equal(past) {
		t.Fatalf("expected destEdit mtime to advance after content change, got %v (err=%v)", after, err)
	}
	assertUntouched(destReadme, destKeep, destDelete, destScript, destLoopMain, destLoopReadme, destWf, destStatemap, destSkill)

	// 3. Deleting 1 source file removes ONLY that stale destination file and prunes empty parent dirs.
	if err := os.Remove(filepath.Join(repo, "tools", "tillr", "sub", "deep", "delete_me.go")); err != nil {
		t.Fatal(err)
	}
	syncAll()
	if _, err := os.Stat(destDelete); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed, got err=%v", destDelete, err)
	}
	if _, err := os.Stat(filepath.Join(destTillr, "sub", "deep")); !os.IsNotExist(err) {
		t.Fatalf("expected empty dir sub/deep to be pruned, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(destTillr, "sub")); !os.IsNotExist(err) {
		t.Fatalf("expected empty dir sub to be pruned, got err=%v", err)
	}
	assertUntouched(destReadme, destKeep, destScript, destLoopMain, destLoopReadme, destWf, destStatemap, destSkill)

	// 4. Changing a source file's exec bit updates the destination file's mode without touching siblings.
	if err := os.Chmod(filepath.Join(repo, "tools", "tillr", "script.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	syncAll()
	scriptInfo, err := os.Stat(destScript)
	if err != nil {
		t.Fatal(err)
	}
	if scriptInfo.Mode().Perm() != 0o755 {
		t.Fatalf("expected destScript mode 0755, got %04o", scriptInfo.Mode().Perm())
	}
	assertUntouched(destReadme, destKeep, destLoopMain, destLoopReadme, destWf, destStatemap, destSkill)
}

func TestIsMirrorExcluded(t *testing.T) {
	excluded := []string{
		"foo_test.go",
		"sub/bar_test.go",
		"testdata/x.txt",
		"a/testdata/b.json",
		"__pycache__/x.pyc",
		"a.pyc",
	}
	for _, rel := range excluded {
		if !IsMirrorExcluded(rel) {
			t.Errorf("IsMirrorExcluded(%q) = false, want true", rel)
		}
	}
	included := []string{
		"foo.go",
		"test_helper.go",
		"README.md",
		"testdata_notes.md",
		"internal/testinputs/siblings.txt",
		"internal/testfixture/prose-witness.txt",
	}
	for _, rel := range included {
		if IsMirrorExcluded(rel) {
			t.Errorf("IsMirrorExcluded(%q) = true, want false", rel)
		}
	}
}

func TestMirrorExcludesTestsAndPrunesStaleTestFiles(t *testing.T) {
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

	// Canonical sources across module, loop adapter, and statemap.
	writeFile("tools/tillr/go.mod", "module example.com/tillr\n")
	writeFile("tools/tillr/keep.go", "package tillr\n")
	writeFile("tools/tillr/keep_test.go", "package tillr\n")
	writeFile("tools/tillr/testdata/fixture.json", "{}\n")
	writeFile("tools/tillr/internal/testinputs/siblings.txt", "keep\n")
	writeFile("tools/tillr-loop/main.go", "package main\n")
	writeFile("tools/tillr-loop/main_test.go", "package main\n")
	writeFile("tools/tillr-loop/sub/testdata/case.txt", "x\n")
	writeFile("tools/statemap/go.mod", "module example.com/statemap\n")
	writeFile("tools/statemap/main_test.go", "package main\n")
	writeFile("tools/statemap/export/testdata/a.sm", "state a {}\n")

	// Pre-populate stale test files at destinations to verify pruning.
	writeFile(MirrorRoot+"/tillr/stale_test.go", "package tillr\n")
	writeFile(MirrorRoot+"/tillr/testdata/stale.txt", "stale\n")
	writeFile(MirrorRoot+"/tillr-loop/stale_test.go", "package main\n")
	writeFile(StatemapMirrorRoot+"/stale_test.go", "package main\n")
	writeFile(MirrorRoot+"/statemap/stale_test.go", "package main\n")

	runGit("add", "tools")

	var out, errBuf bytes.Buffer
	if code := Main([]string{"--sync", repo, "tillr", LoopModule, StatemapModule}, &out, &errBuf); code != 0 {
		t.Fatalf("Main(--sync) = %d, stderr = %s", code, errBuf.String())
	}

	mustExist := []string{
		MirrorRoot + "/tillr/go.mod",
		MirrorRoot + "/tillr/keep.go",
		MirrorRoot + "/tillr/internal/testinputs/siblings.txt",
		MirrorRoot + "/tillr-loop/main.go",
		StatemapMirrorRoot + "/go.mod",
		MirrorRoot + "/statemap/go.mod",
	}
	for _, rel := range mustExist {
		if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected mirrored file %s: %v", rel, err)
		}
	}

	mustNotExist := []string{
		MirrorRoot + "/tillr/keep_test.go",
		MirrorRoot + "/tillr/stale_test.go",
		MirrorRoot + "/tillr/testdata/fixture.json",
		MirrorRoot + "/tillr/testdata/stale.txt",
		MirrorRoot + "/tillr-loop/main_test.go",
		MirrorRoot + "/tillr-loop/stale_test.go",
		MirrorRoot + "/tillr-loop/sub/testdata/case.txt",
		StatemapMirrorRoot + "/main_test.go",
		StatemapMirrorRoot + "/stale_test.go",
		StatemapMirrorRoot + "/export/testdata/a.sm",
		MirrorRoot + "/statemap/main_test.go",
		MirrorRoot + "/statemap/stale_test.go",
		MirrorRoot + "/statemap/export/testdata/a.sm",
	}
	for _, rel := range mustNotExist {
		if _, err := os.Stat(filepath.Join(repo, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Errorf("expected excluded/pruned file %s to be absent, got err=%v", rel, err)
		}
	}
}

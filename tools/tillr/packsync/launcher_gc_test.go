package packsync

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLauncherPrunesUnreferencedHashedBinariesOnBuild checks the grace-windowed GC that
// runs on the launcher's build path: an unreferenced, older-than-24h `<bin>-<sha256>`
// binary is removed, while a referenced target, a fresh unreferenced one, and a
// name that is not a hashed binary are all kept.
func TestLauncherPrunesUnreferencedHashedBinariesOnBuild(t *testing.T) {
	repoRoot := findRepoRoot()
	launcher := filepath.Join(repoRoot, "yolo-packs", "tillr", "programs", "tillr-view", "run")

	home := t.TempDir()
	cacheDir := filepath.Join(home, "cache")
	binCacheDir := filepath.Join(cacheDir, "tillr", "bin")
	fakeBin := filepath.Join(home, "fakebin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(home, ".local", "share", "tillr")
	if err := os.MkdirAll(filepath.Join(root, "tillr-view"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tillr", "buildstamp"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite := func(p, body string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(root, "tillr-view", "go.mod"), "module example.com/tillr-view\n\ngo 1.24\n")
	mustWrite(filepath.Join(root, "tillr-view", "main.go"), "package main\nfunc main() {}\n")
	mustWrite(filepath.Join(root, "tillr", "buildstamp", "support-revision"), "sha256:1111\n")

	// The fake build writes a script whose body is the source file, so each source edit
	// yields a distinct digest and a distinct cached binary.
	okGoStub := `#!/bin/sh
if [ "$1" = build ]; then
  printf '%s\n' '#!/bin/sh' 'echo ok' > "$3"
  chmod +x "$3"
else
  exit 1
fi
`
	writeFakeGoStub(t, fakeBin, okGoStub)
	runLauncher := func(step string) {
		t.Helper()
		cmd := exec.Command(launcher)
		cmd.Dir = home
		cmd.Env = launcherTestEnv(home, cacheDir, fakeBin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: launcher failed: %v\n%s", step, err, out)
		}
	}

	// Cold build: binary A becomes the target of the tillr-view current link.
	runLauncher("cold build")
	currentLink := ""
	entries, err := os.ReadDir(binCacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "current-tillr-view-") && !strings.Contains(e.Name(), ".") {
			currentLink = filepath.Join(binCacheDir, e.Name())
		}
	}
	if currentLink == "" {
		t.Fatalf("expected a current-tillr-view-* link in %s", binCacheDir)
	}
	binA, err := os.Readlink(currentLink)
	if err != nil {
		t.Fatal(err)
	}

	old := time.Now().Add(-48 * time.Hour)
	fresh := time.Now()
	seed := func(name string, when time.Time) string {
		t.Helper()
		p := filepath.Join(binCacheDir, name)
		mustWrite(p, "#!/bin/sh\necho seeded\n")
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	hexX := strings.Repeat("b", 64)
	hexY := strings.Repeat("c", 64)
	hexZ := strings.Repeat("d", 64)
	hexW := strings.Repeat("e", 64)

	// Age the cold-built binary past the grace window; it is still referenced now.
	if err := os.Chtimes(binA, old, old); err != nil {
		t.Fatal(err)
	}
	unreferenced := seed("tillr-view-"+hexX, old)
	referencedOld := seed("tillr-view-"+hexY, old)
	if err := os.Symlink(referencedOld, filepath.Join(binCacheDir, "current-tillr-other-0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	freshUnreferenced := seed("tillr-view-"+hexZ, fresh)
	notHashed := seed("tillr-view-notahash", old)
	otherBinUnreferenced := seed("tillr-store-"+hexW, old)

	// Edit the source so the next launch rebuilds into binary B and repoints the link.
	mustWrite(filepath.Join(root, "tillr-view", "main.go"), "package main\n\nfunc main() { println(\"edited\") }\n")
	runLauncher("rebuild after source edit")

	binB, err := os.Readlink(currentLink)
	if err != nil {
		t.Fatal(err)
	}
	if binB == binA {
		t.Fatalf("expected the rebuild to repoint the current link away from %s", binA)
	}
	if _, err := os.Stat(binB); err != nil {
		t.Fatalf("current binary %s must survive GC: %v", binB, err)
	}

	gone := []string{
		binA,
		unreferenced,
		otherBinUnreferenced,
	}
	for _, p := range gone {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected unreferenced hashed binary %s to be pruned, stat err=%v", filepath.Base(p), err)
		}
	}
	kept := []string{
		referencedOld,
		freshUnreferenced,
		notHashed,
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected %s to be kept, got %v", filepath.Base(p), err)
		}
	}
}

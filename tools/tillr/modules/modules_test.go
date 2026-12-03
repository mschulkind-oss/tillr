package modules

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("git rev-parse --show-toplevel: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestManifestStructureAndRepoConsistency(t *testing.T) {
	all := All()
	if len(all) == 0 {
		t.Fatal("All() returned no modules")
	}

	root := repoRoot(t)
	seen := make(map[string]bool, len(all))
	for _, mod := range all {
		if mod.Name == "" || !strings.HasPrefix(mod.Name, "tillr") {
			t.Fatalf("unexpected module name %q", mod.Name)
		}
		if seen[mod.Name] {
			t.Fatalf("duplicate module %q", mod.Name)
		}
		seen[mod.Name] = true

		modDir := filepath.Join(root, "tools", mod.Name)
		if _, err := os.Stat(filepath.Join(modDir, "go.mod")); err != nil {
			t.Fatalf("module %q missing go.mod at %s: %v", mod.Name, modDir, err)
		}
		if mod.CoreBinary {
			if !mod.Mirrored {
				t.Fatalf("core binary module %q must be mirrored", mod.Name)
			}
			if mod.Binary == "" {
				t.Fatalf("core binary module %q must declare binary", mod.Name)
			}
			if _, err := os.Stat(filepath.Join(modDir, "main.go")); err != nil {
				t.Fatalf("core binary module %q missing main.go: %v", mod.Name, err)
			}
			if _, err := os.Stat(filepath.Join(modDir, "README.md")); err != nil {
				t.Fatalf("core binary module %q missing README.md: %v", mod.Name, err)
			}
		}
		if !mod.SourceOnly && mod.Binary == "" {
			t.Fatalf("non-source-only module %q must declare binary", mod.Name)
		}
	}

	mirrored := Mirrored()
	core := CoreBinaries()
	sourceOnly := SourceOnly()
	binMap := CoreBinaryMap()

	if len(mirrored) == 0 || len(core) == 0 || len(sourceOnly) == 0 {
		t.Fatalf("derived module slices must be non-empty: mirrored=%v core=%v sourceOnly=%v", mirrored, core, sourceOnly)
	}
	if len(binMap) != len(core) {
		t.Fatalf("CoreBinaryMap() keys (%d) != CoreBinaries() (%d)", len(binMap), len(core))
	}
	for _, name := range core {
		if binMap[name] == "" {
			t.Fatalf("CoreBinaryMap() missing entry for core binary module %q", name)
		}
	}
}

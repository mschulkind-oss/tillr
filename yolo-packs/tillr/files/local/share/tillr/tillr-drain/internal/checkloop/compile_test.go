package checkloop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompileRootValidatesDeclaredSpecs(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config/tillr/workflows", "valid.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("workflow = \"valid\"\nversion = 1\n[[steps]]\nid = \"check\"\nkind = \"agent\"\nseat = \"build\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CompileRoot(root); err != nil {
		t.Fatalf("CompileRoot valid spec: %v", err)
	}
}

func TestCompileRootRejectsInvalidDeclaredSpecs(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config/tillr/workflows", "invalid.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("workflow = \"invalid\"\nversion = 1\nunknown = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CompileRoot(root); err == nil || !strings.Contains(err.Error(), "invalid.toml") {
		t.Fatalf("CompileRoot error = %v, want invalid spec path", err)
	}
}

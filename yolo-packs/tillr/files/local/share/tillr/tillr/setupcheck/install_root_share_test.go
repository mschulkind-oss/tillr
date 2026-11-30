package setupcheck

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestResolveInstallRootFromShareThroughSymlink(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	prefix := filepath.Join(base, "prefix")
	cellar := filepath.Join(base, "Cellar", "tillr", "1.0")
	writeFile(t, filepath.Join(cellar, "bin", "tillr"), "x")
	writeFile(t, filepath.Join(cellar, "share", "tillr", "tillr-run", "backends", "keep"), "x")
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(prefix, "bin", "tillr")
	if err := os.Symlink(filepath.Join(cellar, "bin", "tillr"), link); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveInstallRootFrom("", link+" (deleted)", base)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cellar, "share", "tillr"); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestResolveInstallRootFromEnvIsLoud(t *testing.T) {
	if _, err := ResolveInstallRootFrom("relative", "", ""); err == nil {
		t.Fatal("relative env root accepted")
	}
	got, err := ResolveInstallRootFrom("/nonexistent/root", "", "")
	if err != nil || got != "/nonexistent/root" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestResolveInstallRootFromCheckoutAndNone(t *testing.T) {
	base := t.TempDir()
	writeFile(t, filepath.Join(base, "tools", "tillr", "go.mod"), "module github.com/mschulkind-oss/tillr\n")
	got, err := ResolveInstallRootFrom("", "", filepath.Join(base, "tools", "tillr"))
	if err != nil || got != filepath.Join(base, "tools") {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := ResolveInstallRootFrom("", "", t.TempDir()); err == nil {
		t.Fatal("expected error outside any install")
	}
}

func TestBuiltinAdaptersIncludeNative(t *testing.T) {
	if BuiltinAdapters["run-native"] != "native/run-native" {
		t.Fatalf("run-native not registered: %v", BuiltinAdapters)
	}
}

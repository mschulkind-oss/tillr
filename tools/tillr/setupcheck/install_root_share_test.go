package setupcheck

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/buildstamp"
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
	writeFile(t, filepath.Join(cellar, "share", "tillr", "tillr", "buildstamp", "support-revision"), buildstamp.SupportRevision()+"\n")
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
	isolateUserInstallRoot(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	got, err = ResolveInstallRootFrom("", "", t.TempDir())
	if err != nil || got != extractedSupportDir(os.Getenv("XDG_CACHE_HOME")) {
		t.Fatalf("outside any install: got %q, %v; want self-extracted support root", got, err)
	}
}

// isolateUserInstallRoot points HOME and XDG_DATA_HOME at empty directories so the
// user install root probe cannot see the developer's real ~/.local/share/tillr.
func isolateUserInstallRoot(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", "")
}

func TestResolveInstallRootFromUserShareFallback(t *testing.T) {
	cwd := t.TempDir()
	t.Run("XDG_DATA_HOME", func(t *testing.T) {
		isolateUserInstallRoot(t)
		xdg := t.TempDir()
		t.Setenv("XDG_DATA_HOME", xdg)
		writeFile(t, filepath.Join(xdg, "tillr", "tillr", "buildstamp", "support-revision"), buildstamp.SupportRevision()+"\n")
		writeFile(t, filepath.Join(xdg, "tillr", "tillr-run", "backends", "pi", "run-pi"), "x")
		got, err := ResolveInstallRootFrom("", "", cwd)
		if err != nil || got != filepath.Join(xdg, "tillr") {
			t.Fatalf("got %q, %v; want %q", got, err, filepath.Join(xdg, "tillr"))
		}
	})
	t.Run("HOME", func(t *testing.T) {
		isolateUserInstallRoot(t)
		home := t.TempDir()
		t.Setenv("HOME", home)
		writeFile(t, filepath.Join(home, ".local", "share", "tillr", "tillr", "buildstamp", "support-revision"), buildstamp.SupportRevision()+"\n")
		got, err := ResolveInstallRootFrom("", "", cwd)
		if err != nil || got != filepath.Join(home, ".local", "share", "tillr") {
			t.Fatalf("got %q, %v; want %q", got, err, filepath.Join(home, ".local", "share", "tillr"))
		}
	})
	t.Run("TILLR_INSTALL_ROOT wins", func(t *testing.T) {
		isolateUserInstallRoot(t)
		xdg := t.TempDir()
		t.Setenv("XDG_DATA_HOME", xdg)
		writeFile(t, filepath.Join(xdg, "tillr", "tillr-run", "backends", "pi", "run-pi"), "x")
		envRoot := t.TempDir()
		got, err := ResolveInstallRootFrom(envRoot, "", cwd)
		if err != nil || got != envRoot {
			t.Fatalf("got %q, %v; want explicit %q", got, err, envRoot)
		}
	})
}

func TestBuiltinAdaptersIncludeNative(t *testing.T) {
	if BuiltinAdapters["run-native"] != "native/run-native" {
		t.Fatalf("run-native not registered: %v", BuiltinAdapters)
	}
}

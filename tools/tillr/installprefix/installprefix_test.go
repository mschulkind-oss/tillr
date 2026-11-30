package installprefix_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/installprefix"
)

// The gate reads this variable to learn which inputs a test depends on; see
// tools/gate/go-test-edges.json.
var _ = os.Getenv("TILLR_GATE_EDGE_INPUTS")

func TestExpandPrefix(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	got, err := installprefix.ExpandPrefix("~/.local")
	if err != nil || got != filepath.Join(home, ".local") {
		t.Fatalf("ExpandPrefix(~/.local) = %q, %v; want %q", got, err, filepath.Join(home, ".local"))
	}
	abs := filepath.Join(home, "opt", "..", "pfx")
	if got, err := installprefix.ExpandPrefix(abs); err != nil || got != filepath.Join(home, "pfx") {
		t.Fatalf("ExpandPrefix(%q) = %q, %v; want the cleaned path", abs, got, err)
	}
	for _, bad := range []string{"", "relative/prefix", "."} {
		if _, err := installprefix.ExpandPrefix(bad); err == nil {
			t.Errorf("ExpandPrefix(%q) succeeded; a relative or empty prefix must be refused", bad)
		}
	}
}

// A failed build leaves the prefix without a bin directory or share tree and no staging
// directory behind: nothing is renamed into place before every build has succeeded.
func TestFailedBuildInstallsNothing(t *testing.T) {
	root := checkoutRoot(t)
	prefix := filepath.Join(t.TempDir(), "pfx")
	err := installprefix.Install(installprefix.Options{
		Root:     root,
		Prefix:   prefix,
		Programs: []installprefix.Program{{Name: "tillr-absent", Module: "tillr-no-such-module"}},
	})
	if err == nil {
		t.Fatal("Install succeeded for a module that does not exist")
	}
	entries, rerr := os.ReadDir(prefix)
	if rerr != nil {
		t.Fatal(rerr)
	}
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if len(left) != 0 {
		t.Fatalf("a failed install left %s behind", strings.Join(left, ", "))
	}
}

// checkoutRoot finds the tillr source checkout above this package.
func checkoutRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "tools", "tillr-cli", "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no tillr source checkout holds the test's working directory")
		}
		dir = parent
	}
}

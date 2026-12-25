package installprefix_test

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/installprefix"
)

// The gate reads this variable to learn which inputs a test depends on; see
// tools/gate/go-test-edges.json.
var _ = os.Getenv("TILLR_GATE_EDGE_INPUTS")

func TestProgramsIncludeFlapboardBridgeAdapter(t *testing.T) {
	for _, program := range installprefix.Programs {
		if program.Name == "tillr-bridge-flapboard" {
			if program.Module != "tillr-bridge" || program.Pkg != "./adapters/flapboard" {
				t.Fatalf("Flapboard adapter program = %+v", program)
			}
			return
		}
	}
	t.Fatal("install program list does not include tillr-bridge-flapboard")
}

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

func TestArchiveBuildAndCrossCompile(t *testing.T) {
	root := checkoutRoot(t)
	tarball := filepath.Join(t.TempDir(), "dist", "tillr_0.1.0_linux_arm64.tar.gz")
	err := installprefix.Install(installprefix.Options{
		Root:            root,
		Tarball:         tarball,
		DisableVCSStamp: true,
		GOOS:            "linux",
		GOARCH:          "arm64",
		Strip:           true,
		Programs:        []installprefix.Program{{Name: "tillr-trace", Module: "tillr-trace"}},
	})
	if err != nil {
		t.Fatalf("Install(Tarball): %v", err)
	}

	f, err := os.Open(tarball)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	got := map[string]int64{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = hdr.Mode
	}

	for _, want := range []string{
		"bin/tillr-trace",
		"share/tillr/INSTALL_MANIFEST",
		"share/tillr/tillr/buildstamp/support-revision",
		"share/tillr/workflows/planned-build@v1.json",
		"share/tillr/tillr-run/backends/native/run-native",
		"share/tillr/tillr-trace/bash-shim.sh",
		"share/tillr/examples/backend-policy.json",
	} {
		mode, ok := got[want]
		if !ok {
			t.Errorf("archive missing %s", want)
			continue
		}
		if want == "bin/tillr-trace" || want == "share/tillr/tillr-run/backends/native/run-native" {
			if mode&0o111 == 0 {
				t.Errorf("%s mode = %#o, want executable", want, mode)
			}
		}
	}
}

func TestChecksumFile(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "tillr_0.1.0_linux_amd64.tar.gz")
	bPath := filepath.Join(dir, "tillr_0.1.0_linux_arm64.tar.gz")
	if err := os.WriteFile(aPath, []byte("amd64-archive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("arm64-archive\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "checksums.txt")
	if err := installprefix.WriteChecksums(outPath, []string{bPath, aPath}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	sumA := sha256.Sum256([]byte("amd64-archive\n"))
	sumB := sha256.Sum256([]byte("arm64-archive\n"))
	want := hex.EncodeToString(sumA[:]) + "  tillr_0.1.0_linux_amd64.tar.gz\n" +
		hex.EncodeToString(sumB[:]) + "  tillr_0.1.0_linux_arm64.tar.gz\n"
	if string(raw) != want {
		t.Fatalf("checksums.txt =\n%s\nwant\n%s", string(raw), want)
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

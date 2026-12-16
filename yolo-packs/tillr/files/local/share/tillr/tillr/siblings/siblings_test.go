package siblings

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func put(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func pathHas(path string) func(string) (string, error) {
	return func(name string) (string, error) {
		if path == "" {
			return "", errors.New("not on PATH")
		}
		return path, nil
	}
}

func TestSiblingBeatsPATH(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr"), "self")
	want := put(t, filepath.Join(dir, "tillr-drain"), "d")
	got, err := Resolve("", self, "tillr-drain", pathHas("/usr/bin/tillr-drain"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestExplicitWinsAndBareDefaultDoesNot(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr"), "self")
	put(t, filepath.Join(dir, "tillr-drain"), "d")
	got, _ := Resolve("/opt/x/drain", self, "tillr-drain", pathHas(""))
	if got != "/opt/x/drain" {
		t.Fatalf("explicit path: got %q", got)
	}
	got, _ = Resolve("tillr-drain", self, "tillr-drain", pathHas("/p"))
	if got != filepath.Join(dir, "tillr-drain") {
		t.Fatalf("bare default should not count as an override: got %q", got)
	}
	got, _ = Resolve("other", self, "tillr-drain", pathHas("/p/other"))
	if got != "/p/other" {
		t.Fatalf("bare override looked up on PATH: got %q", got)
	}
}

func TestSymlinkedExecutableResolvesBesideTheRealFile(t *testing.T) {
	dir := t.TempDir()
	real := put(t, filepath.Join(dir, "bundle", "tillr"), "self")
	want := put(t, filepath.Join(dir, "bundle", "tillr-loop"), "l")
	link := filepath.Join(dir, "bin", "tillr")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := Resolve("", link, "tillr-loop", pathHas("/p"))
	if err != nil {
		t.Fatal(err)
	}
	if gotReal, _ := filepath.EvalSymlinks(got); gotReal != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestDeletedSuffixIsStripped(t *testing.T) {
	dir := t.TempDir()
	self := filepath.Join(dir, "tillr")
	want := put(t, filepath.Join(dir, "tillr-gate"), "g")
	got, err := Resolve("", self+" (deleted)", "tillr-gate", pathHas("/p"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestStagedSchemaRollCompanionBeatsLiveSibling(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr-drain"), "image-one")
	put(t, filepath.Join(dir, "tillr-loop"), "live")
	d, err := fileDigest(self)
	if err != nil {
		t.Fatal(err)
	}
	staged := put(t, filepath.Join(dir, SchemaStage+d, "tillr-loop"), "staged")
	got, err := Resolve("", self, "tillr-loop", pathHas("/p"))
	if err != nil || got != staged {
		t.Fatalf("got %q, %v; want staged %q", got, err, staged)
	}
	// A staged directory for another digest is not this image's.
	other := t.TempDir()
	self2 := put(t, filepath.Join(other, "tillr-drain"), "image-two")
	live2 := put(t, filepath.Join(other, "tillr-loop"), "live")
	put(t, filepath.Join(other, SchemaStage+hex64, "tillr-loop"), "staged")
	got, _ = Resolve("", self2, "tillr-loop", pathHas("/p"))
	if got != live2 {
		t.Fatalf("got %q, want live %q", got, live2)
	}
}

func TestLazyPackSiblingBeforePATH(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr-view-"+hex64), "v")
	want := put(t, filepath.Join(dir, "tillr-drain-"+hex64), "d")
	got, err := Resolve("", self, "tillr-drain", pathHas("/p"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
	// Not compiled yet: PATH answers, and it is not a partial bundle.
	os.Remove(want)
	got, err = Resolve("", self, "tillr-drain", pathHas("/p/tillr-drain"))
	if err != nil || got != "/p/tillr-drain" {
		t.Fatalf("got %q, %v; want PATH", got, err)
	}
}

func TestRealExecutableCopiesResolveBesideSelfNotPATH(t *testing.T) {
	current, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	bundle := t.TempDir()
	self := filepath.Join(bundle, "tillr")
	want := filepath.Join(bundle, "tillr-drain")
	for _, path := range []string{self, want} {
		if err := os.WriteFile(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pathDir := t.TempDir()
	pathCopy := filepath.Join(pathDir, "tillr-drain")
	if err := os.WriteFile(pathCopy, body, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	got, err := Resolve("", self, "tillr-drain", exec.LookPath)
	if err != nil || got != want {
		t.Fatalf("real sibling: got %q, %v; want %q", got, err, want)
	}

	partial := t.TempDir()
	partialSelf := filepath.Join(partial, "tillr")
	other := filepath.Join(partial, "tillr-run")
	for _, path := range []string{partialSelf, other} {
		if err := os.WriteFile(path, body, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Resolve("", partialSelf, "tillr-drain", exec.LookPath); err == nil {
		t.Fatal("real partial bundle unexpectedly fell through to PATH")
	}
}

func TestPartialBundleIsRefused(t *testing.T) {
	dir := t.TempDir()
	self := put(t, filepath.Join(dir, "tillr"), "self")
	put(t, filepath.Join(dir, "tillr-run"), "r")
	_, err := Resolve("", self, "tillr-drain", pathHas("/p/tillr-drain"))
	var se *Error
	if !errors.As(err, &se) || se.Code != record.ExitExternal {
		t.Fatalf("want ExitExternal *Error, got %v", err)
	}
	if !strings.Contains(err.Error(), filepath.Join(dir, "tillr-drain")) {
		t.Fatalf("error does not name the missing path: %v", err)
	}
}

func TestLoneBinaryFallsBackToPATH(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"tillr", "tillr-loop", "tillr.test", "loop.test"} {
		self := put(t, filepath.Join(t.TempDir(), name), "self")
		got, err := Resolve("", self, "tillr-drain", pathHas("/p/d"))
		if err != nil || got != "/p/d" {
			t.Fatalf("%s: got %q, %v", name, got, err)
		}
	}
	// A *.test binary beside tillr programs is still not a bundle member.
	put(t, filepath.Join(dir, "tillr-run"), "r")
	self := put(t, filepath.Join(dir, "loop.test"), "t")
	if got, err := Resolve("", self, "tillr-drain", pathHas("/p/d")); err != nil || got != "/p/d" {
		t.Fatalf("test binary: got %q, %v", got, err)
	}
	if got, err := Resolve("", "", "tillr-drain", pathHas("/p/d")); err != nil || got != "/p/d" {
		t.Fatalf("no executable: got %q, %v", got, err)
	}
}

func TestCurrentPackSiblingBeforePATH(t *testing.T) {
	dir := t.TempDir()
	const hash = "0123456789abcdef"
	self := put(t, filepath.Join(dir, "current-tillr-drain-"+hash), "d")
	want := put(t, filepath.Join(dir, "current-tillr-run-"+hash), "r")
	got, err := Resolve("", self, "tillr-run", pathHas("/p/tillr-run"))
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

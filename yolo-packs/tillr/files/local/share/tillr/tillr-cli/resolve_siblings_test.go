package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func stubResolution(t *testing.T, self, onPath string) {
	t.Helper()
	oldSelf, oldLook := selfExecutable, lookPath
	t.Cleanup(func() { selfExecutable, lookPath = oldSelf, oldLook })
	selfExecutable = func() (string, error) { return self, nil }
	lookPath = func(string) (string, error) {
		if onPath == "" {
			return "", errors.New("not found")
		}
		return onPath, nil
	}
}

func writeExe(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResolvePrefersTheSiblingOverPATH(t *testing.T) {
	dir := t.TempDir()
	stubResolution(t, writeExe(t, filepath.Join(dir, "tillr")), "/usr/bin/tillr-drain")
	want := writeExe(t, filepath.Join(dir, "tillr-drain"))
	d, err := resolve([]string{"drain", "why"})
	if err != nil || d.binary != want {
		t.Fatalf("got %q, %v; want %q", d.binary, err, want)
	}
}

func TestResolveRefusesAPartialBundle(t *testing.T) {
	dir := t.TempDir()
	stubResolution(t, writeExe(t, filepath.Join(dir, "tillr")), "/usr/bin/tillr-drain")
	writeExe(t, filepath.Join(dir, "tillr-run"))
	_, err := resolve([]string{"drain"})
	if err == nil || exitCode(err) != record.ExitExternal || !strings.Contains(err.Error(), filepath.Join(dir, "tillr-drain")) {
		t.Fatalf("want ExitExternal naming the missing sibling, got %v", err)
	}
}

func TestResolveLazyPackSiblingAndLonePATH(t *testing.T) {
	hex := strings.Repeat("ab", 32)
	dir := t.TempDir()
	stubResolution(t, writeExe(t, filepath.Join(dir, "tillr-"+hex)), "/usr/bin/tillr-drain")
	want := writeExe(t, filepath.Join(dir, "tillr-drain-"+hex))
	if d, err := resolve([]string{"drain"}); err != nil || d.binary != want {
		t.Fatalf("lazy sibling: got %q, %v; want %q", d.binary, err, want)
	}
	stubResolution(t, writeExe(t, filepath.Join(t.TempDir(), "tillr")), "/usr/bin/tillr-drain")
	if d, err := resolve([]string{"drain"}); err != nil || d.binary != "/usr/bin/tillr-drain" {
		t.Fatalf("lone binary: got %q, %v", d.binary, err)
	}
}

func TestResolveStagedSchemaRollCompanion(t *testing.T) {
	dir := t.TempDir()
	self := writeExe(t, filepath.Join(dir, "tillr"))
	stubResolution(t, self, "/usr/bin/tillr-drain")
	writeExe(t, filepath.Join(dir, "tillr-drain"))
	// sha256("x")
	const digest = "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"
	want := writeExe(t, filepath.Join(dir, ".tillr-schema-roll-"+digest, "tillr-drain"))
	if d, err := resolve([]string{"drain"}); err != nil || d.binary != want {
		t.Fatalf("got %q, %v; want %q", d.binary, err, want)
	}
}

package loop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stubSiblingResolution(t *testing.T, self, onPath string) {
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

func touchSibling(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRequireBinaryPrefersTheSiblingOverPATH(t *testing.T) {
	dir := t.TempDir()
	stubSiblingResolution(t, touchSibling(t, filepath.Join(dir, "tillr-loop")), "/usr/bin/tillr-gate")
	want := touchSibling(t, filepath.Join(dir, "tillr-gate"))
	got, err := requireBinary("", "tillr-gate", false)
	if err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

func TestRequireBinaryRefusesAPartialBundle(t *testing.T) {
	dir := t.TempDir()
	stubSiblingResolution(t, touchSibling(t, filepath.Join(dir, "tillr-loop")), "/usr/bin/tillr-gate")
	touchSibling(t, filepath.Join(dir, "tillr-run"))
	_, err := requireBinary("", "tillr-gate", false)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != ExitExternal || !strings.Contains(refusal.Message, filepath.Join(dir, "tillr-gate")) {
		t.Fatalf("want ExitExternal naming the missing sibling, got %v", err)
	}
}

func TestResolveSiblingLazyStagedAndLonePATH(t *testing.T) {
	hex := strings.Repeat("cd", 32)
	dir := t.TempDir()
	stubSiblingResolution(t, touchSibling(t, filepath.Join(dir, "tillr-loop-"+hex)), "/usr/bin/tillr-gate")
	want := touchSibling(t, filepath.Join(dir, "tillr-gate-"+hex))
	if got, err := resolveSibling("tillr-gate"); err != nil || got != want {
		t.Fatalf("lazy: got %q, %v; want %q", got, err, want)
	}

	dir = t.TempDir()
	self := touchSibling(t, filepath.Join(dir, "tillr-loop"))
	stubSiblingResolution(t, self, "/usr/bin/tillr-gate")
	touchSibling(t, filepath.Join(dir, "tillr-gate"))
	// sha256("x")
	const digest = "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"
	staged := touchSibling(t, filepath.Join(dir, ".tillr-schema-roll-"+digest, "tillr-gate"))
	if got, err := resolveSibling("tillr-gate"); err != nil || got != staged {
		t.Fatalf("staged: got %q, %v; want %q", got, err, staged)
	}

	stubSiblingResolution(t, touchSibling(t, filepath.Join(t.TempDir(), "tillr-loop")), "/usr/bin/tillr-gate")
	if got, err := resolveSibling("tillr-gate"); err != nil || got != "/usr/bin/tillr-gate" {
		t.Fatalf("lone: got %q, %v", got, err)
	}
}

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stubProgramResolution(t *testing.T, self, onPath string) {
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

func touchExe(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProgramOptionDefaultsToTheSiblingBeforePATH(t *testing.T) {
	dir := t.TempDir()
	stubProgramResolution(t, touchExe(t, filepath.Join(dir, "tillr-drain")), "/usr/bin/tillr-run")
	for _, name := range []string{"tillr-run", "tillr-item", "tillr-gate"} {
		want := touchExe(t, filepath.Join(dir, name))
		got, src, _, err := resolveProgramOption("x", map[string]bool{}, name, false, "", name, "drain.x")
		if err != nil || got != want || src != sourceBuiltinDefault {
			t.Fatalf("%s: got %q (%s), %v; want %q", name, got, src, err, want)
		}
	}
}

func TestProgramOptionKeepsAnExplicitValue(t *testing.T) {
	dir := t.TempDir()
	stubProgramResolution(t, touchExe(t, filepath.Join(dir, "tillr-drain")), "")
	touchExe(t, filepath.Join(dir, "tillr-run"))
	got, src, _, err := resolveProgramOption("run-bin", map[string]bool{"run-bin": true}, "/opt/run", false, "", "tillr-run", "drain.run_bin")
	if err != nil || got != "/opt/run" || src != sourceOption {
		t.Fatalf("got %q (%s), %v", got, src, err)
	}
}

func TestProgramOptionRefusesAPartialBundle(t *testing.T) {
	dir := t.TempDir()
	stubProgramResolution(t, touchExe(t, filepath.Join(dir, "tillr-drain")), "/usr/bin/tillr-gate")
	touchExe(t, filepath.Join(dir, "tillr-run"))
	_, _, _, err := resolveProgramOption("heavy-gate", map[string]bool{}, "tillr-gate", false, "", "tillr-gate", "drain.heavy_gate")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "tillr-gate")) {
		t.Fatalf("want a refusal naming the missing sibling, got %v", err)
	}
}

func TestProgramOptionLoneBinaryResolvesViaPATH(t *testing.T) {
	stubProgramResolution(t, touchExe(t, filepath.Join(t.TempDir(), "tillr-drain")), "/usr/bin/tillr-item")
	got, _, _, err := resolveProgramOption("item-bin", map[string]bool{}, "tillr-item", false, "", "tillr-item", "drain.item_bin")
	if err != nil || got != "/usr/bin/tillr-item" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestResolveResumeRunBinUsesSiblingAndRefusesPartialBundle(t *testing.T) {
	dir := t.TempDir()
	self := touchExe(t, filepath.Join(dir, "tillr-drain"))
	want := touchExe(t, filepath.Join(dir, "tillr-run"))
	stubProgramResolution(t, self, "/usr/bin/tillr-run")
	got, err := resolveResumeRunBin("tillr-run")
	if err != nil || got != want {
		t.Fatalf("sibling: got %q, %v; want %q", got, err, want)
	}

	partial := t.TempDir()
	self = touchExe(t, filepath.Join(partial, "tillr-drain"))
	touchExe(t, filepath.Join(partial, "tillr-item"))
	stubProgramResolution(t, self, "/usr/bin/tillr-run")
	got, err = resolveResumeRunBin("tillr-run")
	if err == nil || got != "" || !strings.Contains(err.Error(), filepath.Join(partial, "tillr-run")) {
		t.Fatalf("partial bundle: got %q, %v", got, err)
	}
}

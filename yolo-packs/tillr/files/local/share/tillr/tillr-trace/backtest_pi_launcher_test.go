package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPiLauncherPreservedAndEnvFlags(t *testing.T) {
	tmp := t.TempDir()
	launchDir := filepath.Join(tmp, ".yolo", "bin", "launch")
	localDir := filepath.Join(tmp, ".local", "bin")
	for _, dir := range []string{launchDir, localDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(dir, "pi")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", launchDir+string(os.PathListSeparator)+localDir)

	want := filepath.Join(launchDir, "pi")
	if got := (MultiHarnessRunner{}).binFor("pi"); got != want {
		t.Fatalf("binFor(\"pi\") = %q, want %q", got, want)
	}

	env := piRunnerEnv([]string{"FOO=bar", "PI_CACHE_RETENTION=short"})
	if slices.Contains(env, "PI_CACHE_RETENTION=short") {
		t.Fatalf("piRunnerEnv kept PI_CACHE_RETENTION: %v", env)
	}
	if !slices.Contains(env, "FOO=bar") {
		t.Fatalf("piRunnerEnv dropped FOO=bar: %v", env)
	}
}

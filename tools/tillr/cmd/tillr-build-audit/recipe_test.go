package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoFile reads a file at the repository root from this package's directory
// (tools/tillr/cmd/tillr-build-audit). The pack mirror of this package has no repository
// above it, so these checks run only in the source tree.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", rel))
	if errors.Is(err, os.ErrNotExist) {
		t.Skipf("%s is outside this checkout", rel)
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func tillrBuildRecipe(t *testing.T) string {
	t.Helper()
	justfile := repoFile(t, ".justfile")
	start := strings.Index(justfile, "\ntillr-build *args:")
	end := strings.Index(justfile, "# Test, build and smoke the committed checkout")
	if start < 0 || end < start {
		t.Fatal("tillr-build recipe not found in .justfile")
	}
	return justfile[start:end]
}

func TestTillrBuildGoBuildUsesTrimpath(t *testing.T) {
	recipe := tillrBuildRecipe(t)
	builds := 0
	for _, line := range strings.Split(recipe, "\n") {
		if !strings.Contains(line, "go build ") {
			continue
		}
		builds++
		if !strings.Contains(line, "-trimpath") {
			t.Fatalf("tillr-build go build without -trimpath: %s", strings.TrimSpace(line))
		}
	}
	if builds == 0 {
		t.Fatal("tillr-build has no go build line")
	}
}

func TestTillrBuildRecordsTelemetryAndBuildsInParallel(t *testing.T) {
	recipe := tillrBuildRecipe(t)
	for _, want := range []string{"tillr-build-telemetry.jsonl", "log_build", "cache_dir", "xargs -P 4"} {
		if !strings.Contains(recipe, want) {
			t.Fatalf("tillr-build recipe missing %q", want)
		}
	}
}

func TestPackBuildCommandsUseTrimpath(t *testing.T) {
	found := 0
	for _, line := range strings.Split(repoFile(t, "yolo-packs/tillr/pack.json"), "\n") {
		if !strings.Contains(line, `"build": "go `) {
			continue
		}
		found++
		if !strings.Contains(line, "-trimpath") {
			t.Fatalf("pack.json build without -trimpath: %s", strings.TrimSpace(line))
		}
	}
	if found == 0 {
		t.Fatal("pack.json has no go build commands to check")
	}
}

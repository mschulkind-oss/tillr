package main

import (
	"errors"
	"os"
	"os/exec"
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
		if !strings.Contains(line, `"build":`) || !strings.Contains(line, "go ") {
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

// TestTillrBuildModuleTreeShaIsPerBinary runs the real module_closure and module_tree_sha of the
// tillr-build recipe against this checkout's HEAD. Each binary's cache input must name its own
// module and its replace-reached siblings only, so editing one tools/ module cannot bust another's
// cache entry.
func TestTillrBuildModuleTreeShaIsPerBinary(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	recipe := tillrBuildRecipe(t)
	start := strings.Index(recipe, "    module_closure() {")
	end := strings.Index(recipe, "    # One module:")
	if start < 0 || end < start {
		t.Fatal("module_closure and module_tree_sha not found in tillr-build")
	}
	work := t.TempDir()
	if err := os.Symlink(root, filepath.Join(work, "source")); err != nil {
		t.Fatal(err)
	}
	script := "set -euo pipefail\n" + recipe[start:end] + `
for module in tillr-cli tillr-drain tillr-gate tillr-item tillr-land tillr-loop tillr-run tillr-store tillr-trace tillr-view tillr-watch; do
    printf '%s %s\n' "$module" "$(module_tree_sha "$module")"
    printf '%s closure %s\n' "$module" "$(module_closure "$module" | tr '\n' ' ')"
done
`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "work="+work, "green=HEAD")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("module_tree_sha failed: %v\n%s", err, out)
	}
	keys := map[string]string{}
	closures := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			t.Fatalf("unexpected output line %q", line)
		}
		if fields[1] == "closure" {
			closures[fields[0]] = strings.Join(fields[2:], " ")
			continue
		}
		if fields[1] == "" {
			t.Fatalf("%s has no module_tree_sha", fields[0])
		}
		keys[fields[0]] = fields[1]
	}
	if len(keys) != 11 {
		t.Fatalf("got %d binary keys, want 11:\n%s", len(keys), out)
	}
	seen := map[string]string{}
	for binary, key := range keys {
		if other, ok := seen[key]; ok {
			t.Fatalf("%s and %s share module_tree_sha %s", binary, other, key)
		}
		seen[key] = binary
	}
	if strings.Contains(closures["tillr-gate"], "tillr-drain") || strings.Contains(closures["tillr-gate"], "tillr-view") {
		t.Fatalf("tillr-gate closure reaches unrelated modules: %q", closures["tillr-gate"])
	}
	if !strings.Contains(closures["tillr-view"], "tillr-drain") {
		t.Fatalf("tillr-view closure misses its replace target tillr-drain: %q", closures["tillr-view"])
	}
}

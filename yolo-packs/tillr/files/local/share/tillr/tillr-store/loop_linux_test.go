package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The real empty loop opens and drains a fixture repository, using freshly built
// siblings. No installed tool or real board state participates in these tests.
func drainEmptyStore(t *testing.T, dir, path string) {
	t.Helper()
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"add", ".gitignore"}, {"commit", "-m", "fixture"}} {
		if args[0] == "add" {
			if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".tillr/\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture git %v: %v: %s", args, err, out)
		}
	}
	bins := buildUtilities(t, "drain", "item", "run")
	args := []string{"loop", "--root", root, "--store", path,
		"--lane-root", filepath.Join(dir, "lanes"), "--lanes", "1",
		"--item-bin", bins["item"], "--run-bin", bins["run"],
		"--rolling=", "--replay=", "--exit-when-drained"}
	args = append(args, emptyStoreStepArgs(t, dir)...)
	out := invokeUtility(t, bins["drain"], 0, args...)
	if !strings.Contains(string(out), "queue-drained") || !strings.Contains(string(out), "dispatched 0") {
		t.Fatalf("empty store did not drain: %s", out)
	}
}

func TestInitSchemaMatchesEveryOwnerAndTheLoop(t *testing.T) {
	dir, fresh, reference := initAndOwnerStores(t)
	drainEmptyStore(t, dir, reference)
	assertSameSchema(t, fresh, reference)
}

func TestAnOldCoreOnlyStoreStillOpensAndDrains(t *testing.T) {
	dir, legacy := checkedCoreOnlyStore(t)
	drainEmptyStore(t, dir, legacy)
	assertLegacyInitMatchesFresh(t, dir, legacy)
}

func TestDefinitionLegacyDefault(t *testing.T) {
	dir, path, got := legacyDefaultDefinition(t)
	drainEmptyStore(t, dir, path)
	if after := readDefinitionFace(t, path); after != got {
		t.Fatalf("drain changed definition: %+v", after)
	}
}

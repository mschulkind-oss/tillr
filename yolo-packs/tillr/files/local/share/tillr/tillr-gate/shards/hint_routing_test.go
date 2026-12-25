package shards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// The suite check's hint names a package by module-relative directory or by import path.
func TestShardsPriorityUnitPackageForms(t *testing.T) {
	mod := writePriorityTestModule(t, map[string]string{
		"internal/cli/cli_test.go": "package cli\nimport \"testing\"\nfunc TestSlow(t *testing.T) {}\nfunc TestBroken(t *testing.T) {}\n",
	})
	durations := map[string]map[string]float64{"example.com/prio/internal/cli": {"TestSlow": 100, "TestBroken": 0.1}}
	for _, unit := range []string{"internal/cli:TestBroken", "example.com/prio/internal/cli:TestBroken"} {
		t.Run(unit, func(t *testing.T) {
			raw, err := json.Marshal([]string{unit})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "units.json")
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv(PriorityUnitsEnv, path)
			var mu sync.Mutex
			var shardZero []string
			if _, err := RunUncached(mod, 2, durations, t.TempDir(), "0", RunOptions{
				runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
					mu.Lock()
					defer mu.Unlock()
					if index == 0 {
						shardZero = slices.Clone(names)
					}
					return []TestEvent{{Action: goTestActionPass, Package: pkg}}, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
			if len(shardZero) == 0 || shardZero[0] != "TestBroken" {
				t.Fatalf("shard 0 = %v, want TestBroken first", shardZero)
			}
		})
	}
}

func TestStrippedOuterEnvCoversGateHints(t *testing.T) {
	for _, name := range []string{FailFastEnv, PriorityUnitsEnv, "TILLR_GATE_HINT_CHECKS", "TILLR_GATE_PRIORITY_UNITS_BY_CHECK"} {
		if !slices.Contains(StrippedOuterEnv, name) {
			t.Errorf("StrippedOuterEnv lacks %s", name)
		}
	}
}

package goaffected_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func runShardSizingCase(
	t *testing.T,
	importPath string,
	testCount int,
	selectedTests []string,
	durations map[string]map[string]float64,
) []string {
	t.Helper()

	tmp := t.TempDir()
	repo := filepath.Join(tmp, "repo")
	mod := filepath.Join(repo, "tools", "example")
	if err := os.MkdirAll(mod, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte(fmt.Sprintf("module %s\n\ngo 1.22\n", importPath)), 0o644); err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	src.WriteString("package example\nimport \"testing\"\n")
	for i := 0; i < testCount; i++ {
		fmt.Fprintf(&src, "func TestCase%03d(t *testing.T) {}\n", i)
	}
	if err := os.WriteFile(filepath.Join(mod, "a_test.go"), []byte(src.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if durations == nil {
		durations = map[string]map[string]float64{}
	}
	rawDur, err := json.Marshal(durations)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "go-test-durations.json"), rawDur, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("YOLO_DURABLE_DIR", filepath.Join(tmp, "durable"))

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{
			{
				Module:        "tools/example",
				ImportPath:    importPath,
				DirRel:        "tools/example",
				TestFiles:     []string{"a_test.go"},
				Reason:        "import",
				SelectedTests: selectedTests,
			},
		},
	}

	var mu sync.Mutex
	var patterns []string
	rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
		DisableProgress: true,
		RunCommand: func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error) {
			pat := ""
			for i := 0; i+1 < len(cmd); i++ {
				if cmd[i] == "-run" {
					pat = cmd[i+1]
					break
				}
			}
			mu.Lock()
			patterns = append(patterns, pat)
			mu.Unlock()
			return 0, fmt.Sprintf("{\"Action\":\"pass\",\"Package\":%q}\n", importPath), nil
		},
	})
	if err != nil {
		t.Fatalf("RunSelectedTests: %v", err)
	}
	if rc != 0 {
		t.Fatalf("rc=%d, want 0:\n%s", rc, out)
	}
	return patterns
}

func clampToMaxShards(want int) int {
	maxShards := goaffected.MaxShards(0)
	if want > maxShards {
		return maxShards
	}
	return want
}

func TestShardSizingUnrecordedSmallPackage(t *testing.T) {
	cases := []struct {
		name        string
		testCount   int
		wantInvokes int
		wantSharded bool
	}{
		{name: "24 tests stays unsharded", testCount: 24, wantInvokes: 1, wantSharded: false},
		{name: "25 tests shards to 2", testCount: 25, wantInvokes: clampToMaxShards(2), wantSharded: true},
		{name: "51 tests shards to 3", testCount: 51, wantInvokes: clampToMaxShards(3), wantSharded: true},
		{name: "92 tests shards to 4", testCount: 92, wantInvokes: clampToMaxShards(4), wantSharded: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			patterns := runShardSizingCase(t, "example.com/unrecorded", tc.testCount, nil, nil)
			if len(patterns) != tc.wantInvokes {
				t.Fatalf("got %d invocations, want %d (patterns=%v)", len(patterns), tc.wantInvokes, patterns)
			}
			if tc.wantSharded {
				for i, p := range patterns {
					if p == "" {
						t.Fatalf("shard %d missing -run pattern", i)
					}
				}
			} else if patterns[0] != "" {
				t.Fatalf("expected unsharded run without -run pattern, got %q", patterns[0])
			}
		})
	}
}

func TestShardSizingRecordedHeavySmallPackages(t *testing.T) {
	t.Run("goaffected heavy package", func(t *testing.T) {
		pkg := "github.com/mschulkind-oss/tillr-gate/goaffected"
		durs := make(map[string]float64, 92)
		for i := 0; i < 92; i++ {
			durs[fmt.Sprintf("TestCase%03d", i)] = 1.9 // 174.8s -> ceil(174.8/25) = 7
		}
		patterns := runShardSizingCase(t, pkg, 92, nil, map[string]map[string]float64{pkg: durs})
		want := clampToMaxShards(7)
		if len(patterns) != want {
			t.Fatalf("got %d shards, want %d", len(patterns), want)
		}
	})

	t.Run("forkgate heavy package", func(t *testing.T) {
		pkg := "github.com/mschulkind-oss/tillr-drain/forkgate"
		durs := make(map[string]float64, 19)
		for i := 0; i < 19; i++ {
			durs[fmt.Sprintf("TestCase%03d", i)] = 3.6 // 68.4s -> ceil(68.4/25) = 3
		}
		patterns := runShardSizingCase(t, pkg, 19, nil, map[string]map[string]float64{pkg: durs})
		want := clampToMaxShards(3)
		if len(patterns) != want {
			t.Fatalf("got %d shards, want %d", len(patterns), want)
		}
	})

	t.Run("tillr-view build_tests narrowed subset", func(t *testing.T) {
		pkg := "github.com/mschulkind-oss/tillr-view"
		durs := make(map[string]float64, 60)
		selected := make([]string, 0, 20)
		for i := 0; i < 60; i++ {
			name := fmt.Sprintf("TestCase%03d", i)
			if i < 20 {
				durs[name] = 4.3 // 86.0s -> ceil(86.0/25) = 4
				selected = append(selected, name)
			} else {
				durs[name] = 0.05
			}
		}
		patterns := runShardSizingCase(t, pkg, 60, selected, map[string]map[string]float64{pkg: durs})
		want := clampToMaxShards(4)
		if len(patterns) != want {
			t.Fatalf("got %d shards, want %d", len(patterns), want)
		}
	})
}

func TestShardSizingRecordedLargeFastPackages(t *testing.T) {
	t.Run("120 fast tests under threshold stays unsharded", func(t *testing.T) {
		pkg := "example.com/large-fast"
		durs := make(map[string]float64, 120)
		for i := 0; i < 120; i++ {
			durs[fmt.Sprintf("TestCase%03d", i)] = 0.05 // 6.0s < 25.0s -> 1 unsharded invocation
		}
		patterns := runShardSizingCase(t, pkg, 120, nil, map[string]map[string]float64{pkg: durs})
		if len(patterns) != 1 {
			t.Fatalf("got %d invocations, want 1 unsharded invocation", len(patterns))
		}
		if patterns[0] != "" {
			t.Fatalf("expected unsharded run without -run pattern, got %q", patterns[0])
		}
	})

	t.Run("120 moderate tests sizes by duration instead of MinShards", func(t *testing.T) {
		pkg := "example.com/large-moderate"
		durs := make(map[string]float64, 120)
		for i := 0; i < 120; i++ {
			durs[fmt.Sprintf("TestCase%03d", i)] = 0.5 // 60.0s -> ceil(60/25) = 3, not MinShards=6
		}
		patterns := runShardSizingCase(t, pkg, 120, nil, map[string]map[string]float64{pkg: durs})
		want := clampToMaxShards(3)
		if len(patterns) != want {
			t.Fatalf("got %d shards, want %d", len(patterns), want)
		}
	})

	t.Run("120 unrecorded tests still uses MinShards fallback", func(t *testing.T) {
		pkg := "example.com/large-unrecorded"
		patterns := runShardSizingCase(t, pkg, 120, nil, nil)
		want := clampToMaxShards(goaffected.MinShards)
		if len(patterns) != want {
			t.Fatalf("got %d shards, want %d", len(patterns), want)
		}
	})

	t.Run("heavy recorded package scales past MaxShards to 25s buckets", func(t *testing.T) {
		pkg := "example.com/very-heavy"
		durs := make(map[string]float64, 50)
		for i := 0; i < 50; i++ {
			durs[fmt.Sprintf("TestCase%03d", i)] = 10.0 // 500.0s -> ceil(500/25) = 20 shards
		}
		patterns := runShardSizingCase(t, pkg, 50, nil, map[string]map[string]float64{pkg: durs})
		if len(patterns) != 20 {
			t.Fatalf("got %d shards, want 20", len(patterns))
		}
	})
}

package gatespans

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr/settings"
)

func TestReadDisabledFailuresBoundsPerTestAndPerCheckOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "disabled.json")

	// First test exceeds both MaxOutputLines (40) and MaxOutputBytes (3000).
	var longLines []string
	for i := 0; i < mechanicjob.MaxOutputLines+15; i++ {
		longLines = append(longLines, fmt.Sprintf("line %02d: %s", i, strings.Repeat("x", 90)))
	}
	input := []heavy.DisabledTest{
		{
			Selector:  "pkg/a:TestLong",
			FirstLine: "--- FAIL: TestLong",
			Output:    strings.Join(longLines, "\n"),
		},
	}

	// Add enough tests with ~2500 bytes each to exceed MaxTextBytes (30000) in total.
	mediumOutput := strings.Repeat("m", 2500)
	for i := 0; i < 15; i++ {
		input = append(input, heavy.DisabledTest{
			Selector:  fmt.Sprintf("pkg/b:TestCap%02d", i),
			FirstLine: fmt.Sprintf("--- FAIL: TestCap%02d", i),
			Output:    mediumOutput,
		})
	}

	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}

	got := readDisabledFailures(path)
	if len(got) != len(input) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(input))
	}

	if !strings.Contains(got[0].Output, "output cut") {
		t.Fatalf("expected long test output to be cut, got len=%d", len(got[0].Output))
	}
	if len(got[0].Output) > mechanicjob.MaxOutputBytes+len("\n... output cut") {
		t.Fatalf("long test output exceeded per-test byte bound: %d", len(got[0].Output))
	}

	totalOutputBytes := 0
	blanked := 0
	for i, item := range got {
		if item.Selector != input[i].Selector {
			t.Fatalf("item %d selector = %q, want %q", i, item.Selector, input[i].Selector)
		}
		if item.FirstLine != input[i].FirstLine {
			t.Fatalf("item %d first_line = %q, want %q", i, item.FirstLine, input[i].FirstLine)
		}
		totalOutputBytes += len(item.Output)
		if item.Output == "" {
			blanked++
		}
	}
	if totalOutputBytes > mechanicjob.MaxTextBytes {
		t.Fatalf("total output bytes = %d, want <= %d", totalOutputBytes, mechanicjob.MaxTextBytes)
	}
	if blanked == 0 {
		t.Fatalf("expected later tests past %d bytes to have empty Output, got 0 blanked", mechanicjob.MaxTextBytes)
	}
	if got[len(got)-1].Output != "" {
		t.Fatalf("expected last test to have empty Output once cap reached, got len=%d", len(got[len(got)-1].Output))
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed after reading, stat err = %v", path, err)
	}
}

func TestDecodeHeavyVerdictPreservesCPU(t *testing.T) {
	t.Parallel()
	raw := []byte(`{
		"kind": "gate.verdict",
		"payload": {
			"checks": [
				{
					"check_id": "go-test-tillr",
					"result": "pass",
					"duration_ms": 1200,
					"cpu_time_ms": 850,
					"cpu_source": "kernel task-clock counter"
				},
				{
					"check_id": "go-vet",
					"result": "pass",
					"duration_ms": 300,
					"cpu_time_ms": 210,
					"cpu_source": "cgroup v2 cpu.stat"
				}
			]
		}
	}`)
	checks, err := DecodeHeavyVerdict(raw)
	if err != nil {
		t.Fatalf("DecodeHeavyVerdict: %v", err)
	}
	if len(checks) != 2 {
		t.Fatalf("len(checks) = %d, want 2", len(checks))
	}
	if checks[0].CheckID != "go-test-tillr" || checks[0].CPUTimeMS != 850 || checks[0].CPUSource != "kernel task-clock counter" {
		t.Fatalf("checks[0] = %+v", checks[0])
	}
	if checks[1].CheckID != "go-vet" || checks[1].CPUTimeMS != 210 || checks[1].CPUSource != "cgroup v2 cpu.stat" {
		t.Fatalf("checks[1] = %+v", checks[1])
	}
}

func TestCheckScopeDeclarations(t *testing.T) {
	dir := t.TempDir()
	checks := filepath.Join(dir, filepath.FromSlash(settings.DefaultChecksDir))
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"suite-a": "tree", "suite-b": "change"} {
		raw := `{"id":"` + id + `","scope":"` + scope + `","tier":"heavy","reads":["pkg/"]}`
		if err := os.WriteFile(filepath.Join(checks, id+".json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := CheckScopeDeclarations(dir)
	want := []CheckScopeDeclaration{
		{ID: "suite-a", Scope: "tree", Tier: "heavy", Reads: []string{"pkg/"}},
		{ID: "suite-b", Scope: "change", Tier: "heavy", Reads: []string{"pkg/"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("CheckScopeDeclarations = %+v, %v; want %+v", got, err, want)
	}
}

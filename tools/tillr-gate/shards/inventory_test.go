package shards

import (
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRunCLIExportsShardInventoryOnFailure(t *testing.T) {
	for _, mode := range []string{"uncached", "cached"} {
		t.Run(mode, func(t *testing.T) {
			root := requireTempDir(t)
			for name, content := range map[string]string{
				"go.mod":         "module fixture\n\ngo 1.23\n",
				"durations.json": "{}",
				"fixture_test.go": `package fixture
import ("testing"; "time")
func TestAComplete(*testing.T) {}
func TestBFail(t *testing.T) { t.Error("failed") }
func TestCSkip(t *testing.T) { t.Skip("skipped") }
func TestDTimeout(*testing.T) { time.Sleep(time.Hour) }
func TestENeverStarted(*testing.T) {}
`,
			} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			dest := filepath.Join(root, "inventory.jsonl")
			args := []string{root, "-k", "1", "--durations", filepath.Join(root, "durations.json"), "--timeout", "1s", "--scratch", filepath.Join(root, "scratch")}
			if mode == "cached" {
				args = append(args, "--cache")
			}
			code, stdout, stderr := runCLIInSubprocess(t, args, map[string]string{InventoryOutEnv: dest, FailFastEnv: "1", "GOWORK": "off"}, root)
			if code != 1 {
				t.Fatalf("exit %d, want 1:\n%s\n%s", code, stdout, stderr)
			}
			f, err := os.Open(dest)
			if err != nil {
				t.Fatalf("missing inventory: %v\n%s", err, stderr)
			}
			defer f.Close()
			dec := json.NewDecoder(f)
			var records []InventoryRecord
			for {
				var r InventoryRecord
				if err := dec.Decode(&r); err == io.EOF {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				records = append(records, r)
			}
			if len(records) != 3 || records[0].Kind != "assignment" || records[1].Kind != "result" || records[2].Kind != "end" {
				t.Fatalf("invalid inventory: %+v", records)
			}
			wantNames := []string{"TestAComplete", "TestBFail", "TestCSkip", "TestDTimeout", "TestENeverStarted"}
			if !reflect.DeepEqual(records[0].Assigned, wantNames) {
				t.Fatalf("assignments: %v, want %v", records[0].Assigned, wantNames)
			}
			got := map[string]string{}
			for _, test := range records[1].Tests {
				got[test.Name] = test.Outcome
			}
			want := map[string]string{"TestAComplete": "pass", "TestBFail": "fail", "TestCSkip": "skip", "TestDTimeout": "timeout", "TestENeverStarted": "unexecuted"}
			if !maps.Equal(want, got) || records[1].Diagnosis != "" {
				t.Fatalf("outcomes = %v, diagnosis %q; want %v\n%s", got, records[1].Diagnosis, want, stderr)
			}
		})
	}
}

func TestWriteShardInventoryCachedPassVsUncachedUnknown(t *testing.T) {
	dir := requireTempDir(t)
	cachedPath := filepath.Join(dir, "cached.jsonl")
	cf := openInventory(cachedPath)
	writeShardInventory(cf, "example.com/pkg", 0, []string{"TestA", "TestB"}, []TestEvent{{Action: goTestActionPass, Package: "example.com/pkg"}}, nil, true)
	endInventory(cf)

	uncachedPath := filepath.Join(dir, "uncached.jsonl")
	uf := openInventory(uncachedPath)
	writeShardInventory(uf, "example.com/pkg", 0, []string{"TestA", "TestB"}, []TestEvent{{Action: goTestActionPass, Package: "example.com/pkg"}}, nil, false)
	endInventory(uf)

	readOutcomes := func(path string) map[string]string {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var r InventoryRecord
		if err := json.NewDecoder(f).Decode(&r); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, test := range r.Tests {
			got[test.Name] = test.Outcome
		}
		return got
	}
	wantCached := map[string]string{"TestA": "pass", "TestB": "pass"}
	if got := readOutcomes(cachedPath); !maps.Equal(wantCached, got) {
		t.Fatalf("cached hit outcomes = %v, want %v", got, wantCached)
	}
	wantUncached := map[string]string{"TestA": "unknown", "TestB": "unknown"}
	if got := readOutcomes(uncachedPath); !maps.Equal(wantUncached, got) {
		t.Fatalf("uncached missing-event outcomes = %v, want %v", got, wantUncached)
	}
}

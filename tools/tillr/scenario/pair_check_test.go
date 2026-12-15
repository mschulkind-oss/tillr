package scenario_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/testbin"
)

// TestPairCheckNonGit runs all controls in one disposable store. Both commands
// succeed even when evidence is missing or conflicting. Only the hook judges it.
func TestPairCheckNonGit(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	fixture := testbin.New("pair-check", ".", "./testdata/pair-check")
	t.Cleanup(fixture.Cleanup)
	binary := fixture.Path(t)
	base := t.TempDir()
	root := filepath.Join(base, "project")
	config := filepath.Join(root, "config", "tillr")
	db := filepath.Join(root, ".tillr", "state.db")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		check(err)
		return b
	}
	write := func(path string, value any) {
		t.Helper()
		b, err := json.Marshal(value)
		check(err)
		check(os.WriteFile(path, b, 0600))
	}

	check(os.MkdirAll(filepath.Join(config, "workflows"), 0700))
	src := "testdata/pair-check"
	check(os.WriteFile(filepath.Join(root, "brief.md"), read(src+"/brief.md"), 0600))
	check(os.WriteFile(filepath.Join(config, "workflows", "pair@v1.json"), read(src+"/pair@v1.json"), 0600))
	var charter map[string]any
	check(json.Unmarshal(read(src+"/charter.json"), &charter))
	charter["hooks"].(map[string]any)["argv"] = []string{binary}
	write(filepath.Join(root, "charter.json"), charter)
	commands := map[string]any{}
	for _, node := range []string{"left", "right"} {
		commands[node] = map[string]any{"argv": []string{binary, node}, "flags": map[string]any{}}
	}
	write(filepath.Join(config, "commands.json"), commands)

	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	cli := func(args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, filepath.Join(sharedBinDir, "tillr"), args...)
		cmd.Dir = root
		cmd.Env = []string{"PATH=" + sharedBinDir + ":/usr/bin:/bin", "HOME=" + base, "TMPDIR=" + base, "GIT_CEILING_DIRECTORIES=" + base}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tillr %v: %v\n%s", args, err, out)
		}
		return out
	}
	cli("watch", "lint", ".", "--charter", "charter.json", "--workflows", "config/tillr/workflows")
	cli("store", "init", "--store", db, "--definition", "charter.json")
	cases := []struct {
		item, state, verdict               string
		count, redeliveryUnits, duplicates int
	}{
		{"pair-full", "compared", "done", 2, 0, 0},
		{"pair-missing", "inconclusive", "not-done", 1, 0, 0},
		{"pair-duplicate", "compared", "done", 2, 5, 1},
		{"pair-conflict", "inconclusive", "not-done", 2, 41, 0},
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, tc := range cases {
		path := filepath.Join(root, tc.item+".json")
		write(path, map[string]any{
			"record_version": 1, "kind": "item.record", "id": "item-" + tc.item, "created_at": now,
			"producer": map[string]string{"system": "tillr", "utility": "cli", "version": "0.1.0"},
			"payload": map[string]any{"item_id": tc.item, "title": "Compare synthetic sums " + tc.item, "state": "queued",
				"workflow": "pair@v1", "criteria": charter["default_criteria"]},
		})
		cli("item", "apply", "--store", db, "--input", path, "--now", now)
	}
	loop := []string{"drain", "loop", "--root", root, "--store", db,
		"--brief-template", filepath.Join(root, "brief.md"), "--lanes", "1", "--exit-when-drained", "--no-notify",
		"--fallback-poll", "1s", "--default-node-timeout", "10s"}
	cli(append(loop, "--check")...)
	cli(loop...)

	export := filepath.Join(base, "events.json")
	cli("store", "events", "--store", db, "--since", "0", "--output", export)
	type payload struct {
		Item                                  string `json:"item_id"`
		Run                                   string `json:"run_id"`
		Attempt                               int
		Exit                                  *int   `json:"exit_code"`
		By                                    string `json:"lifecycle_by"`
		Via                                   string `json:"resolves_via"`
		Node, Backend, State, Verdict, Reason string
		Evidence                              []string
		Criteria                              []struct{ State string }
	}
	var events []struct {
		Kind    string
		Payload payload
	}
	check(json.Unmarshal(read(export), &events))
	for _, tc := range cases {
		want := []string{"run.allocate", "run.finish", "run.allocate", "run.finish", "item.verdict", "item.update"}
		var kinds []string
		var got []payload
		for _, e := range events {
			if e.Payload.Item == tc.item && slices.Contains(want, e.Kind) {
				kinds = append(kinds, e.Kind)
				got = append(got, e.Payload)
			}
		}
		if !slices.Equal(kinds, want) {
			t.Fatalf("%s: events %v, want %v", tc.item, kinds, want)
		}
		if got[0].Attempt != 1 || got[2].Attempt != 1 {
			t.Fatalf("%s: expected one attempt, got %d and %d", tc.item, got[0].Attempt, got[2].Attempt)
		}
		if got[0].Run == got[2].Run {
			t.Fatalf("%s: both arms allocated run %s", tc.item, got[0].Run)
		}

		type receipt struct {
			Item, Node, Run string
			Values          []int
			Sum, Units      int
		}
		var receipts []receipt
		for i, arm := range []struct {
			node   string
			values []int
			units  int
		}{
			{"left", []int{1, 4}, 7}, {"right", []int{2, 3}, 5},
		} {
			node := arm.node
			a, f := got[2*i], got[2*i+1]
			if a.Node != node || a.Run == "" || a.Run != f.Run || f.Node != node ||
				f.Backend != "command" || f.State != "exited" || f.Exit == nil || *f.Exit != 0 {
				t.Fatalf("%s: expected successful %s command: %+v %+v", tc.item, node, a, f)
			}
			out := filepath.Join(root, ".tillr", "loop", a.Run, "artifacts")
			expected := receipt{tc.item, node, a.Run, arm.values, 5, arm.units}
			var executed receipt
			check(json.Unmarshal(read(filepath.Join(out, "execution.json")), &executed))
			if !reflect.DeepEqual(executed, expected) {
				t.Fatalf("execution %+v, want %+v", executed, expected)
			}
			path := filepath.Join(out, "receipt.json")
			if i < tc.count {
				var r receipt
				check(json.Unmarshal(read(path), &r))
				receipts = append(receipts, r)
				if !reflect.DeepEqual(r, expected) {
					t.Fatalf("receipt %+v, want %+v", r, expected)
				}
			} else if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("expected absent %s, got %v", path, err)
			}
			path = filepath.Join(out, "redelivery.json")
			if node == "right" && tc.redeliveryUnits != 0 {
				var redelivery receipt
				check(json.Unmarshal(read(path), &redelivery))
				expected.Units = tc.redeliveryUnits
				if !reflect.DeepEqual(redelivery, expected) {
					t.Fatalf("redelivery %+v, want %+v", redelivery, expected)
				}
			} else if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("expected absent %s, got %v", path, err)
			}
		}

		via := fmt.Sprintf("doc:.tillr/%s/decision.json", tc.item)
		if got[4].Verdict != tc.verdict || !slices.Equal(got[4].Evidence, []string{via}) {
			t.Fatalf("%s verdict: %+v", tc.item, got[4])
		}
		if tc.item == "pair-conflict" && got[4].Reason != "Conflicting receipt" {
			t.Fatalf("%s verdict reason: %q", tc.item, got[4].Reason)
		}
		var shown struct{ Payload payload }
		check(json.Unmarshal(cli("item", "show", "--store", db, "--item", tc.item), &shown))
		for _, p := range []payload{got[5], shown.Payload} {
			if p.State != tc.state || p.By != "definition:pair-check" || p.Via != via || len(p.Criteria) != 1 || p.Criteria[0].State != tc.verdict {
				t.Fatalf("%s completion: %+v", tc.item, p)
			}
		}
		dir := filepath.Join(root, ".tillr", tc.item)
		var decision struct {
			State      string
			Receipts   []receipt
			Duplicates int
		}
		check(json.Unmarshal(read(filepath.Join(dir, "decision.json")), &decision))
		if decision.State != tc.state || decision.Duplicates != tc.duplicates || !reflect.DeepEqual(decision.Receipts, receipts) {
			t.Fatalf("%s decision: %+v", tc.item, decision)
		}
		path := filepath.Join(dir, "comparison.json")
		if tc.state == "compared" {
			var comparison []receipt
			check(json.Unmarshal(read(path), &comparison))
			if !reflect.DeepEqual(comparison, receipts) {
				t.Fatalf("comparison: %+v", comparison)
			}
		} else if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected absent %s, got %v", path, err)
		}
	}
}

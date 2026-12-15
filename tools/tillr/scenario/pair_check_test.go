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

// TestPairCheckNonGit distinguishes missing or conflicting evidence (judged by
// the hook) from a command fault (held by the drain until an authorized retry).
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
	repaired := filepath.Join(base, "tool-repaired")
	commands := map[string]any{}
	for _, node := range []string{"left", "right"} {
		argv := []string{binary, node}
		if node == "left" {
			argv = append(argv, repaired)
		}
		commands[node] = map[string]any{"argv": argv, "flags": map[string]any{}}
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
		{"pair-retry", "compared", "done", 2, 0, 0},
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

	type payload struct {
		Item        string `json:"item_id"`
		Run         string `json:"run_id"`
		SpendStatus string `json:"spend_status"`
		Usage       struct {
			CostUSD *float64 `json:"cost_usd"`
		}
		Attempt                               int
		Exit                                  *int   `json:"exit_code"`
		By                                    string `json:"lifecycle_by"`
		Via                                   string `json:"resolves_via"`
		Node, Backend, State, Verdict, Reason string
		Evidence                              []string
		Criteria                              []struct{ State string }
	}
	type receipt struct {
		Item, Node, Run string
		Values          []int
		Sum, Units      int
	}
	type event struct {
		Kind    string
		Payload payload
	}
	snapshot := func(name string) []event {
		t.Helper()
		export := filepath.Join(base, name+".json")
		cli("store", "events", "--store", db, "--since", "0", "--output", export)
		var events []event
		check(json.Unmarshal(read(export), &events))
		return events
	}
	pairKinds := []string{"run.allocate", "run.finish", "run.allocate", "run.finish", "item.verdict", "item.update"}
	itemEvents := func(events []event, item string, want []string) []payload {
		t.Helper()
		var kinds []string
		var got []payload
		for _, e := range events {
			if e.Payload.Item == item && slices.Contains(pairKinds, e.Kind) {
				kinds = append(kinds, e.Kind)
				got = append(got, e.Payload)
			}
		}
		if !slices.Equal(kinds, want) {
			t.Fatalf("%s: events %v, want %v", item, kinds, want)
		}
		return got
	}
	checkCommand := func(a, f payload, node string, attempt, exit int) {
		t.Helper()
		if a.Attempt != attempt || a.Node != node || a.Run == "" || a.Run != f.Run || f.Node != node ||
			f.Backend != "command" || f.State != "exited" || f.Exit == nil || *f.Exit != exit ||
			f.SpendStatus != "not-applicable" || f.Usage.CostUSD != nil {
			t.Fatalf("%s: expected %s attempt %d exit %d without native spend: %+v %+v", a.Item, node, attempt, exit, a, f)
		}
	}

	// The failed command leaves convincing evidence, but no right allocation,
	// verdict or state move may precede the operator's authorization.
	const retryItem = "pair-retry"
	before := itemEvents(snapshot("before"), retryItem, pairKinds[:2])
	checkCommand(before[0], before[1], "left", 1, 17)
	failedRun := before[1].Run
	failedDir := filepath.Join(root, ".tillr", "loop", failedRun, "artifacts")
	failedEvidence := func() receipt {
		t.Helper()
		want := receipt{retryItem, "left", failedRun, []int{1, 4}, 5, 13}
		var execution, raw receipt
		check(json.Unmarshal(read(filepath.Join(failedDir, "execution.json")), &execution))
		check(json.Unmarshal(read(filepath.Join(failedDir, "receipt.json")), &raw))
		if !reflect.DeepEqual(execution, want) || !reflect.DeepEqual(raw, want) {
			t.Fatalf("failed execution %+v receipt %+v, want %+v", execution, raw, want)
		}
		return execution
	}
	failedEvidence()
	var held struct {
		Item                    string `json:"item_id"`
		State, Position, Reason string
	}
	check(json.Unmarshal(cli("drain", "why", retryItem, "--store", db, "--root", root, "--json"), &held))
	if held.Item != retryItem || held.State != "queued" || held.Position != "held" || held.Reason != "command-fault" {
		t.Fatalf("expected queued command fault: %+v", held)
	}
	var retry struct {
		Payload struct {
			Item       string `json:"item_id"`
			Supersedes string `json:"supersedes_run_id"`
		}
	}
	check(json.Unmarshal(cli("drain", "retry", "--root", root, "--store", db, "--item", retryItem, "--run", failedRun, "--by", "fixture", "--why", "Restore synthetic tool"), &retry))
	if retry.Payload.Item != retryItem || retry.Payload.Supersedes != failedRun {
		t.Fatalf("retry does not supersede %s: %+v", failedRun, retry)
	}
	check(os.WriteFile(repaired, nil, 0600))
	cli(loop...)

	events := snapshot("after")
	for _, tc := range cases {
		want := pairKinds
		if tc.item == retryItem {
			want = append([]string{"run.allocate", "run.finish"}, pairKinds...)
		}
		got := itemEvents(events, tc.item, want)
		attempt, attemptedUnits := 1, 0
		if tc.item == retryItem {
			if !reflect.DeepEqual(got[:2], before) || got[2].Run == failedRun || got[4].Run == failedRun {
				t.Fatalf("retry changed or reused failed run %s: %+v", failedRun, got)
			}
			attemptedUnits = failedEvidence().Units
			attempt = 2
			got = got[2:]
		}
		if got[0].Run == got[2].Run {
			t.Fatalf("%s: both arms allocated run %s", tc.item, got[0].Run)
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
			checkCommand(a, f, node, attempt, 0)
			out := filepath.Join(root, ".tillr", "loop", a.Run, "artifacts")
			expected := receipt{tc.item, node, a.Run, arm.values, 5, arm.units}
			var executed receipt
			check(json.Unmarshal(read(filepath.Join(out, "execution.json")), &executed))
			if !reflect.DeepEqual(executed, expected) {
				t.Fatalf("execution %+v, want %+v", executed, expected)
			}
			attemptedUnits += executed.Units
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
			if tc.item == retryItem {
				selectedUnits := comparison[0].Units + comparison[1].Units
				if attemptedUnits != 25 || selectedUnits != 12 {
					t.Fatalf("synthetic units: attempted %d, selected %d; want 25 and 12", attemptedUnits, selectedUnits)
				}
			}
		} else if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected absent %s, got %v", path, err)
		}
	}
}

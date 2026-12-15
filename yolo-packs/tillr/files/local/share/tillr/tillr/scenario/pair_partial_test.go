package scenario_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestPairCheckPartialPublication exercises cooperative repair, not atomic
// visibility or exactly-once delivery. The hook exits; the drain stays alive
// to record the fault. Clearing it permits both commands to execute again.
func TestPairCheckPartialPublication(t *testing.T) {
	t.Parallel()
	const item = "pair-partial"
	p := newPairProject(t, item)
	loop := append(p.loop, "--exit-on-stalled")
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(sharedBinDir, "tillr-drain"), loop[1:]...)
	cmd.Dir, cmd.Env = p.root, p.env
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || !bytes.Contains(out, []byte("queue-stalled")) {
		t.Fatalf("expected stalled drain: %v\n%s", err, out)
	}
	history := func(phase string, want []string) []pairEvent {
		t.Helper()
		var kinds []string
		var rows []pairEvent
		for _, e := range p.snapshot(t, phase) {
			switch e.Kind {
			case "run.allocate", "run.finish", "drain.item-fault", "drain.item-fault-cleared", "item.verdict", "item.update":
				if e.Payload.Item != item {
					t.Fatalf("unexpected %s: %+v", e.Kind, e.Payload)
				}
				kinds = append(kinds, e.Kind)
				rows = append(rows, e)
			}
		}
		if !slices.Equal(kinds, want) {
			t.Fatalf("%s: events %v, want %v", phase, kinds, want)
		}
		return rows
	}
	show := func() pairPayload {
		t.Helper()
		var shown struct{ Payload pairPayload }
		p.check(json.Unmarshal(p.cli("item", "show", "--store", p.db, "--item", item), &shown))
		return shown.Payload
	}
	absent := func(path string) {
		t.Helper()
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("expected absent %s, got %v", path, err)
		}
	}
	// Check both executions, including the arm that deliberately omits its receipt.
	checkPair := func(rows []pairEvent, attempt int) []byte {
		t.Helper()
		var left []byte
		for i, want := range []pairReceipt{
			{item, "left", rows[0].Payload.Run, []int{1, 4}, 5, 7},
			{item, "right", rows[2].Payload.Run, []int{2, 3}, 5, 5},
		} {
			a, f := rows[2*i].Payload, rows[2*i+1].Payload
			if a.Attempt != attempt || a.Node != want.Node || a.Run == "" || f.Run != a.Run || f.Node != a.Node || f.State != "exited" || f.Backend != "command" || f.Exit == nil || *f.Exit != 0 {
				t.Fatalf("attempt %d: %+v %+v", attempt, a, f)
			}
			dir := filepath.Join(p.root, ".tillr", "loop", a.Run, "artifacts")
			execution := p.read(filepath.Join(dir, "execution.json"))
			var got pairReceipt
			p.check(json.Unmarshal(execution, &got))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("execution %+v, want %+v", got, want)
			}
			path := filepath.Join(dir, "receipt.json")
			if i == 0 {
				left = p.read(path)
				if !bytes.Equal(left, execution) {
					t.Fatalf("receipt differs from execution for %s", a.Run)
				}
			} else {
				absent(path)
			}
		}
		return left
	}
	arms := []string{"run.allocate", "run.finish", "run.allocate", "run.finish"}
	prefix := append(arms, "drain.item-fault")
	before := history("fault", prefix)
	first := checkPair(before, 1)
	fault := before[4]
	if fault.Seq <= 0 || fault.Payload.Run != before[2].Payload.Run || fault.Payload.Reason != "complete-item-fault" || !strings.HasSuffix(fault.Payload.Detail, "exited 73") {
		t.Fatalf("unexpected fault: %+v", fault)
	}
	if s := show(); s.State != "queued" || len(s.Criteria) != 1 || s.Criteria[0].State != "" {
		t.Fatalf("premature completion: %+v", s)
	}
	dir := filepath.Join(p.root, ".tillr", item)
	manifest := filepath.Join(dir, "evidence-manifest.json")
	absent(manifest)
	absent(filepath.Join(dir, "verdict.json"))
	target := filepath.Join(dir, "report.md")
	file, err := os.Open(target)
	p.check(err)
	defer file.Close()
	original, err := file.Stat()
	p.check(err)
	report := p.read(target)
	caseID := fmt.Sprintf("%s:pair@v1:%x", item, sha256.Sum256([]byte(`{"left":[1,4],"omit":"right","right":[2,3]}`)))
	if string(report) != "# "+caseID+"\n\nLeft: 1 + 4 = 5. Right: missing receipt.\n\nc1: inconclusive (not-done).\n" {
		t.Fatalf("unexpected report: %s", report)
	}

	var clear struct {
		Cleared []struct {
			Fault int
			Run   string `json:"run_id"`
		}
	}
	p.check(json.Unmarshal(p.cli("drain", "clear-fault", "--store", p.db, "--item", item, "--fault", strconv.Itoa(fault.Seq), "--json"), &clear))
	if len(clear.Cleared) != 1 || clear.Cleared[0].Fault != fault.Seq || clear.Cleared[0].Run != fault.Payload.Run {
		t.Fatalf("unexpected cleared fault: %+v", clear)
	}
	p.cli(loop...)
	want := append(prefix, "drain.item-fault-cleared")
	want = append(want, arms...)
	after := history("repaired", append(want, "item.verdict", "item.update"))
	if !reflect.DeepEqual(after[:5], before) || after[5].Payload.Run != fault.Payload.Run || after[5].Payload.Reason != fault.Payload.Reason {
		t.Fatalf("unexpected clearance: %+v", after[:6])
	}
	if !bytes.Equal(checkPair(after, 1), first) {
		t.Fatal("first attempt receipt changed")
	}
	second := checkPair(after[6:], 2)
	runs := []string{after[0].Payload.Run, after[2].Payload.Run, after[6].Payload.Run, after[8].Payload.Run}
	slices.Sort(runs)
	if len(slices.Compact(runs)) != 4 {
		t.Fatalf("reused run: %v", runs)
	}
	current, err := os.Stat(target)
	p.check(err)
	if !os.SameFile(original, current) || !bytes.Equal(report, p.read(target)) {
		t.Fatal("repair replaced or changed the report")
	}
	var got map[string]any
	p.check(json.Unmarshal(p.read(manifest), &got))
	expected := map[string]any{
		"case": caseID, "report_sha256": fmt.Sprintf("%x", sha256.Sum256(report)),
		"runs":     map[string]any{"left": after[6].Payload.Run, "right": after[8].Payload.Run},
		"receipts": map[string]any{"left": fmt.Sprintf("%x", sha256.Sum256(second))},
		"missing":  []any{"right"}, "criterion": "c1", "verdict": "not-done", "state": "inconclusive",
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("manifest %+v, want %+v", got, expected)
	}
	via := "doc:.tillr/" + item + "/evidence-manifest.json"
	v := after[10].Payload
	var evidence []string
	p.check(json.Unmarshal(v.Evidence, &evidence))
	if v.Criterion != "c1" || v.Verdict != "not-done" || v.Reason != "Missing right receipt" || !slices.Equal(evidence, []string{via}) {
		t.Fatalf("unexpected verdict: %+v", v)
	}
	for _, s := range []pairPayload{after[11].Payload, show()} {
		if s.State != "inconclusive" || s.By != "definition:pair-check" || s.Via != via || len(s.Criteria) != 1 || s.Criteria[0].State != "not-done" {
			t.Fatalf("unexpected completion: %+v", s)
		}
	}
}

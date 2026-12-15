package scenario_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// TestPairCheckInputPolicy contrasts two successful commands with the
// command-fault hold in TestPairCheckNonGit. The charter hook judges the data.
func TestPairCheckInputPolicy(t *testing.T) {
	t.Parallel()
	cases := []struct {
		item, reason     string
		right, delivered []int
	}{
		{"pair-disagree", "Sums differ", []int{11, 7}, []int{11, 7}},
		{"pair-wrong-input", "Missing or mismatched receipt", []int{11, 6}, []int{10, 7}},
	}
	p := newPairProject(t, cases[0].item, cases[1].item)
	left := []int{8, 9}
	inputs := map[string][]byte{}
	for _, tc := range cases {
		dir := filepath.Join(p.root, ".tillr", tc.item)
		p.check(os.MkdirAll(dir, 0700))
		raw, err := json.Marshal(map[string]any{"item": tc.item, "left": left, "right": tc.right})
		p.check(err)
		p.check(os.WriteFile(filepath.Join(dir, "inputs.json"), raw, 0600))
		inputs[tc.item] = raw
	}
	p.cli(p.loop...)
	events := p.snapshot(t, "input-policy")
	for _, tc := range cases {
		var kinds []string
		var got []pairPayload
		for _, e := range events {
			if e.Payload.Item != tc.item {
				continue
			}
			switch e.Kind {
			case "run.allocate", "run.finish", "item.verdict", "item.update":
				kinds = append(kinds, e.Kind)
				got = append(got, e.Payload)
			}
		}
		if !slices.Equal(kinds, []string{"run.allocate", "run.finish", "run.allocate", "run.finish", "item.verdict", "item.update"}) || got[0].Run == got[2].Run {
			t.Fatalf("%s: expected two distinct runs then verdict and update: %v %+v", tc.item, kinds, got)
		}
		type inputReceipt struct {
			pairReceipt
			InputSHA256 string `json:"input_sha256"`
		}
		var accepted []inputReceipt
		for i, node := range []string{"left", "right"} {
			a, f := got[2*i], got[2*i+1]
			if a.Attempt != 1 || a.Node != node || a.Run == "" || a.Run != f.Run || f.Node != node ||
				f.Backend != "command" || f.State != "exited" || f.Exit == nil || *f.Exit != 0 ||
				f.SpendStatus != "not-applicable" || f.Usage.CostUSD != nil {
				t.Fatalf("%s %s: expected successful first attempt: %+v %+v", tc.item, node, a, f)
			}
			values, expected, units := left, left, 7
			if node == "right" {
				values, expected, units = tc.delivered, tc.right, 5
			}
			want := inputReceipt{
				pairReceipt: pairReceipt{tc.item, node, a.Run, values, values[0] + values[1], units},
				InputSHA256: fmt.Sprintf("%x", sha256.Sum256(inputs[tc.item])),
			}
			if want.Sum != expected[0]+expected[1] {
				t.Fatalf("%s: control must preserve the expected %s sum", tc.item, node)
			}
			out := filepath.Join(p.root, ".tillr", "loop", a.Run, "artifacts")
			for _, file := range []string{"execution.json", "receipt.json"} {
				var raw inputReceipt
				p.check(json.Unmarshal(p.read(filepath.Join(out, file)), &raw))
				if !reflect.DeepEqual(raw, want) {
					t.Fatalf("%s %s: got %+v, want %+v", tc.item, file, raw, want)
				}
			}
			if slices.Equal(values, expected) {
				accepted = append(accepted, want)
			}
		}
		dir := filepath.Join(p.root, ".tillr", tc.item)
		var decision struct {
			State    string
			Receipts []inputReceipt
		}
		p.check(json.Unmarshal(p.read(filepath.Join(dir, "decision.json")), &decision))
		if decision.State != "inconclusive" || !reflect.DeepEqual(decision.Receipts, accepted) {
			t.Fatalf("%s: decision %+v, want accepted receipts %+v", tc.item, decision, accepted)
		}
		if _, err := os.Stat(filepath.Join(dir, "comparison.json")); !os.IsNotExist(err) {
			t.Fatalf("%s: expected no comparison, got %v", tc.item, err)
		}
		via := "doc:.tillr/" + tc.item + "/decision.json"
		var evidence []string
		p.check(json.Unmarshal(got[4].Evidence, &evidence))
		if got[4].Verdict != "not-done" || got[4].Reason != tc.reason || !slices.Equal(evidence, []string{via}) {
			t.Fatalf("%s: verdict %+v", tc.item, got[4])
		}
		var shown struct{ Payload pairPayload }
		p.check(json.Unmarshal(p.cli("item", "show", "--store", p.db, "--item", tc.item), &shown))
		for _, item := range []pairPayload{got[5], shown.Payload} {
			if item.State != "inconclusive" || item.By != "definition:pair-check" || item.Via != via || len(item.Criteria) != 1 || item.Criteria[0].State != "not-done" {
				t.Fatalf("%s: completion %+v", tc.item, item)
			}
		}
		// A finished item can be held as not-ready, not as a command fault.
		var why struct {
			Item          string `json:"item_id"`
			State, Reason string
		}
		p.check(json.Unmarshal(p.cli("drain", "why", tc.item, "--store", p.db, "--root", p.root, "--json"), &why))
		if why.Item != tc.item || why.State != "inconclusive" || why.Reason == "" || why.Reason == "command-fault" {
			t.Fatalf("%s: unexpected drain explanation %+v", tc.item, why)
		}
	}
}

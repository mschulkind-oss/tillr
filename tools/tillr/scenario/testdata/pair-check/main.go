// Command pair-check is an offline consumer. Its hook, not Core, judges receipts.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"time"
)

type receipt struct {
	Item, Node, Run string
	Values          []int
	InputSHA256     string `json:"input_sha256,omitempty"`
	Sum             int
	Units           int // Synthetic fixture data, not Core spend.
}

var inputs = map[string][]int{"left": {1, 4}, "right": {2, 3}}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func write(path string, value any) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	check(err)
	check(json.NewEncoder(f).Encode(value))
	check(f.Close())
}

func main() {
	switch os.Args[1] {
	case "describe":
		fmt.Println(`{"hooks":{"complete-item":["--item","--run","--store","--root","--artifact-dir"]}}`)
	case "left", "right":
		node := os.Getenv("TILLR_NODE_ID")
		out := os.Getenv("TILLR_OUTPUTS_DIR")
		if node != os.Args[1] || out == "" {
			log.Fatal("wrong command environment")
		}
		check(os.MkdirAll(out, 0700))
		r := armReceipt(out, os.Getenv("TILLR_ITEM_ID"), node, os.Getenv("TILLR_RUN_ID"))
		fail := false
		if node == "right" {
			r.Units = 5
		} else if r.Item == "pair-retry" {
			// This marker repairs the synthetic tool, not the drain's retry hold.
			if _, err := os.Stat(os.Args[2]); os.IsNotExist(err) {
				fail = true
				r.Units = 13
			} else {
				check(err)
			}
		}
		write(filepath.Join(out, "execution.json"), r)
		if node != "right" || (r.Item != "pair-missing" && r.Item != "pair-partial") {
			write(filepath.Join(out, "receipt.json"), r)
		}
		if fail {
			os.Exit(17)
		}
		if node == "right" && (r.Item == "pair-duplicate" || r.Item == "pair-conflict") {
			if r.Item == "pair-conflict" {
				r.Units = 41
			}
			write(filepath.Join(out, "redelivery.json"), r)
		}
	case "complete-item":
		complete()
	default:
		log.Fatal("unknown operation")
	}
}

func tillr(args ...string) []byte {
	cmd := exec.Command("tillr", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	check(err)
	return out
}

// The hook receives only the last run. Join it to its own attempt before
// reading either arm, so earlier attempts cannot supply missing evidence.
func selectReceipts(store, item, run, dir string) (receipts []receipt, duplicates int, conflict bool) {
	export := filepath.Join(dir, "events.json")
	if item == "pair-partial" {
		export = filepath.Join(dir, run+"-events.json")
	}
	tillr("store", "events", "--store", store, "--since", "0", "--output", export)
	raw, err := os.ReadFile(export)
	check(err)
	type allocation struct {
		Item    string `json:"item_id"`
		Run     string `json:"run_id"`
		Node    string
		Attempt int
	}
	var events []struct {
		Kind    string
		Payload allocation
	}
	check(json.Unmarshal(raw, &events))
	var allocations []allocation
	for _, e := range events {
		if e.Kind == "run.allocate" && e.Payload.Item == item {
			allocations = append(allocations, e.Payload)
		}
	}
	if len(allocations) == 0 || allocations[len(allocations)-1].Run != run {
		log.Fatal("not the last allocation")
	}
	attempt := allocations[len(allocations)-1].Attempt
	pair := slices.DeleteFunc(allocations, func(a allocation) bool { return a.Attempt != attempt })
	if attempt == 0 || len(pair) != 2 || pair[0].Node != "left" || pair[1].Node != "right" {
		log.Fatal("expected left then right")
	}

	for _, a := range pair {
		var status struct {
			Payload struct {
				Run struct {
					allocation
					State, Backend string
					Exit           *int `json:"exit_code"`
				}
			}
		}
		check(json.Unmarshal(tillr("run", "status", "--store", store, "--run", a.Run), &status))
		r := status.Payload.Run
		if r.Item != item || r.Node != a.Node || r.Run != a.Run ||
			r.State != "exited" || r.Backend != "command" || r.Exit == nil || *r.Exit != 0 {
			log.Fatalf("unsuccessful run: %+v", r)
		}
		out := filepath.Join(filepath.Dir(store), "loop", a.Run, "artifacts")
		data, err := os.ReadFile(filepath.Join(out, "receipt.json"))
		if os.IsNotExist(err) {
			continue
		}
		check(err)
		var got receipt
		check(json.Unmarshal(data, &got))
		values, digest := expectedInputs(dir, item, a.Node)
		if got.Item != item || got.Node != a.Node || got.Run != a.Run ||
			got.InputSHA256 != digest || !slices.Equal(got.Values, values) || got.Sum != values[0]+values[1] {
			continue
		}
		receipts = append(receipts, got)

		// A second file for the same run is evidence, not another execution.
		data, err = os.ReadFile(filepath.Join(out, "redelivery.json"))
		if os.IsNotExist(err) {
			continue
		}
		check(err)
		var redelivery receipt
		check(json.Unmarshal(data, &redelivery))
		if reflect.DeepEqual(got, redelivery) {
			duplicates++
		} else {
			conflict = true
		}
	}
	return receipts, duplicates, conflict
}

func complete() {
	var item, run, store, root string
	flag.StringVar(&item, "item", "", "")
	flag.StringVar(&run, "run", "", "")
	flag.StringVar(&store, "store", "", "")
	flag.StringVar(&root, "root", "", "")
	flag.String("artifact-dir", "", "")
	check(flag.CommandLine.Parse(os.Args[2:]))
	dir := filepath.Join(root, ".tillr", item)
	check(os.MkdirAll(dir, 0700))
	receipts, duplicates, conflict := selectReceipts(store, item, run, dir)
	state, verdict, reason := "inconclusive", "not-done", "Missing or mismatched receipt"
	evidence := "doc:.tillr/" + item + "/decision.json"
	if item == "pair-partial" {
		if conflict || len(receipts) != 1 || receipts[0].Node != "left" {
			log.Fatal("expected only a left receipt")
		}
		reason = "Missing right receipt"
		evidence = "doc:.tillr/" + item + "/evidence-manifest.json"
		publishPartial(dir, store, run, receipts[0])
	} else if conflict {
		reason = "Conflicting receipt"
	} else if len(receipts) == 2 && receipts[0].Sum != receipts[1].Sum {
		reason = "Sums differ"
	} else if len(receipts) == 2 {
		state, verdict, reason = "compared", "done", "Both sums agree"
		if item == "pair-publish" {
			publish(dir, root, run, receipts)
		} else {
			write(filepath.Join(dir, "comparison.json"), receipts)
		}
	}
	if item != "pair-partial" {
		write(filepath.Join(dir, "decision.json"), map[string]any{"state": state, "receipts": receipts, "duplicates": duplicates})
	}
	var shown struct {
		Payload struct{ Criteria []struct{ Text string } }
	}
	check(json.Unmarshal(tillr("item", "show", "--store", store, "--item", item), &shown))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	path := filepath.Join(dir, "verdict.json")
	write(path, map[string]any{
		"record_version": 1, "kind": "item.verdict", "id": run + "-c1", "created_at": now,
		"producer": map[string]string{"system": "tillr", "utility": "pair-check", "version": "0.1.0"},
		"payload": map[string]any{
			"item_id": item, "criterion_id": "c1", "claim_class": "verification-only",
			"criterion_hash": fmt.Sprintf("%x", sha256.Sum256([]byte(shown.Payload.Criteria[0].Text))),
			"actor_kind":     "mechanical", "actor": "pair-check",
			"verdict": verdict, "reason": reason, "evidence": []string{evidence},
		},
	})
	tillr("item", "verdict", "record", "--store", store, "--input", path, "--now", now)
	check(json.NewEncoder(os.Stdout).Encode(map[string]string{"state": state, "reason": reason, "resolves_via": evidence}))
}

// publish cooperates with replay for one immutable pair. The sink, not the
// drain, owns the no-replacement rule. This is not a power-loss protocol.
func publish(dir, root, run string, receipts []receipt) {
	data, err := json.Marshal(receipts)
	check(err)
	if !linkOrMatch(dir, "comparison.json", data) {
		matches, err := os.OpenFile(filepath.Join(dir, "matched"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		check(err)
		_, err = fmt.Fprintln(matches, run)
		check(err)
		check(matches.Close())
		return
	}

	// Only the creator pauses, before decision, verdict or hook response.
	addr, err := os.ReadFile(filepath.Join(root, "publication-socket"))
	check(err)
	conn, err := net.DialTimeout("unix", string(addr), time.Minute)
	check(err)
	check(conn.SetDeadline(time.Now().Add(2 * time.Minute)))
	check(json.NewEncoder(conn).Encode(run))
	var release string
	check(json.NewDecoder(conn).Decode(&release))
	if release != "exit" {
		log.Fatal("unexpected release")
	}
	check(conn.Close())
	os.Exit(73)
}

// linkOrMatch returns false for an identical file and refuses replacement.
func linkOrMatch(dir, name string, data []byte) bool {
	tmp, err := os.CreateTemp(dir, "pending-*")
	check(err)
	_, err = tmp.Write(data)
	check(err)
	check(tmp.Close())
	target := filepath.Join(dir, name)
	err = os.Link(tmp.Name(), target)
	check(os.Remove(tmp.Name()))
	if os.IsExist(err) {
		existing, err := os.ReadFile(target)
		check(err)
		if !bytes.Equal(existing, data) {
			log.Fatal("conflicting " + name)
		}
		return false
	}
	check(err)
	return true
}

// The report describes immutable inputs, not runs. Only the manifest names
// the current attempt's evidence. These files are deliberately visible apart.
func publishPartial(dir, store, right string, left receipt) {
	raw, err := json.Marshal(map[string]any{"left": inputs["left"], "right": inputs["right"], "omit": "right"})
	check(err)
	caseID := fmt.Sprintf("%s:pair@v1:%x", left.Item, sha256.Sum256(raw))
	report := []byte(fmt.Sprintf("# %s\n\nLeft: %d + %d = %d. Right: missing receipt.\n\nc1: inconclusive (not-done).\n", caseID, left.Values[0], left.Values[1], left.Sum))
	if linkOrMatch(dir, "report.md", report) {
		os.Exit(73)
	}
	receiptBytes, err := os.ReadFile(filepath.Join(filepath.Dir(store), "loop", left.Run, "artifacts", "receipt.json"))
	check(err)
	write(filepath.Join(dir, "evidence-manifest.json"), map[string]any{
		"case": caseID, "report_sha256": fmt.Sprintf("%x", sha256.Sum256(report)),
		"runs":     map[string]string{"left": left.Run, "right": right},
		"receipts": map[string]string{"left": fmt.Sprintf("%x", sha256.Sum256(receiptBytes))},
		"missing":  []string{"right"}, "criterion": "c1", "verdict": "not-done", "state": "inconclusive",
	})
}

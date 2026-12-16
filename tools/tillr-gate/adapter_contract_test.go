package main

// Pinned examples of the gate.adapter.* wire contract (test-runner-adapters.md D-TRA1).
// Run with TILLR_CONTRACT_WRITE=1 to regenerate contract/adapter/. Each example is a
// record.Envelope whose payload decodes into the gate package's types.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

type adapterExample struct {
	file    string
	kind    string
	payload any
}

func adapterExamples() []adapterExample {
	goLeaf := gate.TestID{Adapter: "go-test", Suite: "tools/tillr-gate:github.com/mschulkind-oss/tillr-gate/gate", Case: []string{"TestTestIDKeyRoundTrip"}}
	vitest := gate.TestID{Adapter: "vitest", Suite: "tools/tillr-view/web:tests/app.test.ts", Case: []string{"app", "renders header"}}
	return []adapterExample{
		{"list-request.json", gate.AdapterListRequestKind, gate.ListRequest{CheckID: "go-test-tillr-gate", Worktree: "/work/tree", Workdir: ".", Config: json.RawMessage(`{"module":"tools/tillr-gate"}`)}},
		{"list-result.json", gate.AdapterListResultKind, gate.ListResult{CheckID: "go-test-tillr-gate", Adapter: "go-test", Tests: []gate.ListedTest{{ID: goLeaf, File: "tools/tillr-gate/gate/adapter_test.go"}}}},
		{"select-request.json", gate.AdapterSelectRequestKind, gate.SelectRequest{CheckID: "go-test-tillr-gate", Worktree: "/work/tree", Workdir: ".", BaseSHA: "1111111", HeadSHA: "2222222", ChangedPaths: []string{"tools/tillr-gate/gate/adapter.go"}}},
		{"select-result.json", gate.AdapterSelectResultKind, gate.SelectResult{CheckID: "go-test-tillr-gate", Adapter: "go-test", SelectionMS: 12, SelectedSuites: []string{"tools/tillr-gate:github.com/mschulkind-oss/tillr-gate/gate"}, SelectedTests: []gate.TestID{goLeaf}}},
		{"run-request.json", gate.AdapterRunRequestKind, gate.RunRequest{CheckID: "observatory-web", Worktree: "/work/tree", Workdir: "tools/tillr-view/web", ScratchDir: "/scratch/check", Mode: "include", Tests: []gate.TestID{vitest}, RequirePresent: true, Repeat: 1, Cache: false}},
		{"run-result.json", gate.AdapterRunResultKind, gate.RunResult{CheckID: "observatory-web", Adapter: "vitest", Status: gate.OutcomeFail, DurationMS: 612, Tests: []gate.TestOutcome{{ID: vitest, Outcome: gate.OutcomeFail, FailureKind: "assertion", DurationMS: 39, Where: "tools/tillr-view/web/tests/app.test.ts", Assertion: "expected header", Output: "FAIL app > renders header\n"}}, UnattributedErrors: []gate.UnattributedError{}}},
		{"event.json", gate.AdapterEventKind, gate.AdapterEvent{Adapter: "vitest", Seq: 1, Event: gate.EventTestFinished, ID: &vitest, Outcome: gate.OutcomePass}},
	}
}

func TestAdapterContractExamples(t *testing.T) {
	dir := filepath.Join("contract", "adapter")
	write := os.Getenv("TILLR_CONTRACT_WRITE") == "1"
	if write {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, ex := range adapterExamples() {
		body := contractEnvelope(t, ex.kind, "adapter-"+ex.file[:len(ex.file)-len(".json")], ex.payload)
		path := filepath.Join(dir, ex.file)
		if write {
			if err := os.WriteFile(path, body, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (run with TILLR_CONTRACT_WRITE=1)", path, err)
		}
		if string(got) != string(body) {
			t.Fatalf("%s drifted from the contract; regenerate with TILLR_CONTRACT_WRITE=1", path)
		}
	}
}

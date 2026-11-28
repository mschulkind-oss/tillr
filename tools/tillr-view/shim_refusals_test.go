package main

import "testing"

// Run Detail's shim section comes from `tillr-trace run <id>`; the reader must carry both lists.
func TestTraceReaderCarriesShimRecords(t *testing.T) {
	doc := `{"run": {"run_id": "run", "log_state": "ok", "proc_state": "ok", "git_state": "retired", "detail": ""},
 "claims": [], "events": [],
 "shim_refusals": [{"kind":"shim.refusal","ts":1,"tool":"git","rule":"shared-ref-write"}],
 "shim_bypasses": [{"kind":"shim.bypass","ts":2,"tool":"git","rule":"shared-ref-write","reason":"scratch ref"}]}`
	reader := &traceReader{bin: "tillr-trace", state: "present", load: func(string) ([]byte, error) { return []byte(doc), nil }}
	read, err := reader.run("run")
	if err != nil {
		t.Fatal(err)
	}
	if len(read.ShimRefusals) != 1 || read.ShimRefusals[0].Rule != "shared-ref-write" {
		t.Fatalf("refusals = %+v", read.ShimRefusals)
	}
	if len(read.ShimBypasses) != 1 || read.ShimBypasses[0].Reason != "scratch ref" {
		t.Fatalf("bypasses = %+v", read.ShimBypasses)
	}
}

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-bridge/contract"
)

// TestInternalIDGuardRefusesBeforeSubprocess proves a payload carrying an internal tillr ID is
// refused with internal_id_forbidden and that no flapboard subprocess is ever invoked (D-ETB14).
func TestInternalIDGuardRefusesBeforeSubprocess(t *testing.T) {
	dir := t.TempDir()
	callLog := filepath.Join(dir, "calls")
	stub := filepath.Join(dir, "flapboard")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$*\" >> \""+callLog+"\"\necho '{}'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := map[string]any{"project": "demo"}
	cases := []struct {
		name string
		req  any
		kind string
		op   string
	}{
		{"comment leaks item id", contract.UpdateRequest{Config: cfg, Actor: "a", ExternalID: "FB-1", Status: contract.StatusTriaged, Route: "canonical_bug", Comment: "Triaged into tillr as item-read-api (bug).", IdempotencyKey: "tillr:triage:0123456789abcdef0123456789abcdef"}, contract.KindUpdateRequest, "update"},
		{"key leaks fixer id", contract.UpdateRequest{Config: cfg, Actor: "a", ExternalID: "FB-1", Status: contract.StatusTriaged, Route: "canonical_bug", Comment: "ok", IdempotencyKey: "tillr:triage:fixer-main-0e2800fd8912"}, contract.KindUpdateRequest, "update"},
		{"file title leaks rewrite id", contract.FileRequest{Config: cfg, Actor: "a", Title: "rewrite-item-a leaked", Body: "b", IdempotencyKey: "tillr:file:0123456789abcdef0123456789abcdef"}, contract.KindFileRequest, "file"},
		{"file body leaks item id", contract.FileRequest{Config: cfg, Actor: "a", Title: "t", Body: "see item-x", IdempotencyKey: "tillr:file:0123456789abcdef0123456789abcdef"}, contract.KindFileRequest, "file"},
	}
	for _, tc := range cases {
		raw, err := contract.EncodeEnvelope(tc.kind, tc.req, contract.EnvelopeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var out, stderr bytes.Buffer
		if code := run([]string{tc.op}, bytes.NewReader(raw), &out, &stderr); code != contract.ExitNegative {
			t.Fatalf("%s: exit=%d want %d; stderr=%s", tc.name, code, contract.ExitNegative, stderr.String())
		}
		e, err := contract.DecodeError(bytes.TrimSpace(out.Bytes()))
		if err != nil || e.Code != "internal_id_forbidden" {
			t.Fatalf("%s: error %#v %v; out=%s", tc.name, e, err, out.String())
		}
	}
	if _, err := os.Stat(callLog); err == nil {
		b, _ := os.ReadFile(callLog)
		t.Fatalf("flapboard subprocess invoked for refused payload: %s", strings.TrimSpace(string(b)))
	}
}

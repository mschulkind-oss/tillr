package run_test

// Readers of tools/tillr-run/contract (docs/design/tillr-utility-contracts.md, slice 4). The
// files are written by tools/tillr-run/extract/contract_test.go; these tests read them and
// never type report bytes of their own (RI-15).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func contractFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "contract", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading contract/%s: %v", rel, err)
	}
	return string(raw)
}

func contractNames(t *testing.T, rel string) []string {
	t.Helper()
	var names []string
	for _, line := range strings.Split(contractFile(t, rel), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, line)
		}
	}
	return names
}

// TestRunReadsEveryContractedAdapterPlace: each name the extractor's contract lists is accepted
// by the run's own reader, so a place the extractor adds cannot be one the run refuses.
func TestRunReadsEveryContractedAdapterPlace(t *testing.T) {
	for place, read := range map[string]func(string, string) (string, error){
		"ending-capability": run.ReadEndingCapability,
		"pause-kind":        run.ReadPauseKind,
	} {
		for _, name := range contractNames(t, "places/"+place+".txt") {
			backends := filepath.Join(scratch(t), "backends")
			dir := filepath.Join(backends, "fixture")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, place), []byte(name+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			adapter := filepath.Join(dir, "run-fixture")
			if err := os.WriteFile(adapter, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "extract-report"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			got, err := read(backends, adapter)
			if err != nil || got != name {
				t.Errorf("%s %q: the run's reader answered %q, %v; want it accepted", place, name, got, err)
			}
		}
	}
}

// TestRunReadsTheContractedReportHeader: the run takes spend from the header the contract's
// report examples carry, and every example's keys are the contracted key list in order.
func TestRunReadsTheContractedReportHeader(t *testing.T) {
	keys := contractNames(t, "report/header-keys.txt")
	for _, name := range []string{"done", "missing", "ended"} {
		report := contractFile(t, "report/"+name+".md")
		head := strings.SplitN(report, "\n---\n", 2)[0]
		var got []string
		for _, line := range strings.Split(head, "\n")[2:] {
			if line != "" {
				got = append(got, strings.SplitN(line, ": ", 2)[0])
			}
		}
		if strings.Join(got, "|") != strings.Join(keys, "|") {
			t.Errorf("report/%s.md header keys %v differ from header-keys.txt %v", name, got, keys)
		}
	}
}

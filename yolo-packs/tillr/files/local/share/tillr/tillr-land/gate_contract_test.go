package main

// Land decodes the gate's own contract examples (tools/tillr-gate/contract/) with its
// own verdict decoder, so a change to the gate's record breaks here before a drain
// meets it. Land lands pass and pass-inherited, refuses fail and error as a verdict it
// will not land, and does not describe a stalled verdict at all.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
)

func TestGateContractVerdictExamplesDecode(t *testing.T) {
	for _, result := range []string{"pass", "pass-inherited", "fail", "error"} {
		raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "verdict", result+".json"))
		if err != nil {
			t.Fatal(err)
		}
		v, err := land.DecodeVerdict(raw)
		if err != nil {
			t.Fatalf("%s: land cannot decode the gate's example: %v", result, err)
		}
		if v.Result != result || v.TreeSHA == "" || v.BaseSHA == "" || v.PlanID == "" {
			t.Fatalf("%s: decoded %+v", result, v)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "verdict", "stalled.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := land.DecodeVerdict(raw); err == nil {
		t.Fatal("land decoded a stalled verdict, which it has no decision for")
	}
}

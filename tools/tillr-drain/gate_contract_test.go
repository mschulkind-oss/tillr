package main_test

// The drain decodes the gate's own contract examples (tools/tillr-gate/contract/) with
// its heavy-verdict decoder, and holds its stall exit to the gate's exit-code file.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
)

func TestGateContractVerdictExamplesDecode(t *testing.T) {
	for _, result := range []string{"pass", "fail", "error", "stalled", "pass-inherited"} {
		raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "verdict", result+".json"))
		if err != nil {
			t.Fatal(err)
		}
		checks, err := gatespans.DecodeHeavyVerdict(raw)
		if err != nil || len(checks) == 0 || checks[0].CheckID == "" || checks[0].LogRef == "" {
			t.Fatalf("%s: the drain cannot decode the gate's example: %v %+v", result, err, checks)
		}
	}
}

func TestGateContractStallExit(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "exit-codes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var stalled int
	for _, line := range strings.Split(string(raw), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == "stalled" {
			stalled, _ = strconv.Atoi(f[0])
		}
	}
	if stalled != gatespans.GateStallExit {
		t.Fatalf("the gate stalls with %d, the drain reads %d", stalled, gatespans.GateStallExit)
	}
}

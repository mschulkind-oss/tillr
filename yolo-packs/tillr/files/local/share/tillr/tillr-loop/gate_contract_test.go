package main

// The loop reads a gate program's exit as 0 pass, 1 fail, 6 stalled, anything else
// could-not-judge. This pins its stall constant to the gate's own exit-code file
// (tools/tillr-gate/contract/exit-codes.txt) instead of a second typed 6.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-loop/loop"
)

func TestGateContractExitCodes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "exit-codes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]int{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || strings.HasPrefix(line, "#") {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err != nil {
			t.Fatal(err)
		}
		codes[f[1]] = n
	}
	if codes["stalled"] != loop.ExitStalled {
		t.Fatalf("the gate stalls with %d, the loop reads %d", codes["stalled"], loop.ExitStalled)
	}
	if codes["ok"] != 0 || codes["negative"] != 1 {
		t.Fatalf("the gate's pass and fail codes are %d and %d", codes["ok"], codes["negative"])
	}
}

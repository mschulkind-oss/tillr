package keep

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKeepContractProcessAndStop pins the two entries the keeper reads from the loop
// (RI-54): the process names it adopts, and the exits of `stop` it accepts.
func TestKeepContractProcessAndStop(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "contract", "keep", "loop-process.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		verdict, name, _ := strings.Cut(line, " ")
		got := drainNameRE.MatchString(filepath.Base(name))
		if got != (verdict == "accept") {
			t.Errorf("process name %q: matched = %v, contract says %s", name, got, verdict)
		}
	}
	raw, err = os.ReadFile(filepath.Join("..", "contract", "keep", "stop-exits.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "0 the loop was asked to stop\n2 no loop runs\n"
	if string(raw) != want {
		t.Fatalf("stop-exits.txt = %q, want %q", raw, want)
	}
	if StopStoppedExit != 0 || StopNoLoopExit != 2 {
		t.Fatalf("keeper accepts stop exits %d and %d, contract lists 0 and 2", StopStoppedExit, StopNoLoopExit)
	}
}

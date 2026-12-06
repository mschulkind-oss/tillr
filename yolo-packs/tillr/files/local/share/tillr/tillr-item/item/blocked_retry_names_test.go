package item

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func drainNames(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "tillr-drain", "contract", "names", name+".txt"))
	if err != nil {
		t.Fatalf("tillr-drain contract name set %s: %v", name, err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// The retry command, acknowledgment names and wall exit the item utility holds are the ones
// tillr-drain's contract lists (RI-24): the copies are read against the drain's name sets.
func TestContractBlockedRetryNamesMatchDrain(t *testing.T) {
	commands := drainNames(t, "retry-commands")
	plain := formatBlockedRetryCommand("<item>", "<run>", "")
	acked := formatBlockedRetryCommand("<item>", "<run>", "<acknowledgment>")
	want := map[string]bool{plain: true, acked: true}
	if len(commands) != len(want) {
		t.Fatalf("drain lists %d retry commands %q, item formats %d", len(commands), commands, len(want))
	}
	for _, c := range commands {
		if !want[c] {
			t.Errorf("drain lists retry command %q, item does not format it", c)
		}
	}
	acks := drainNames(t, "acknowledgment-names")
	if len(acks) != 2 || acks[0] != blockedAckGateFailed || acks[1] != blockedAckUnjudged {
		t.Errorf("drain acknowledgment names %q, item holds %q and %q", acks, blockedAckGateFailed, blockedAckUnjudged)
	}
	if exit := drainNames(t, "adapter-wall-exit"); len(exit) != 1 || exit[0] != strconv.Itoa(blockedAdapterWallExit) {
		t.Errorf("drain adapter wall exit %q, item holds %d", exit, blockedAdapterWallExit)
	}
}

func TestContractRunStatesMatchRunner(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "tillr-run", "contract", "names", "run-states.txt"))
	if err != nil {
		t.Fatalf("tillr-run contract name set run-states: %v", err)
	}
	allowed := map[string]bool{}
	for _, s := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if s != "" {
			allowed[s] = true
		}
	}
	for _, s := range []string{runStateExited, runStateFailedToStart, runStateTimedOut} {
		if !allowed[s] {
			t.Errorf("item run state %q is not in tillr-run/contract/names/run-states.txt", s)
		}
	}
}

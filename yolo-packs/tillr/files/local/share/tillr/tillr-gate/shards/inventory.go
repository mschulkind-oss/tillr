package shards

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// InventoryOutEnv enables a JSONL inventory. The runner writes assignments before
// launching shards, then one result per shard and an end marker. A killed runner
// can leave a useful prefix; absent results say nothing about whether tests ran.
const InventoryOutEnv = "TILLR_GO_SHARDS_INVENTORY_OUT"

const (
	inventoryOutcomePass        = "pass"
	inventoryOutcomeFail        = "fail"
	inventoryOutcomeSkip        = "skip"
	inventoryOutcomeTimeout     = "timeout"
	inventoryOutcomeInterrupted = "interrupted"
	inventoryOutcomeUnexecuted  = "unexecuted"
	inventoryOutcomeUnknown     = "unknown"
)

type InventoryRecord struct {
	Kind      string          `json:"kind"`
	Package   string          `json:"package,omitempty"`
	Shard     int             `json:"shard,omitempty"`
	Assigned  []string        `json:"assigned,omitempty"`
	Tests     []InventoryTest `json:"tests,omitempty"`
	Diagnosis string          `json:"diagnosis,omitempty"`
}

type InventoryTest struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
}

func openInventory(path string) *os.File {
	if path == "" {
		return nil
	}
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	return f
}

func writeInventory(f *os.File, record InventoryRecord) {
	if f != nil {
		_ = json.NewEncoder(f).Encode(record)
	}
}

func endInventory(f *os.File) {
	if f != nil {
		writeInventory(f, InventoryRecord{Kind: "end"})
		_ = f.Close()
	}
}

func writeShardInventory(f *os.File, pkg string, index int, names []string, events []TestEvent, err error, cachedPass bool) {
	if f == nil {
		return
	}
	r := InventoryRecord{Kind: "result", Package: pkg, Shard: index}
	var se *ShardError
	timedOut := errors.As(err, &se) && se.TimedOut
	if se != nil {
		events = se.Events
	}
	state := make(map[string]string, len(names))
	for _, name := range names {
		state[name] = "unexecuted"
	}
	for _, ev := range events {
		if ev.Package != pkg || ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "run":
			state[ev.Test] = inventoryOutcomeInterrupted
		case inventoryOutcomePass, inventoryOutcomeSkip, inventoryOutcomeFail, inventoryOutcomeTimeout:
			switch {
			case strings.HasPrefix(ev.Output, fmt.Sprintf("%s shard %d test %s: ", pkg, index, ev.Test)) &&
				((ev.Action == inventoryOutcomeTimeout && strings.HasSuffix(ev.Output, "hung test not identified\n")) ||
					(ev.Action == inventoryOutcomeFail && strings.HasSuffix(ev.Output, "recovery ended without a verdict\n"))):
				// Timeout recovery emits synthetic failure events for assignments that
				// have no terminal evidence. They are not named test failures.
				if state[ev.Test] != inventoryOutcomeInterrupted {
					state[ev.Test] = inventoryOutcomeUnexecuted
				}
			default:
				state[ev.Test] = ev.Action
			}
		}
	}
	if timedOut {
		for name := range goTimeoutCulprits(se.Message) {
			// test2json can synthesize a fail for a test active at process exit.
			if state[name] != inventoryOutcomePass && state[name] != inventoryOutcomeSkip {
				state[name] = inventoryOutcomeTimeout
			}
			top, _, _ := strings.Cut(name, "/")
			if state[top] != inventoryOutcomePass && state[top] != inventoryOutcomeSkip {
				state[top] = inventoryOutcomeTimeout
			}
		}
		// The watchdog reports its running set even when testing never panicked.
		if headline, _, _ := strings.Cut(se.Message, "\n"); strings.Contains(headline, "without test progress; running: ") {
			_, names, _ := strings.Cut(headline, "; running: ")
			names, _, _ = strings.Cut(names, "; not completed: ")
			for _, name := range strings.Split(names, ", ") {
				if state[name] == inventoryOutcomeInterrupted {
					state[name] = inventoryOutcomeTimeout
				}
			}
		}
	}
	if err == nil && cachedPass {
		// A verified cache hit proves every assigned test in this shard passed.
		for name, outcome := range state {
			if outcome == inventoryOutcomeUnexecuted {
				state[name] = inventoryOutcomePass
			}
		}
	} else if err == nil || (se != nil && strings.Contains(se.Message, "invalid test report")) {
		// An uncached shard without per-test evidence remains unknown (incomplete).
		for name, outcome := range state {
			if outcome == inventoryOutcomeUnexecuted {
				state[name] = inventoryOutcomeUnknown
			}
		}
	}
	namedRed := false
	for name, outcome := range state {
		namedRed = namedRed || outcome == inventoryOutcomeTimeout || outcome == inventoryOutcomeFail
		r.Tests = append(r.Tests, InventoryTest{Name: name, Outcome: outcome})
	}
	switch {
	case timedOut:
		culpritKnown := false
		for _, outcome := range state {
			culpritKnown = culpritKnown || outcome == "timeout"
		}
		if !culpritKnown {
			r.Diagnosis = "shard timed out without an identified test"
		}
	case err != nil && !errors.Is(err, errShardCancelled) && !namedRed:
		r.Diagnosis = "shard failed without a named test verdict"
	}
	sort.Slice(r.Tests, func(i, j int) bool { return r.Tests[i].Name < r.Tests[j].Name })
	writeInventory(f, r)
}

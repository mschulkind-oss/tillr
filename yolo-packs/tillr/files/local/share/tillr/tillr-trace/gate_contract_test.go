package main

// The trace reads the gate's own contract examples (tools/tillr-gate/contract/) through
// its gate parser, so a renamed field breaks here and not in a hand-typed fixture. The
// parser tells a plan from a verdict by the run directory's file name, so each example
// is copied to the name the drain writes it under.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gateExampleAs(t *testing.T, example, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", filepath.FromSlash(example)))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGateContractExamplesParse(t *testing.T) {
	plan := parseGateRecord(gateExampleAs(t, "plan/plan.json", "gate.plan.json"), &TraceContext{})
	if plan.State != "ok" || len(plan.Rows.Rows) != 1 {
		t.Fatalf("plan example: state %q detail %q", plan.State, plan.Detail)
	}
	if p := plan.Rows.Rows[0].Payload; !strings.Contains(p, `"checks_count"`) || strings.Contains(p, `"checks_count":0`) {
		t.Fatalf("plan example carries no checks: %s", p)
	}
	for _, result := range []string{"pass", "fail", "error", "stalled", "pass-inherited"} {
		got := parseGateRecord(gateExampleAs(t, "verdict/"+result+".json", "gate.verdict.json"), &TraceContext{})
		if got.State != "ok" || len(got.Rows.Rows) != 1 {
			t.Fatalf("%s: state %q detail %q", result, got.State, got.Detail)
		}
		if p := got.Rows.Rows[0].Payload; !strings.Contains(p, `"verdict":"`+result+`"`) {
			t.Fatalf("%s: the trace read %s", result, p)
		}
	}
}

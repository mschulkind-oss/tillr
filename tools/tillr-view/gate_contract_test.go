package main

// The view decodes the gate's own contract examples (tools/tillr-gate/contract/) into
// its verdict model, so a field the gate renames breaks here.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

func TestGateContractVerdictExamplesDecode(t *testing.T) {
	for _, result := range []string{"pass", "fail", "error", "stalled", "pass-inherited"} {
		raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "verdict", result+".json"))
		if err != nil {
			t.Fatal(err)
		}
		env, p, err := gate.DecodeVerdict(raw)
		if err != nil {
			t.Fatal(err)
		}
		if env.Kind != gate.VerdictKind || p.Result != result || p.TreeSHA == "" ||
			p.PlanID == "" || len(p.Checks) == 0 || p.Checks[0].LogRef == "" {
			t.Fatalf("%s: decoded %+v %+v", result, env, p)
		}
		if result == "pass-inherited" && len(p.InheritedFailures) != 1 {
			t.Fatalf("pass-inherited: the view lost inherited_failures: %+v", p)
		}
	}
}

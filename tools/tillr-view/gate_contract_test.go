package main

// The view decodes the gate's own contract examples (tools/tillr-gate/contract/) into
// its verdict model, so a field the gate renames breaks here.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestGateContractVerdictExamplesDecode(t *testing.T) {
	for _, result := range []string{"pass", "fail", "error", "stalled", "pass-inherited"} {
		raw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "verdict", result+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Kind    string  `json:"kind"`
			Payload verdict `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatal(err)
		}
		if env.Kind != "gate.verdict" || env.Payload.Result != result || env.Payload.TreeSHA == "" ||
			env.Payload.PlanID == "" || len(env.Payload.Checks) == 0 || env.Payload.Checks[0].LogRef == "" {
			t.Fatalf("%s: decoded %+v", result, env)
		}
		if result == "pass-inherited" && len(env.Payload.InheritedFailures) != 1 {
			t.Fatalf("pass-inherited: the view lost inherited_failures: %+v", env.Payload)
		}
	}
}

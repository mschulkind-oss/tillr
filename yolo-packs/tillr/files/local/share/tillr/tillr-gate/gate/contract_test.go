package gate_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

func TestContractGatePackageDecodesExamples(t *testing.T) {
	contractDir := filepath.Join("..", "contract")

	rawChange, err := os.ReadFile(filepath.Join(contractDir, "change", "change.json"))
	if err != nil {
		t.Fatal(err)
	}
	env, change, err := gate.DecodeChange(rawChange)
	if err != nil || env.Kind != gate.ChangeKind || change.BaseSHA == "" || change.TreeSHA == "" {
		t.Fatalf("DecodeChange: env=%+v change=%+v err=%v", env, change, err)
	}

	rawPlan, err := os.ReadFile(filepath.Join(contractDir, "plan", "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	env, plan, err := gate.DecodePlan(rawPlan)
	if err != nil || env.Kind != gate.PlanKind || plan.PlanID == "" || len(plan.Checks) == 0 {
		t.Fatalf("DecodePlan: env=%+v plan=%+v err=%v", env, plan, err)
	}

	for _, result := range []string{
		gate.ResultPass,
		gate.ResultFail,
		gate.ResultError,
		gate.ResultStalled,
		gate.ResultPassInherited,
	} {
		rawVerdict, err := os.ReadFile(filepath.Join(contractDir, "verdict", result+".json"))
		if err != nil {
			t.Fatal(err)
		}
		env, v, err := gate.DecodeVerdict(rawVerdict)
		if err != nil || env.Kind != gate.VerdictKind || v.Result != result || v.VerdictID == "" || len(v.Checks) == 0 {
			t.Fatalf("DecodeVerdict(%s): env=%+v v=%+v err=%v", result, env, v, err)
		}
		if result == gate.ResultPassInherited && len(v.InheritedFailures) != 1 {
			t.Fatalf("pass-inherited: InheritedFailures = %+v, want 1", v.InheritedFailures)
		}
	}
}

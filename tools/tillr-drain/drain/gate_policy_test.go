package drain_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryGatePolicyUsesTipLaneBase(t *testing.T) {
	t.Parallel()
	const path = "../../../config/tillr/gate-policy.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		LaneBase string `json:"lane_base"`
	}
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if policy.LaneBase != "tip" {
		t.Fatalf("%s: lane_base = %q, want explicit tip", path, policy.LaneBase)
	}
}

// Stop at the unrelated backend-policy read: the gate policy must be read and
// reported before the loop can create a store, stage a lane, or dispatch a run.
func gatePolicyStartup(t *testing.T, raw string) (string, string) {
	t.Helper()
	root := scratch(t, "gate-policy")
	configDir := filepath.Join(root, "user-config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if raw != "" {
		path := filepath.Join(root, "config", "tillr", "gate-policy.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, raw)
	}
	backendPolicy := filepath.Join(root, "config", "tillr", "backend-policy.json")
	code, out := invokeEnv(t, []string{"TILLR_CONFIG_DIR=" + configDir},
		"loop", "--root", root, "--policy", backendPolicy,
		"--gate", "/bin/true", "--land", "/bin/true", "--verdict", "/bin/true")
	if code != 2 {
		t.Fatalf("startup exit %d, want 2: %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(root, ".tillr", "state.db")); !os.IsNotExist(err) {
		t.Fatalf("startup touched the store: %v", err)
	}
	return string(out), readLoopResult(t, root).Detail
}

func TestGatePolicyStartupValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, raw, want string }{
		{"absent", "", "landing_strategy=before-merge budget_ms=10000 lane_base=green (file absent)"},
		{"configured", `{"landing_strategy":"after-merge","budget_ms":10000,"lane_base":"green"}`, "landing_strategy=after-merge budget_ms=10000 lane_base=green"},
		{"missing keys", `{}`, "landing_strategy=before-merge budget_ms=10000 lane_base=green"},
		{"legacy red_cap ignored", `{"landing_strategy":"before-merge","budget_ms":1,"red_cap":{"landings":20,"minutes":60},"lane_base":"tip"}`, "landing_strategy=before-merge budget_ms=1 lane_base=tip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, detail := gatePolicyStartup(t, tc.raw)
			if !strings.Contains(out, "loop: gate policy "+tc.want+"\n") {
				t.Fatalf("missing single policy line %q: %s", tc.want, out)
			}
			if !strings.Contains(detail, "backend-policy.json") {
				t.Fatalf("gate policy should pass before backend refusal: %s", detail)
			}
		})
	}
}

func TestGatePolicyRefusesInvalidValuesBeforeDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ key, value string }{
		{"landing_strategy", `"surprise"`}, {"landing_strategy", `null`},
		{"budget_ms", `0`}, {"budget_ms", `-1`}, {"budget_ms", `1.5`},
		{"budget_ms", `"10000"`}, {"budget_ms", `true`}, {"budget_ms", `null`},
		{"lane_base", `"latest"`}, {"lane_base", `null`},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			raw := `{"` + tc.key + `":` + tc.value + `}`
			out, detail := gatePolicyStartup(t, raw)
			want := tc.key + "=" + tc.value
			if !strings.Contains(detail, want) {
				t.Fatalf("refusal does not name %s: %s", want, detail)
			}
			if strings.Contains(out, "reading the policy") || strings.Contains(out, "loop: gate policy ") {
				t.Fatalf("invalid gate policy reached later startup: %s", out)
			}
		})
	}
}

func TestGatePolicyRefusesMalformedDocument(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`{`, `[]`, `null`, `{} {}`} {
		t.Run(raw, func(t *testing.T) {
			_, detail := gatePolicyStartup(t, raw)
			if !strings.Contains(detail, "gate-policy.json") {
				t.Fatalf("missing policy diagnostic: %s", detail)
			}
			if strings.Contains(detail, "backend-policy.json") {
				t.Fatalf("bad document reached backend read: %s", detail)
			}
		})
	}
}

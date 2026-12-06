package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func refusalDoc(extra string) string {
	return `{` + extra + `"default_backend":"b","backends":{"b":{"adapter":"run-pi","model":"m","effort":"low"}}}`
}

func writeRefusalCfg(t *testing.T, cfg, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cfg, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoopAndExamineRefuseHeldAndExamplePolicies(t *testing.T) {
	root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
	cfg := t.TempDir()
	t.Setenv("TILLR_CONFIG_DIR", cfg)
	writeRefusalCfg(t, cfg, "backend-policy.held.json", refusalDoc(`"hold":{"reason":"quota not bought","depends_on":["OQ-DSP2"]},`))
	example := filepath.Join(cfg, "example-policy.json")
	if err := os.WriteFile(example, []byte(refusalDoc(`"example":true,`)), 0o644); err != nil {
		t.Fatal(err)
	}
	common := []string{"--root", root, "--store", storePath, "--run-bin", runBin, "--item-bin", itemBin, "--brief-template", tmpl, "--gate", passStub, "--land", passStub, "--verdict", passStub}
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"loop held profile", append([]string{"loop", "--check", "--profile", "held"}, common...), []string{"quota not bought", "OQ-DSP2"}},
		{"loop example policy", append([]string{"loop", "--check", "--policy", example}, common...), []string{"example policy"}},
		{"examine held profile via drain.json", append([]string{"examine", "--run", "run-1"}, common...), []string{"quota not bought"}},
		{"examine example policy", append([]string{"examine", "--run", "run-1", "--policy", example}, common...), []string{"example policy"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if strings.Contains(tc.name, "drain.json") {
				writeRefusalCfg(t, cfg, "drain.json", `{"profile":"held"}`)
				defer os.Remove(filepath.Join(cfg, "drain.json"))
			}
			code, out := invoke(t, tc.args...)
			if code != 2 {
				t.Fatalf("exit %d, want 2:\n%s", code, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(out), w) {
					t.Fatalf("output lacks %q:\n%s", w, out)
				}
			}
		})
	}
}

func TestWhyLoadsTheShippedExamplePolicyReadOnly(t *testing.T) {
	root, storePath, _, _, _, _, _, _ := setupLoopOptionTestRepo(t)
	shipped, err := filepath.Abs("../../config/tillr/backend-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	copyShippedSeatCatalog(t, root)
	code, out := invoke(t, "why", "--root", root, "--store", storePath, "--policy", shipped)
	if code != 0 {
		t.Fatalf("why against the example policy exited %d:\n%s", code, out)
	}
}

package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

func setupStalledLoopRepo(t *testing.T) (root, storePath, tmpl, runBin, itemBin, passStub string) {
	t.Helper()
	runBin, itemBin = faceSiblingBins(t)
	root, _, storePath, tmpl = newFaceLoopRepo(t, "", faceItemRecord("item_stalled_cli", "blocked", ""))
	scripts := scratch(t, "scripts")
	adapter := writeExecScript(t, scripts, "adapter.sh", `exit 0`)
	writeFile(t, filepath.Join(scripts, "pause-kind"), "stops-where-it-stands\n")
	writeFile(t, filepath.Join(scripts, "ending-capability"), "footer\n")
	passStub = writeExecScript(t, scripts, "pass.sh", `exit 0`)

	defaultPolicy := writeFaceAdapterPolicy(t, adapter)
	rawPol, err := os.ReadFile(defaultPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "backend-policy.json"), rawPol, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "TILLR_DRAIN_") {
			t.Setenv(k, "")
		}
	}
	return root, storePath, tmpl, runBin, itemBin, passStub
}

func TestExitOnStalledCLIAndEnv(t *testing.T) {
	t.Run("flag_exits_1_when_all_admitted_work_held", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub := setupStalledLoopRepo(t)
		code, out := invoke(t,
			"loop",
			"--root", root,
			"--store", storePath,
			"--run-bin", runBin,
			"--item-bin", itemBin,
			"--brief-template", tmpl,
			"--gate", passStub,
			"--land", passStub,
			"--verdict", passStub,
			"--replay", "",
			"--rolling", "",
			"--fixer-gate", passStub,
			"--no-notify",
			"--fallback-poll", "50ms",
			"--exit-on-stalled",
		)
		if code != 1 {
			t.Fatalf("loop --exit-on-stalled exited %d, want 1:\n%s", code, out)
		}
		if !strings.Contains(string(out), "item_stalled_cli") {
			t.Fatalf("loop output did not name held item:\n%s", out)
		}
		pCode, pJSON := invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, pJSON)
		}
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatalf("unmarshal policy --json: %v\n%s", err, pJSON)
		}
		opt, ok := findStartOption(state.StartOptions, "exit-on-stalled")
		if !ok || opt.Value != "true" || opt.Source != "option" || opt.Detail != "--exit-on-stalled" {
			t.Fatalf("unexpected exit-on-stalled StartOption: %+v", opt)
		}
	})

	t.Run("env_var_enables_exit_on_stalled", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub := setupStalledLoopRepo(t)
		t.Setenv("TILLR_DRAIN_EXIT_ON_STALLED", "true")
		code, out := invoke(t,
			"loop",
			"--root", root,
			"--store", storePath,
			"--run-bin", runBin,
			"--item-bin", itemBin,
			"--brief-template", tmpl,
			"--gate", passStub,
			"--land", passStub,
			"--verdict", passStub,
			"--replay", "",
			"--rolling", "",
			"--fixer-gate", passStub,
			"--no-notify",
			"--fallback-poll", "50ms",
		)
		if code != 1 {
			t.Fatalf("loop with TILLR_DRAIN_EXIT_ON_STALLED=true exited %d, want 1:\n%s", code, out)
		}
		pCode, pJSON := invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, pJSON)
		}
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatalf("unmarshal policy --json: %v\n%s", err, pJSON)
		}
		opt, ok := findStartOption(state.StartOptions, "exit-on-stalled")
		if !ok || opt.Value != "true" || opt.Source != "environment variable" || opt.Detail != "TILLR_DRAIN_EXIT_ON_STALLED" {
			t.Fatalf("unexpected exit-on-stalled StartOption: %+v", opt)
		}
	})
}

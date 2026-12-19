package main_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

var (
	charterBundleStoreBin = testbin.New("tillr-store", "../tillr-store", ".")
	charterBundleDrainBin = testbin.New("tillr-drain", ".", ".")
)

func TestExternalCharterBundleLoopCheckZeroCopy(t *testing.T) {
	// Repo has NO config/tillr/workflows, NO config/tillr/commands.json, NO .tillr.toml [charter].
	repoRoot := t.TempDir()
	scratch := t.TempDir()
	bundleDir := filepath.Join(scratch, "charters", "ext-chart")
	wfDir := filepath.Join(bundleDir, "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}

	hookProg := filepath.Join(bundleDir, "hook.sh")
	if err := os.WriteFile(hookProg, []byte("#!/bin/sh\nif [ \"${1:-}\" = describe ]; then\n  printf '{\"hooks\":{\"complete-item\":[\"--item\",\"--run\",\"--store\",\"--root\",\"--artifact-dir\"]}}\\n'\n  exit 0\nfi\nprintf '{\"complete\":true,\"state\":\"published\",\"reason\":\"ok\"}\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "commands.json"), []byte(`{"step":{"argv":["/bin/true"],"flags":{}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wfDir, "cmd@v1.json"), []byte(`{"name":"cmd","version":1,"stages":[{"id":"run","kind":"command","command_ref":"step","access":"read_only"}],"edges":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "brief.md"), []byte("{{.ItemID}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defJSON := `{"definition":"ext-chart","version":1,"states":["queued","blocked","closed","published"],"ready":"queued","blocked":"blocked","closed":"closed","finished":["published","closed"],"transitions":[{"from":"queued","to":"published"}],"prerequisites":[],"completes":"hook","brief_template":"brief.md","hooks":{"argv":["./hook.sh"],"names":["complete-item"]}}`
	if err := os.WriteFile(filepath.Join(bundleDir, "definition.json"), []byte(defJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	policyPath := filepath.Join(scratch, "policy.json")
	writeLoopPolicyFile(t, policyPath, `{"default_backend":"fixture","preference":["fixture"],"max_failovers":1,"backends":{"fixture":{"adapter":"/bin/true","model":"fixture-model","effort":"low","timeout_seconds":60}}}`)

	itemStub := filepath.Join(scratch, "tillr-item")
	if err := os.WriteFile(itemStub, []byte("#!/bin/sh\nif [ \"$*\" = 'state --help' ]; then\n  echo '--store --item --state --now --reason --by --resolves-via --require-verdicts'\n  exit 0\nfi\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	storePath := filepath.Join(repoRoot, ".tillr", "state.db")
	storeBin := charterBundleStoreBin.Path(t)
	if code, out := runCLICmd(t, storeBin, "init", "--store", storePath, "--charter", bundleDir); code != 0 {
		t.Fatalf("tillr-store init --charter failed (%d):\n%s", code, out)
	}

	drainBin := charterBundleDrainBin.Path(t)
	// 1. Explicit --charter <bundleDir> passes loop --check with zero files in repoRoot/config/tillr.
	if code, out := runCLICmd(t, drainBin, "loop", "--check", "--store", storePath, "--root", repoRoot, "--policy", policyPath, "--item-bin", itemStub, "--charter", bundleDir); code != 0 {
		t.Fatalf("loop --check --charter <bundleDir> failed (%d):\n%s", code, out)
	}

	// 2. Recorded charter name in store resolves automatically via TILLR_CHARTER_PATH without --charter.
	t.Setenv("TILLR_CHARTER_PATH", filepath.Dir(bundleDir))
	if code, out := runCLICmd(t, drainBin, "loop", "--check", "--store", storePath, "--root", repoRoot, "--policy", policyPath, "--item-bin", itemStub); code != 0 {
		t.Fatalf("loop --check via TILLR_CHARTER_PATH failed (%d):\n%s", code, out)
	}

	// 3. Explicit --workflows-dir overrides workflow directory.
	altWF := filepath.Join(scratch, "alt-workflows")
	if err := os.MkdirAll(altWF, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(altWF, "cmd@v1.json"), []byte(`{"name":"cmd","version":1,"stages":[{"id":"run","kind":"command","command_ref":"step","access":"read_only"}],"edges":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := runCLICmd(t, drainBin, "loop", "--check", "--store", storePath, "--root", repoRoot, "--policy", policyPath, "--item-bin", itemStub, "--workflows-dir", altWF); code != 0 {
		t.Fatalf("loop --check --workflows-dir failed (%d):\n%s", code, out)
	}
}

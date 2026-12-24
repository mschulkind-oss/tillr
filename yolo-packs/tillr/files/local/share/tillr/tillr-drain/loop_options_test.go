package main_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

func setupLoopOptionTestRepo(t *testing.T) (root, storePath, tmpl, runBin, itemBin, passStub, configDir string, clearDrainEnv func()) {
	t.Helper()
	runBin, itemBin = faceSiblingBins(t)
	root, _, storePath, tmpl = newFaceLoopRepo(t, "", faceItemRecord("item_opt_test", "in-queue", ""))
	scripts := scratch(t, "scripts")
	adapter := writeExecScript(t, scripts, "adapter.sh", `
printf 'work\n' > change.txt
git add change.txt
git commit -q -m "work"
printf 'RESULT: done\n'
`)
	writeFile(t, filepath.Join(scripts, "pause-kind"), "stops-where-it-stands\n")
	writeFile(t, filepath.Join(scripts, "ending-capability"), "footer\n")
	passStub = writeExecScript(t, scripts, "pass.sh", `exit 0`)

	// Write default repo policy at config/tillr/backend-policy.json.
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

	// Write a second policy file inside the repo for [drain] policy tests.
	if err := os.WriteFile(filepath.Join(root, "config", "tillr", "alt-policy.json"), rawPol, 0o644); err != nil {
		t.Fatal(err)
	}

	// Write two named profiles in TILLR_CONFIG_DIR.
	configDir = scratch(t, "tillr-config")
	t.Setenv("TILLR_CONFIG_DIR", configDir)
	for _, name := range []string{"envprof", "tomlprof", "cliprof"} {
		if err := os.WriteFile(filepath.Join(configDir, "backend-policy."+name+".json"), rawPol, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Clear any inherited TILLR_DRAIN_* variables for clean isolation.
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "TILLR_DRAIN_") {
			t.Setenv(k, "")
		}
	}
	clearDrainEnv = func() {
		for _, kv := range os.Environ() {
			if k, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "TILLR_DRAIN_") {
				t.Setenv(k, "")
			}
		}
	}
	return root, storePath, tmpl, runBin, itemBin, passStub, configDir, clearDrainEnv
}

func findStartOption(opts []drain.StartOption, name string) (drain.StartOption, bool) {
	for _, opt := range opts {
		if opt.Name == name {
			return opt, true
		}
	}
	return drain.StartOption{}, false
}

func TestLoopStartOptionsPrecedenceAndReporting(t *testing.T) {
	// 1. Built-in default: no CLI, no .tillr.toml, no TILLR_DRAIN_*.
	t.Run("builtin_default", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		// Check tillr drain policy (--json and text).
		pCode, pJSON := invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, pJSON)
		}
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatalf("unmarshal policy --json: %v\n%s", err, pJSON)
		}
		if state.Source != "built-in default" || state.Profile != "" {
			t.Fatalf("unexpected PolicyState source/profile: %+v", state)
		}
		lanesOpt, ok := findStartOption(state.StartOptions, "lanes")
		if !ok || lanesOpt.Value != "2" || lanesOpt.Source != "built-in default" {
			t.Fatalf("unexpected lanes StartOption: %+v (all: %+v)", lanesOpt, state.StartOptions)
		}
		pCode, pText := invoke(t, "policy", "--root", root)
		if pCode != 0 {
			t.Fatalf("policy text exited %d:\n%s", pCode, pText)
		}
		if !strings.Contains(string(pText), "policy selection: source=built-in default") || !strings.Contains(string(pText), "start options:") {
			t.Fatalf("policy text output missing source or start options:\n%s", pText)
		}
	})

	// 2. Environment variable overrides built-in default.
	t.Run("environment_variable", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub, configDir, _ := setupLoopOptionTestRepo(t)
		t.Setenv("TILLR_DRAIN_PROFILE", "envprof")
		t.Setenv("TILLR_DRAIN_LANES", "3")
		t.Setenv("TILLR_DRAIN_REPLAY", "")
		t.Setenv("TILLR_DRAIN_ROLLING", "")
		t.Setenv("TILLR_DRAIN_FIXER_GATE", passStub)
		t.Setenv("TILLR_DRAIN_NO_NOTIFY", "true")
		t.Setenv("TILLR_DRAIN_EXIT_WHEN_DRAINED", "true")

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
			"--fallback-poll", "50ms",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		_, pJSON := invoke(t, "policy", "--root", root, "--json")
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatal(err)
		}
		wantRef := filepath.Join(configDir, "backend-policy.envprof.json")
		if state.Ref != wantRef || state.Source != "environment variable" || state.Profile != "envprof" {
			t.Fatalf("PolicyState = %+v, want ref=%q source=environment variable profile=envprof", state, wantRef)
		}
		if lanesOpt, ok := findStartOption(state.StartOptions, "lanes"); !ok || lanesOpt.Value != "3" || lanesOpt.Source != "environment variable" || lanesOpt.Detail != "TILLR_DRAIN_LANES" {
			t.Fatalf("unexpected lanes StartOption: %+v", lanesOpt)
		}
		if profOpt, ok := findStartOption(state.StartOptions, "profile"); !ok || profOpt.Value != "envprof" || profOpt.Source != "environment variable" || profOpt.Detail != "TILLR_DRAIN_PROFILE" {
			t.Fatalf("unexpected profile StartOption: %+v", profOpt)
		}
	})

	// 3. .tillr.toml configures shared policy; machine-local lane counts come from the environment or scale store.
	t.Run("toml_policy_env_lane_count", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub, configDir, _ := setupLoopOptionTestRepo(t)
		t.Setenv("TILLR_DRAIN_PROFILE", "nonexistent-env-profile")
		t.Setenv("TILLR_DRAIN_LANES", "1")
		tomlBody := `[drain]
profile = "tomlprof"
`
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
			t.Fatal(err)
		}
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		_, pJSON := invoke(t, "policy", "--root", root, "--json")
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatal(err)
		}
		wantRef := filepath.Join(configDir, "backend-policy.tomlprof.json")
		if state.Ref != wantRef || state.Source != ".tillr.toml" || state.Profile != "tomlprof" {
			t.Fatalf("PolicyState = %+v, want ref=%q source=.tillr.toml profile=tomlprof", state, wantRef)
		}
		if lanesOpt, ok := findStartOption(state.StartOptions, "lanes"); !ok || lanesOpt.Value != "1" || lanesOpt.Source != "environment variable" {
			t.Fatalf("unexpected machine-local lanes StartOption: %+v", lanesOpt)
		}
		if profOpt, ok := findStartOption(state.StartOptions, "profile"); !ok || profOpt.Value != "tomlprof" || profOpt.Source != ".tillr.toml" {
			t.Fatalf("unexpected profile StartOption: %+v", profOpt)
		}
	})

	// 4. Saved scale target overrides environment variable; CLI option overrides saved scale target.
	t.Run("saved_scale_target_and_cli_override", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub, configDir, _ := setupLoopOptionTestRepo(t)
		t.Setenv("TILLR_DRAIN_PROFILE", "envprof")
		t.Setenv("TILLR_DRAIN_LANES", "1")
		tomlBody := `[drain]
profile = "tomlprof"
`
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
			t.Fatal(err)
		}
		if sCode, sOut := invoke(t, "scale", "--store", storePath, "--lanes", "5"); sCode != 0 {
			t.Fatalf("scale exited %d:\n%s", sCode, sOut)
		}

		// Without --lanes on CLI, saved scale target (5) beats the machine-local env (1).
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		_, pJSON := invoke(t, "policy", "--root", root, "--json")
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatal(err)
		}
		if lanesOpt, ok := findStartOption(state.StartOptions, "lanes"); !ok || lanesOpt.Value != "5" || lanesOpt.Source != "saved scale target" {
			t.Fatalf("PolicyState.StartOptions did not record saved scale target: %+v", state.StartOptions)
		}

		// With --lanes 6 and --profile cliprof on CLI, CLI beats saved scale target and env.
		code, out = invoke(t,
			"loop",
			"--root", root,
			"--store", storePath,
			"--profile", "cliprof",
			"--lanes", "6",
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		_, pJSON = invoke(t, "policy", "--root", root, "--json")
		state = drain.PolicyState{}
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatal(err)
		}
		wantRef := filepath.Join(configDir, "backend-policy.cliprof.json")
		if state.Ref != wantRef || state.Source != "option" || state.Profile != "cliprof" {
			t.Fatalf("PolicyState = %+v, want ref=%q source=option profile=cliprof", state, wantRef)
		}
		if lanesOpt, ok := findStartOption(state.StartOptions, "lanes"); !ok || lanesOpt.Value != "6" || lanesOpt.Source != "option" || lanesOpt.Detail != "--lanes" {
			t.Fatalf("unexpected lanes StartOption after CLI override: %+v", lanesOpt)
		}
	})

	// 5. .tillr.toml [drain] policy resolves relative to <root>, and wins over [drain] profile.
	t.Run("toml_relative_policy_wins_over_profile", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
		tomlBody := `[drain]
policy = "config/tillr/alt-policy.json"
profile = "tomlprof"
`
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
			t.Fatal(err)
		}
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		_, pJSON := invoke(t, "policy", "--root", root, "--json")
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatal(err)
		}
		wantRef := filepath.Join(root, "config", "tillr", "alt-policy.json")
		if state.Ref != wantRef || state.Source != ".tillr.toml" {
			t.Fatalf("PolicyState = %+v, want ref=%q source=.tillr.toml", state, wantRef)
		}
	})

	// 6. Relative --root and --store are normalized to absolute paths so detached supervisors
	// running inside lane worktrees resolve their spec and store paths cleanly (TILLR-8).
	t.Run("relative_root_and_store_normalized_to_abs", func(t *testing.T) {
		root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
		relStore, err := filepath.Rel(root, storePath)
		if err != nil {
			t.Fatal(err)
		}
		// Build the binary before changing working directory to the temp repo.
		_ = drainBin(t)
		t.Chdir(root)
		code, out := invoke(t,
			"loop",
			"--root", ".",
			"--store", relStore,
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop with relative --root/--store exited %d:\n%s", code, out)
		}
		_, pJSON := invoke(t, "policy", "--root", root, "--json")
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatal(err)
		}
		storeOpt, ok := findStartOption(state.StartOptions, "store")
		if !ok || !filepath.IsAbs(storeOpt.Value) || storeOpt.Value != storePath {
			t.Fatalf("store StartOption = %+v, want absolute path %q", storeOpt, storePath)
		}
	})
}

func TestLoopInvalidEnvOrSettingsRefusesStartup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		envKey   string
		envVal   string
		extraEnv map[string]string
		toml     string
		wantSub  []string
	}{
		{
			name:    "non_numeric_lanes_env",
			envKey:  "TILLR_DRAIN_LANES",
			envVal:  "notanumber",
			wantSub: []string{"TILLR_DRAIN_LANES", "notanumber"},
		},
		{
			name:    "empty_lanes_env",
			envKey:  "TILLR_DRAIN_LANES",
			envVal:  "",
			wantSub: []string{"TILLR_DRAIN_LANES"},
		},
		{
			name:     "conflicting_max_agents_and_lanes_env",
			envKey:   "TILLR_DRAIN_MAX_AGENTS",
			envVal:   "3",
			extraEnv: map[string]string{"TILLR_DRAIN_LANES": "4"},
			wantSub:  []string{"TILLR_DRAIN_MAX_AGENTS", "TILLR_DRAIN_LANES"},
		},
		{
			name:    "missing_profile_env",
			envKey:  "TILLR_DRAIN_PROFILE",
			envVal:  "missing-prof",
			wantSub: []string{"TILLR_DRAIN_PROFILE", "missing-prof"},
		},
		{
			name:    "missing_policy_env",
			envKey:  "TILLR_DRAIN_POLICY",
			envVal:  "/no/such/policy.json",
			wantSub: []string{"TILLR_DRAIN_POLICY", "/no/such/policy.json"},
		},
		{
			name:    "invalid_bool_env",
			envKey:  "TILLR_DRAIN_NO_NOTIFY",
			envVal:  "maybe",
			wantSub: []string{"TILLR_DRAIN_NO_NOTIFY", "maybe"},
		},
		{
			name:    "invalid_duration_env",
			envKey:  "TILLR_DRAIN_BACKOFF_BASE",
			envVal:  "later",
			wantSub: []string{"TILLR_DRAIN_BACKOFF_BASE", "later"},
		},
		{
			name:    "invalid_toml_policy",
			toml:    "[drain]\npolicy = \"/abs/policy.json\"\n",
			wantSub: []string{".tillr.toml", "drain.policy", "/abs/policy.json"},
		},
		{
			name:    "invalid_toml_lanes",
			toml:    "[drain]\nlanes = 2\n",
			wantSub: []string{".tillr.toml", "drain.lanes"},
		},
		{
			name:    "missing_toml_profile",
			toml:    "[drain]\nprofile = \"missing-prof\"\n",
			wantSub: []string{".tillr.toml", "drain.profile", "missing-prof"},
		},
		{
			name:    "missing_toml_policy",
			toml:    "[drain]\npolicy = \"config/tillr/no-such-policy.json\"\n",
			wantSub: []string{".tillr.toml", "drain.policy", "no-such-policy.json"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
			if tc.envKey != "" {
				t.Setenv(tc.envKey, tc.envVal)
			}
			for k, v := range tc.extraEnv {
				t.Setenv(k, v)
			}
			if tc.toml != "" {
				if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tc.toml), 0o644); err != nil {
					t.Fatal(err)
				}
			}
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
				"--check",
			)
			if code != 2 {
				t.Fatalf("expected exit 2, got %d:\n%s", code, out)
			}
			for _, sub := range tc.wantSub {
				if !strings.Contains(string(out), sub) {
					t.Fatalf("output missing %q:\n%s", sub, out)
				}
			}
		})
	}
}

func TestProfileListPrecedenceRefusalsAndValidation(t *testing.T) {
	t.Run("precedence_env_then_toml_then_option_and_policy_override", func(t *testing.T) {
		// 1. Environment variable TILLR_DRAIN_PROFILES.
		root, storePath, tmpl, runBin, itemBin, passStub, configDir, _ := setupLoopOptionTestRepo(t)
		t.Setenv("TILLR_DRAIN_PROFILES", "envprof,tomlprof")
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("env profiles loop exited %d:\n%s", code, out)
		}
		pCode, pJSON := invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, pJSON)
		}
		var state drain.PolicyState
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatalf("unmarshal policy --json: %v\n%s", err, pJSON)
		}
		wantEnvRef := filepath.Join(configDir, "backend-policy.envprof.json")
		if state.Ref != wantEnvRef || state.Profile != "envprof" || state.ProfileIndex != 0 || state.Source != "environment variable" ||
			len(state.Profiles) != 2 || state.Profiles[0] != "envprof" || state.Profiles[1] != "tomlprof" {
			t.Fatalf("env PolicyState = %+v", state)
		}
		pCode, pText := invoke(t, "policy", "--root", root)
		if pCode != 0 {
			t.Fatalf("policy text exited %d:\n%s", pCode, pText)
		}
		if !strings.Contains(string(pText), "profiles=envprof,tomlprof (1/2)") {
			t.Fatalf("policy text missing profile list summary:\n%s", pText)
		}

		// 2. .tillr.toml [drain] profiles overrides TILLR_DRAIN_PROFILES.
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\nprofiles = [\"tomlprof\", \"envprof\"]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out = invoke(t,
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
			"--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("toml profiles loop exited %d:\n%s", code, out)
		}
		pCode, pJSON = invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, pJSON)
		}
		state = drain.PolicyState{}
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatalf("unmarshal policy --json: %v\n%s", err, pJSON)
		}
		wantTomlRef := filepath.Join(configDir, "backend-policy.tomlprof.json")
		if state.Ref != wantTomlRef || state.Profile != "tomlprof" || state.ProfileIndex != 0 || state.Source != ".tillr.toml" ||
			len(state.Profiles) != 2 || state.Profiles[0] != "tomlprof" || state.Profiles[1] != "envprof" {
			t.Fatalf("toml PolicyState = %+v", state)
		}

		// 3. CLI --profiles overrides .tillr.toml and environment.
		code, out = invoke(t,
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
			"--exit-when-drained",
			"--profiles", "cliprof, tomlprof",
		)
		if code != 0 {
			t.Fatalf("cli profiles loop exited %d:\n%s", code, out)
		}
		pCode, pJSON = invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, pJSON)
		}
		state = drain.PolicyState{}
		if err := json.Unmarshal(pJSON, &state); err != nil {
			t.Fatalf("unmarshal policy --json: %v\n%s", err, pJSON)
		}
		wantCLIRef := filepath.Join(configDir, "backend-policy.cliprof.json")
		if state.Ref != wantCLIRef || state.Profile != "cliprof" || state.ProfileIndex != 0 || state.Source != "option" ||
			len(state.Profiles) != 2 || state.Profiles[0] != "cliprof" || state.Profiles[1] != "tomlprof" {
			t.Fatalf("cli PolicyState = %+v", state)
		}

		// 4. --policy wins over --profiles without resolving missing profile names.
		explicitPolicy := filepath.Join(root, "config", "tillr", "alt-policy.json")
		code, out = invoke(t,
			"loop",
			"--root", root,
			"--store", storePath,
			"--run-bin", runBin,
			"--item-bin", itemBin,
			"--brief-template", tmpl,
			"--gate", passStub,
			"--land", passStub,
			"--verdict", passStub,
			"--policy", explicitPolicy,
			"--profiles", "missing1,missing2",
			"--check",
		)
		if code != 0 {
			t.Fatalf("--policy overriding --profiles exited %d:\n%s", code, out)
		}
	})

	t.Run("refuse_single_profile_and_list_together", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			args    []string
			toml    string
			env     map[string]string
			wantSub []string
		}{
			{
				name:    "cli_profile_and_profiles",
				args:    []string{"--profile", "cliprof", "--profiles", "cliprof,tomlprof"},
				wantSub: []string{"--profile", "--profiles"},
			},
			{
				name:    "toml_profile_and_profiles",
				toml:    "[drain]\nprofile = \"tomlprof\"\nprofiles = [\"tomlprof\", \"envprof\"]\n",
				wantSub: []string{"drain.profile", "drain.profiles"},
			},
			{
				name: "env_profile_and_profiles",
				env: map[string]string{
					"TILLR_DRAIN_PROFILE":  "envprof",
					"TILLR_DRAIN_PROFILES": "envprof,tomlprof",
				},
				wantSub: []string{"TILLR_DRAIN_PROFILE", "TILLR_DRAIN_PROFILES"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
				for k, v := range tc.env {
					t.Setenv(k, v)
				}
				if tc.toml != "" {
					if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tc.toml), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				baseArgs := []string{
					"loop",
					"--root", root,
					"--store", storePath,
					"--run-bin", runBin,
					"--item-bin", itemBin,
					"--brief-template", tmpl,
					"--gate", passStub,
					"--land", passStub,
					"--verdict", passStub,
					"--check",
				}
				code, out := invoke(t, append(baseArgs, tc.args...)...)
				if code != 2 {
					t.Fatalf("expected exit 2, got %d:\n%s", code, out)
				}
				for _, sub := range tc.wantSub {
					if !strings.Contains(string(out), sub) {
						t.Fatalf("output missing %q:\n%s", sub, out)
					}
				}
			})
		}
	})

	t.Run("second_profile_missing_or_invalid_stops_start_and_check_with_exit_2", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			secondName  string
			secondBody  string
			writeSecond bool
			wantSub     []string
		}{
			{
				name:        "missing_second_profile",
				secondName:  "no-such-prof",
				writeSecond: false,
				wantSub:     []string{"no-such-prof", "index 1 of 2"},
			},
			{
				name:        "malformed_json_second_profile",
				secondName:  "badjson",
				secondBody:  "{not-json",
				writeSecond: true,
				wantSub:     []string{"badjson", "index 1 of 2"},
			},
			{
				name:        "invalid_policy_second_profile",
				secondName:  "empty-policy",
				secondBody:  "{}\n",
				writeSecond: true,
				wantSub:     []string{"empty-policy", "index 1 of 2"},
			},
			{
				name:        "missing_adapter_second_profile",
				secondName:  "bad-adapter",
				secondBody:  `{"default_backend":"b","backends":{"b":{"adapter":"/no/such/adapter","model":"m","timeout":"1m"}}}` + "\n",
				writeSecond: true,
				wantSub:     []string{"bad-adapter", "index 1 of 2"},
			},
		} {
			for _, checkMode := range []bool{true, false} {
				modeName := "start"
				if checkMode {
					modeName = "check"
				}
				t.Run(tc.name+"_"+modeName, func(t *testing.T) {
					root, storePath, tmpl, runBin, itemBin, passStub, configDir, _ := setupLoopOptionTestRepo(t)
					if tc.writeSecond {
						if err := os.WriteFile(filepath.Join(configDir, "backend-policy."+tc.secondName+".json"), []byte(tc.secondBody), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					args := []string{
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
						"--exit-when-drained",
						"--profiles", "cliprof," + tc.secondName,
					}
					if checkMode {
						args = append(args, "--check")
					}
					code, out := invoke(t, args...)
					if code != 2 {
						t.Fatalf("expected exit 2, got %d:\n%s", code, out)
					}
					for _, sub := range tc.wantSub {
						if !strings.Contains(string(out), sub) {
							t.Fatalf("output missing %q:\n%s", sub, out)
						}
					}
				})
			}
		}
	})
}

func TestLoopProfileStartLineAndWaitingStatusLine(t *testing.T) {
	// Verify --check exits 0 and reports the selected profile names without asserting private sentence prose.
	root, storePath, tmpl, runBin, itemBin, passStub, configDir, clearEnv := setupLoopOptionTestRepo(t)
	defer clearEnv()
	t.Setenv("TILLR_CONFIG_DIR", configDir)
	tomlProf, err := os.ReadFile(filepath.Join(configDir, "backend-policy.tomlprof.json"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(configDir, "backend-policy.alpha.json"), string(tomlProf))
	writeFile(t, filepath.Join(configDir, "backend-policy.beta.json"), string(tomlProf))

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
		"--profiles", "alpha,beta",
		"--check",
	)
	if code != 0 {
		t.Fatalf("loop --check exited %d:\n%s", code, out)
	}
	for _, want := range []string{"alpha", "beta"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("loop --check output missing profile %q:\n%s", want, out)
		}
	}
}

func TestLoopLaneDefaultsFromUserConfigAndExpressEnv(t *testing.T) {
	runAndRead := func(t *testing.T, drainJSON string, env map[string]string, toml string) (drain.PolicyState, []byte) {
		t.Helper()
		root, storePath, tmpl, runBin, itemBin, passStub, configDir, _ := setupLoopOptionTestRepo(t)
		if drainJSON != "" {
			writeFile(t, filepath.Join(configDir, "drain.json"), drainJSON)
		}
		if toml != "" {
			writeFile(t, filepath.Join(root, ".tillr.toml"), toml)
		}
		for key, value := range env {
			t.Setenv(key, value)
		}
		code, out := invoke(t,
			"loop", "--root", root, "--store", storePath,
			"--run-bin", runBin, "--item-bin", itemBin, "--brief-template", tmpl,
			"--gate", passStub, "--land", passStub, "--verdict", passStub,
			"--replay", "", "--rolling", "", "--fixer-gate", passStub,
			"--no-notify", "--fallback-poll", "50ms", "--exit-when-drained",
		)
		if code != 0 {
			t.Fatalf("loop exited %d:\n%s", code, out)
		}
		pCode, raw := invoke(t, "policy", "--root", root, "--json")
		if pCode != 0 {
			t.Fatalf("policy --json exited %d:\n%s", pCode, raw)
		}
		var state drain.PolicyState
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatalf("unmarshal policy state: %v\n%s", err, raw)
		}
		return state, out
	}
	assertOption := func(t *testing.T, state drain.PolicyState, name, value, source, detail string) {
		t.Helper()
		opt, ok := findStartOption(state.StartOptions, name)
		if !ok || opt.Value != value || opt.Source != source || (detail != "" && opt.Detail != detail) {
			t.Fatalf("%s option = %+v, present=%v; want value=%q source=%q detail=%q", name, opt, ok, value, source, detail)
		}
	}

	t.Run("lane-only user defaults are independent of profile selection", func(t *testing.T) {
		state, _ := runAndRead(t, `{"ordinary_lanes":5,"express_lanes":2}`, nil, "")
		assertOption(t, state, "lanes", "5", "user-default", "")
		assertOption(t, state, "express-lanes", "2", "user-default", "")
	})

	t.Run("lanes is an ordinary alias and zero is a real express default", func(t *testing.T) {
		state, _ := runAndRead(t, `{"lanes":6,"express_lanes":0}`, nil, "")
		assertOption(t, state, "lanes", "6", "user-default", "")
		assertOption(t, state, "express-lanes", "0", "user-default", "")
	})

	t.Run("environment beats user defaults", func(t *testing.T) {
		state, _ := runAndRead(t, `{"ordinary_lanes":5,"express_lanes":2}`, map[string]string{
			"TILLR_DRAIN_LANES": "3", "TILLR_DRAIN_EXPRESS_LANES": "1",
		}, "")
		assertOption(t, state, "lanes", "3", "environment variable", "TILLR_DRAIN_LANES")
		assertOption(t, state, "express-lanes", "1", "environment variable", "TILLR_DRAIN_EXPRESS_LANES")
	})

	t.Run("repository settings beat environment", func(t *testing.T) {
		state, _ := runAndRead(t, `{"ordinary_lanes":5,"express_lanes":2}`, map[string]string{
			"TILLR_DRAIN_LANES": "3", "TILLR_DRAIN_EXPRESS_LANES": "1",
		}, "[drain]\nmax_agents = 7\n[lanes]\nexpress = 4\n")
		assertOption(t, state, "lanes", "7", ".tillr.toml", "drain.max_agents")
		assertOption(t, state, "express-lanes", "4", ".tillr.toml", "[lanes] express")
	})
}

func TestLoopRejectsInvalidExpressLaneEnvironment(t *testing.T) {
	root, storePath, tmpl, runBin, itemBin, passStub, _, _ := setupLoopOptionTestRepo(t)
	t.Setenv("TILLR_DRAIN_EXPRESS_LANES", "nope")
	code, out := invoke(t,
		"loop", "--root", root, "--store", storePath,
		"--run-bin", runBin, "--item-bin", itemBin, "--brief-template", tmpl,
		"--gate", passStub, "--land", passStub, "--verdict", passStub,
		"--check",
	)
	if code != 2 || !strings.Contains(string(out), "TILLR_DRAIN_EXPRESS_LANES") || !strings.Contains(string(out), "nonnegative integer") {
		t.Fatalf("loop exit=%d output=%s; want usage refusal for express lane env", code, out)
	}
}

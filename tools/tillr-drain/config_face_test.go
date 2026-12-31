package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/store"
)

func runConfigFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := configFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

func configFixture(t *testing.T) (root, storePath string) {
	t.Helper()
	// Point the per-user config directory at an empty directory so a real
	// ~/.config/tillr/drain.json cannot change the defaults under test.
	t.Setenv("TILLR_CONFIG_DIR", t.TempDir())
	root = t.TempDir()
	storePath = filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return root, storePath
}

func configJSON(t *testing.T, root, storePath string) map[string]configSetting {
	t.Helper()
	code, out := runConfigFace(t, "--root", root, "--store", storePath, "--json")
	if code != 0 {
		t.Fatalf("config --json exit %d: %s", code, out)
	}
	var doc struct {
		Settings []configSetting `json:"settings"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("config --json: %v\n%s", err, out)
	}
	by := map[string]configSetting{}
	for _, s := range doc.Settings {
		by[s.Key] = s
	}
	return by
}

func configEvents(t *testing.T, storePath string) []map[string]any {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []map[string]any
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind='drain.config-changed' ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConfigFaceReportsEverySettingWithItsPrecedenceSource(t *testing.T) {
	root, storePath := configFixture(t)
	by := configJSON(t, root, storePath)
	for _, key := range runtimeconfig.Keys[:6] {
		if _, ok := by[key]; !ok {
			t.Errorf("config omits %s", key)
		}
	}
	if got := by["ordinary_lanes"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 2 {
		t.Errorf("default ordinary_lanes = %+v, want 2 from the built-in default", got)
	}
	if got := by["min_lanes"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 1 {
		t.Errorf("default min_lanes = %+v, want 1 from the built-in default", got)
	}

	t.Setenv("TILLR_DRAIN_LANES", "4")
	if got := configJSON(t, root, storePath)["ordinary_lanes"]; got.Source != sourceEnv || asInt(got.Value) != 4 {
		t.Errorf("env ordinary_lanes = %+v, want 4 from TILLR_DRAIN_LANES", got)
	}

	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\nmax_agents = 5\n[lanes]\nexpress = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	by = configJSON(t, root, storePath)
	if got := by["ordinary_lanes"]; got.Source != sourceSettings || asInt(got.Value) != 5 {
		t.Errorf("toml ordinary_lanes = %+v, want 5 from .tillr.toml", got)
	}
	if got := by["express_lanes"]; got.Source != sourceSettings || asInt(got.Value) != 3 {
		t.Errorf("toml express_lanes = %+v, want 3 from .tillr.toml", got)
	}

	if err := drain.Scale(context.Background(), storePath, 7); err != nil {
		t.Fatal(err)
	}
	floor := 3
	if _, err := drain.ScaleTargets(context.Background(), storePath, drain.ScaleRequest{MinLanes: &floor}); err != nil {
		t.Fatal(err)
	}
	by = configJSON(t, root, storePath)
	if got := by["ordinary_lanes"]; got.Source != "operator" || asInt(got.Value) != 7 || got.Status == "" {
		t.Errorf("operator ordinary_lanes = %+v, want 7 from operator with a status", got)
	}
	if got := by["min_lanes"]; got.Source != "operator" || asInt(got.Value) != 3 || got.Status == "" {
		t.Errorf("operator min_lanes = %+v, want 3 from operator with a status", got)
	}
	code, text := runConfigFace(t, "--root", root, "--store", storePath)
	if code != 0 || text == "" {
		t.Fatalf("text config exit %d: %q", code, text)
	}
}

func TestConfigResetClearsOverridesAndRecordsThePreviousValue(t *testing.T) {
	root, storePath := configFixture(t)
	ctx := context.Background()
	at := time.Now().UTC()
	if _, err := runtimeconfig.Set(ctx, storePath, "express_lanes", 2, "op", at, true); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, "work_caps", map[string]int{"fixer": 1}, "op", at, false); err != nil {
		t.Fatal(err)
	}
	if got := configJSON(t, root, storePath)["work_caps"]; got.Source != "operator" {
		t.Fatalf("work_caps = %+v, want operator", got)
	}
	if code, out := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "alloc"); code != 0 {
		t.Fatalf("reset alloc exit %d: %s", code, out)
	}
	by := configJSON(t, root, storePath)
	if by["work_caps"].Source == "operator" {
		t.Errorf("work_caps still operator after reset alloc")
	}
	if by["express_lanes"].Source != "operator" {
		t.Errorf("reset alloc cleared express_lanes")
	}
	events := configEvents(t, storePath)
	last := events[len(events)-1]
	prev, _ := last["previous"].(map[string]any)
	if last["key"] != "work_caps" || last["value"] != nil || prev["fixer"] != float64(1) {
		t.Errorf("reset event = %v, want work_caps cleared from {fixer:1}", last)
	}
	if code, _ := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "all"); code != 0 {
		t.Fatalf("reset all exit %d", code)
	}
	if got := configJSON(t, root, storePath)["express_lanes"]; got.Source == "operator" {
		t.Errorf("express_lanes still operator after reset all")
	}
	if code, _ := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "bogus"); code != 2 {
		t.Errorf("reset bogus exit %d, want 2", code)
	}
}

func TestConfigChangedEventCarriesSourceActorAndLoopPresence(t *testing.T) {
	_, storePath := configFixture(t)
	at := time.Now().UTC()
	if _, err := runtimeconfig.Set(context.Background(), storePath, "backend_caps", map[string]*int{"claude": new(int)}, "pat", at, true); err != nil {
		t.Fatal(err)
	}
	if changed, err := runtimeconfig.Set(context.Background(), storePath, "backend_caps", map[string]*int{"claude": new(int)}, "pat", at, true); err != nil || changed {
		t.Fatalf("an unchanged value wrote: changed=%v err=%v", changed, err)
	}
	events := configEvents(t, storePath)
	if len(events) != 1 {
		t.Fatalf("events = %v, want one", events)
	}
	e := events[0]
	if e["key"] != "backend_caps" || e["source"] != "operator" || e["updated_by"] != "pat" || e["loop_present"] != true || e["previous"] != nil {
		t.Errorf("event = %v", e)
	}
}

func TestConfigFaceShowsSeatProfilePolicyStateAndBareReset(t *testing.T) {
	root, storePath := configFixture(t)
	ctx := context.Background()
	at := time.Now().UTC()

	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.OrdinaryLanes, 4, "op", at, false); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, runtimeconfig.SeatProfile, map[string]any{"profile": "claude-sub"}, "op", at, false); err != nil {
		t.Fatal(err)
	}
	loopDir := filepath.Join(root, ".tillr", "loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := `{"default_backend":"claude","seats":{"build":"claude"},"backends":{"claude":{"adapter":"run-claude","model":"sonnet","effort":"medium"}}}`
	ref := "/home/user/.config/tillr/backend-policy.claude-sub.json"
	ps := policy.PolicyState{
		Ref:      ref,
		Source:   "operator",
		Profile:  "claude-sub",
		Summary:  "Claude subscription",
		Hash:     policy.ContentHash([]byte(content)),
		DiskHash: policy.ContentHash([]byte(content)),
		Content:  content,
		Refusal:  "held in test",
	}
	if err := policy.WritePolicyState(root, ps, policy.PolicyChange{}); err != nil {
		t.Fatal(err)
	}

	code, jsonOut := runConfigFace(t, "--root", root, "--store", storePath, "--json")
	if code != 0 {
		t.Fatalf("config --json exit %d: %s", code, jsonOut)
	}
	var doc struct {
		Settings []configSetting    `json:"settings"`
		Policy   *configPolicyState `json:"policy"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &doc); err != nil {
		t.Fatalf("unmarshal config --json: %v\n%s", err, jsonOut)
	}
	by := map[string]configSetting{}
	for _, s := range doc.Settings {
		by[s.Key] = s
	}
	if sp, ok := by[runtimeconfig.SeatProfile]; !ok || sp.Source != "operator" {
		t.Fatalf("seat_profile setting = %+v, want operator", sp)
	}
	if doc.Policy == nil || doc.Policy.Profile != "claude-sub" || doc.Policy.Path != ref || doc.Policy.Source != "operator" || doc.Policy.Hash == "" || doc.Policy.Refusal != "held in test" {
		t.Fatalf("policy = %+v", doc.Policy)
	}

	code, textOut := runConfigFace(t, "--root", root, "--store", storePath)
	if code != 0 {
		t.Fatalf("config text exit %d: %s", code, textOut)
	}
	for _, want := range []string{"seat_profile", "claude-sub", "active_policy", ref, "profile: claude-sub", "source: operator", "hash: ", "refusal: held in test"} {
		if !containsStr(textOut, want) {
			t.Errorf("text output missing %q:\n%s", want, textOut)
		}
	}

	// Bare --reset clears both ordinary_lanes and seat_profile and emits drain.config-changed events.
	if code, out := runConfigFace(t, "--root", root, "--store", storePath, "--reset"); code != 0 {
		t.Fatalf("bare --reset exit %d: %s", code, out)
	}
	byAfter := configJSON(t, root, storePath)
	if byAfter[runtimeconfig.OrdinaryLanes].Source == "operator" {
		t.Errorf("ordinary_lanes still operator after bare --reset")
	}
	if byAfter[runtimeconfig.SeatProfile].Source == "operator" {
		t.Errorf("seat_profile still operator after bare --reset")
	}
	events := configEvents(t, storePath)
	clearedKeys := map[string]bool{}
	for _, ev := range events {
		if ev["value"] == nil {
			if k, ok := ev["key"].(string); ok {
				clearedKeys[k] = true
			}
		}
	}
	if !clearedKeys[runtimeconfig.OrdinaryLanes] || !clearedKeys[runtimeconfig.SeatProfile] {
		t.Errorf("bare --reset cleared events = %+v", clearedKeys)
	}
}

func TestConfigFaceCommentsMaxRunningFollowsOrdinaryLanesAndExplicitToml(t *testing.T) {
	root, storePath := configFixture(t)

	// Built-in default: follows ordinary_lanes (2).
	by := configJSON(t, root, storePath)
	if got := by["comments_max_running"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 2 {
		t.Fatalf("default comments_max_running = %+v, want 2 from built-in default", got)
	}

	// Follows ordinary_lanes when raised via env.
	t.Setenv("TILLR_DRAIN_LANES", "4")
	if got := configJSON(t, root, storePath)["comments_max_running"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 4 {
		t.Fatalf("env ordinary_lanes comments_max_running = %+v, want 4", got)
	}

	// Follows ordinary_lanes when [comments] omits max_running in .tillr.toml.
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\nmax_agents = 5\n[comments]\npaths = [\"docs/design/\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := configJSON(t, root, storePath)["comments_max_running"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 5 {
		t.Fatalf("toml without max_running comments_max_running = %+v, want 5", got)
	}

	// Follows ordinary_lanes when overridden by operator scale.
	if err := drain.Scale(context.Background(), storePath, 7); err != nil {
		t.Fatal(err)
	}
	if got := configJSON(t, root, storePath)["comments_max_running"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 7 {
		t.Fatalf("operator ordinary_lanes comments_max_running = %+v, want 7", got)
	}

	// Explicit [comments] max_running in .tillr.toml is honored over ordinary_lanes.
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\nmax_agents = 5\n[comments]\npaths = [\"docs/design/\"]\nmax_running = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := configJSON(t, root, storePath)["comments_max_running"]; got.Source != sourceSettings || asInt(got.Value) != 3 {
		t.Fatalf("explicit toml comments_max_running = %+v, want 3 from .tillr.toml", got)
	}
}

func TestConfigFaceGatePolicyDefaultsAndConfigured(t *testing.T) {
	root, storePath := configFixture(t)

	readDoc := func() (configGatePolicy, string) {
		t.Helper()
		code, jsonOut := runConfigFace(t, "--root", root, "--store", storePath, "--json")
		if code != 0 {
			t.Fatalf("config --json exit %d: %s", code, jsonOut)
		}
		var doc struct {
			GatePolicy *configGatePolicy `json:"gate_policy"`
		}
		if err := json.Unmarshal([]byte(jsonOut), &doc); err != nil {
			t.Fatalf("unmarshal config --json: %v\n%s", err, jsonOut)
		}
		if doc.GatePolicy == nil {
			t.Fatalf("config --json omitted gate_policy:\n%s", jsonOut)
		}
		code, textOut := runConfigFace(t, "--root", root, "--store", storePath)
		if code != 0 {
			t.Fatalf("config text exit %d: %s", code, textOut)
		}
		return *doc.GatePolicy, textOut
	}

	// 1. Absent gate-policy.json reports built-in defaults (pre-gate, disabled cadence, cap=4).
	gp, textOut := readDoc()
	if gp.Mode != "pre-gate" || gp.LandingStrategy != "before-merge" || gp.LaneBase != "green" || gp.BudgetMS != 10000 {
		t.Fatalf("default gate_policy = %+v", gp)
	}
	if gp.HeavyCadence.Enabled || gp.HeavyCadence.IntervalMinutes != 0 || gp.HeavyCadence.CommitThreshold != 0 {
		t.Fatalf("default heavy_cadence = %+v, want disabled", gp.HeavyCadence)
	}
	if gp.ConcurrentGateCap != drain.DefaultMaxConcurrentGates || gp.ConcurrentGateCapSource != sourceBuiltinDefault {
		t.Fatalf("default concurrent_gate_cap = %d (%q), want %d (%q)", gp.ConcurrentGateCap, gp.ConcurrentGateCapSource, drain.DefaultMaxConcurrentGates, sourceBuiltinDefault)
	}
	if gp.Source != sourceBuiltinDefault || gp.ChecksDir != "tools/gate/checks" || gp.ChecksDirSource != sourceBuiltinDefault {
		t.Fatalf("default policy/checks sources = %+v", gp)
	}
	for _, want := range []string{
		"gate_policy",
		"pre-gate (before-merge, lane_base=green, budget_ms=10000)",
		"heavy_cadence: disabled",
		"concurrent_gate_cap: 4 (built-in default)",
		"checks_policy: built-in default",
		"checks_dir: tools/gate/checks (built-in default)",
	} {
		if !containsStr(textOut, want) {
			t.Errorf("default text output missing %q:\n%s", want, textOut)
		}
	}

	// 2. Configured gate-policy.json (post-gate + heavy_cadence), .tillr.toml checks_dir, and env concurrent gate cap.
	policyDir := filepath.Join(root, "config", "tillr")
	if err := os.MkdirAll(policyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	policyJSON := `{
  "landing_strategy": "after-merge",
  "budget_ms": 15000,
  "lane_base": "tip",
  "heavy_cadence": {
    "interval_minutes": 120,
    "commit_threshold": 30,
    "decouple_trunk": true
  },
  "test_budgets": {
    "pre_gate_budget_ms": 120000
  }
}`
	if err := os.WriteFile(filepath.Join(policyDir, "gate-policy.json"), []byte(policyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[gate]\nchecks_dir = \"custom/checks\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_DRAIN_MAX_CONCURRENT_GATES", "6")

	gp, textOut = readDoc()
	if gp.Mode != "post-gate" || gp.LandingStrategy != "after-merge" || gp.LaneBase != "tip" || gp.BudgetMS != 15000 || gp.PreGateBudgetMS != 120000 {
		t.Fatalf("configured gate_policy = %+v", gp)
	}
	if !gp.HeavyCadence.Enabled || gp.HeavyCadence.IntervalMinutes != 120 || gp.HeavyCadence.CommitThreshold != 30 || !gp.HeavyCadence.DecoupleTrunk {
		t.Fatalf("configured heavy_cadence = %+v", gp.HeavyCadence)
	}
	if gp.ConcurrentGateCap != 6 || gp.ConcurrentGateCapSource != "environment variable (TILLR_DRAIN_MAX_CONCURRENT_GATES)" {
		t.Fatalf("env concurrent_gate_cap = %d (%q)", gp.ConcurrentGateCap, gp.ConcurrentGateCapSource)
	}
	if gp.Source != "config/tillr/gate-policy.json" || gp.Hash == "" || gp.ChecksDir != "custom/checks" || gp.ChecksDirSource != ".tillr.toml ([gate] checks_dir)" {
		t.Fatalf("configured policy/checks sources = %+v", gp)
	}
	for _, want := range []string{
		"post-gate (after-merge, lane_base=tip, budget_ms=15000)",
		"heavy_cadence: interval=120m, commits=30, decouple_trunk=true",
		"concurrent_gate_cap: 6 (environment variable (TILLR_DRAIN_MAX_CONCURRENT_GATES))",
		"checks_policy: config/tillr/gate-policy.json (sha256:",
		"checks_dir: custom/checks (.tillr.toml ([gate] checks_dir))",
	} {
		if !containsStr(textOut, want) {
			t.Errorf("configured text output missing %q:\n%s", want, textOut)
		}
	}
}

func containsStr(haystack, needle string) bool {
	return len(needle) == 0 || (len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})())
}

package testbudgets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const DefaultAllowlistFile = "tools/gate-timing-declarations.json"

// Policy holds the parsed optional test_budgets section of config/tillr/gate-policy.json.
type Policy struct {
	Present           bool
	PreGateBudgetMS   *int64
	PostMergePackages []string
	PostMergeTests    map[string][]string
	TopSlowestTests   int
	Checks            map[string]CheckBudget
	Structural        StructuralPolicy
	Drift             DriftPolicy
}

// CheckBudget holds advisory CPU and wall-clock targets for a check.
type CheckBudget struct {
	CPUBudgetMS  *int64
	WallTargetMS *int64
}

// StructuralPolicy configures diff-scoped AST structural checks.
type StructuralPolicy struct {
	ForbidExplicitSleep   ExplicitSleepRule
	ForbidRedundantBuilds RedundantBuildsRule
	RequireParallelTests  ParallelTestsRule
}

// ExplicitSleepRule configures forbid_explicit_sleep.
type ExplicitSleepRule struct {
	Mode          string
	AllowlistFile string
}

// RedundantBuildsRule configures forbid_redundant_builds.
type RedundantBuildsRule struct {
	Mode                string
	MaxBuildsPerPackage int
	AllowlistFile       string
}

// ParallelTestsRule configures require_parallel_tests.
type ParallelTestsRule struct {
	Mode         string
	Packages     []string
	OptOutMarker string
}

// DriftPolicy configures asynchronous slow-check drift maintenance filing.
type DriftPolicy struct {
	FileMaintenanceItem        bool
	WindowRuns                 int
	MinOverTargetRuns          int
	ThrottleOverBudgetPackages bool
}

// DefaultAbsent returns the backward-compatible defaults when test_budgets is absent.
func DefaultAbsent() Policy {
	return Policy{
		Present:         false,
		TopSlowestTests: 10,
		Checks:          map[string]CheckBudget{},
		Structural: StructuralPolicy{
			ForbidExplicitSleep: ExplicitSleepRule{
				Mode:          "off",
				AllowlistFile: DefaultAllowlistFile,
			},
			ForbidRedundantBuilds: RedundantBuildsRule{
				Mode:                "off",
				MaxBuildsPerPackage: 1,
				AllowlistFile:       DefaultAllowlistFile,
			},
			RequireParallelTests: ParallelTestsRule{
				Mode:         "off",
				OptOutMarker: "tillr:serial",
			},
		},
		Drift: DriftPolicy{
			FileMaintenanceItem: false,
			WindowRuns:          10,
			MinOverTargetRuns:   3,
		},
	}
}

func defaultPresent() Policy {
	p := DefaultAbsent()
	p.Present = true
	p.Structural.RequireParallelTests.Mode = "profile"
	return p
}

// IsPostMergePackage reports whether importPath is explicitly marked post-merge.
func (p Policy) IsPostMergePackage(importPath string) bool {
	norm := strings.TrimSpace(importPath)
	for _, entry := range p.PostMergePackages {
		if entry == norm {
			return true
		}
	}
	return false
}

// PostMergeTestMap returns a copy of PostMergeTests as package -> test -> true.
func (p Policy) PostMergeTestMap() map[string]map[string]bool {
	if len(p.PostMergeTests) == 0 {
		return nil
	}
	out := make(map[string]map[string]bool, len(p.PostMergeTests))
	for pkg, tests := range p.PostMergeTests {
		if len(tests) == 0 {
			continue
		}
		m := make(map[string]bool, len(tests))
		for _, t := range tests {
			m[t] = true
		}
		out[pkg] = m
	}
	return out
}

// PackageExceedsPreGateBudget reports whether cpuMS exceeds the configured pre_gate_budget_ms.
func (p Policy) PackageExceedsPreGateBudget(cpuMS int64) bool {
	return p.PreGateBudgetMS != nil && cpuMS > *p.PreGateBudgetMS
}

// ResolveCheck returns the effective CheckBudget for checkID, applying field-by-field
// fallback from "*" when present.
func (p Policy) ResolveCheck(checkID string) CheckBudget {
	var out CheckBudget
	if wildcard, ok := p.Checks["*"]; ok {
		out.CPUBudgetMS = wildcard.CPUBudgetMS
		out.WallTargetMS = wildcard.WallTargetMS
	}
	if exact, ok := p.Checks[checkID]; ok {
		if exact.CPUBudgetMS != nil {
			out.CPUBudgetMS = exact.CPUBudgetMS
		}
		if exact.WallTargetMS != nil {
			out.WallTargetMS = exact.WallTargetMS
		}
	}
	return out
}

// ReadFile reads config/tillr/gate-policy.json (or any given path) and parses test_budgets.
// If the file does not exist, DefaultAbsent() is returned with absent=true, err=nil.
func ReadFile(path string) (Policy, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return DefaultAbsent(), true, nil
	}
	if err != nil {
		return Policy{}, false, fmt.Errorf("reading gate policy %s: %v", path, err)
	}
	p, err := ParseGatePolicyBytes(raw, path)
	return p, false, err
}

// ReadRepo reads <root>/config/tillr/gate-policy.json and parses test_budgets.
func ReadRepo(root string) (Policy, bool, error) {
	return ReadFile(filepath.Join(root, "config", "tillr", "gate-policy.json"))
}

// ParseGatePolicyBytes parses test_budgets from raw gate-policy.json bytes.
func ParseGatePolicyBytes(raw []byte, label string) (Policy, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return Policy{}, fmt.Errorf("gate policy %s must be a JSON object: %v", label, err)
	}
	var topPreGate *int64
	if v, ok := top["pre_gate_budget_ms"]; ok {
		n, err := parsePositiveInt64(v)
		if err != nil {
			return Policy{}, fmt.Errorf("gate policy %s: pre_gate_budget_ms=%s; want a positive integer", label, bytes.TrimSpace(v))
		}
		topPreGate = &n
	}
	var topPostMerge []string
	if v, ok := top["post_merge_packages"]; ok {
		pkgs, err := parseStringArray(v, label, "post_merge_packages")
		if err != nil {
			return Policy{}, err
		}
		topPostMerge = pkgs
	}
	tbRaw, ok := top["test_budgets"]
	if !ok {
		p := DefaultAbsent()
		if topPreGate != nil {
			p.PreGateBudgetMS = topPreGate
		}
		if topPostMerge != nil {
			p.PostMergePackages = topPostMerge
		}
		return p, nil
	}
	p, err := ParseRaw(tbRaw, label)
	if err != nil {
		return Policy{}, err
	}
	if p.PreGateBudgetMS == nil && topPreGate != nil {
		p.PreGateBudgetMS = topPreGate
	}
	if p.PostMergePackages == nil && topPostMerge != nil {
		p.PostMergePackages = topPostMerge
	}
	return p, nil
}

// ParseRaw parses the value of the "test_budgets" key.
func ParseRaw(raw json.RawMessage, label string) (Policy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return Policy{}, fmt.Errorf("gate policy %s: test_budgets=%s; want a JSON object", label, trimmed)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return Policy{}, fmt.Errorf("gate policy %s: test_budgets=%s; want a JSON object", label, trimmed)
	}
	if _, bad := obj["cpu_block_multiplier"]; bad {
		return Policy{}, fmt.Errorf("gate policy %s: test_budgets.cpu_block_multiplier is forbidden (cpu_budget_ms is strictly advisory per OQ-TB1)", label)
	}

	p := defaultPresent()

	if v, ok := obj["pre_gate_budget_ms"]; ok {
		n, err := parsePositiveInt64(v)
		if err != nil {
			return Policy{}, fmt.Errorf("gate policy %s: test_budgets.pre_gate_budget_ms=%s; want a positive integer", label, bytes.TrimSpace(v))
		}
		p.PreGateBudgetMS = &n
	}

	if v, ok := obj["post_merge_packages"]; ok {
		pkgs, err := parseStringArray(v, label, "test_budgets.post_merge_packages")
		if err != nil {
			return Policy{}, err
		}
		p.PostMergePackages = pkgs
	}

	if v, ok := obj["post_merge_tests"]; ok {
		pmt, err := parseStringArrayMap(v, label, "test_budgets.post_merge_tests")
		if err != nil {
			return Policy{}, err
		}
		p.PostMergeTests = pmt
	}

	if v, ok := obj["top_slowest_tests"]; ok {
		n, err := parseInt64Strict(v)
		if err != nil {
			return Policy{}, fmt.Errorf("gate policy %s: test_budgets.top_slowest_tests=%s; want an integer", label, bytes.TrimSpace(v))
		}
		if n < 1 {
			n = 1
		} else if n > 100 {
			n = 100
		}
		p.TopSlowestTests = int(n)
	}

	if v, ok := obj["checks"]; ok {
		checks, err := parseChecks(v, label)
		if err != nil {
			return Policy{}, err
		}
		p.Checks = checks
	}

	if v, ok := obj["structural"]; ok {
		st, err := parseStructural(v, label, p.Structural)
		if err != nil {
			return Policy{}, err
		}
		p.Structural = st
	}

	if v, ok := obj["drift"]; ok {
		dr, err := parseDrift(v, label, p.Drift)
		if err != nil {
			return Policy{}, err
		}
		p.Drift = dr
	}

	return p, nil
}

func parseChecks(raw json.RawMessage, label string) (map[string]CheckBudget, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil, fmt.Errorf("gate policy %s: test_budgets.checks=null; want a JSON object", label)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("gate policy %s: test_budgets.checks=%s; want a JSON object", label, trimmed)
	}
	if _, bad := obj["cpu_block_multiplier"]; bad {
		return nil, fmt.Errorf("gate policy %s: test_budgets.checks.cpu_block_multiplier is forbidden (cpu_budget_ms is strictly advisory per OQ-TB1)", label)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]CheckBudget, len(obj))
	for _, k := range keys {
		entryTrimmed := bytes.TrimSpace(obj[k])
		if string(entryTrimmed) == "null" {
			return nil, fmt.Errorf("gate policy %s: test_budgets.checks.%s=null; want a JSON object", label, k)
		}
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(entryTrimmed, &entry); err != nil || entry == nil {
			return nil, fmt.Errorf("gate policy %s: test_budgets.checks.%s=%s; want a JSON object", label, k, entryTrimmed)
		}
		if _, bad := entry["cpu_block_multiplier"]; bad {
			return nil, fmt.Errorf("gate policy %s: test_budgets.checks.%s.cpu_block_multiplier is forbidden (cpu_budget_ms is strictly advisory per OQ-TB1)", label, k)
		}
		var cb CheckBudget
		for ek, ev := range entry {
			if strings.HasSuffix(ek, "_ms") {
				val, err := parsePositiveInt64(ev)
				if err != nil {
					return nil, fmt.Errorf("gate policy %s: test_budgets.checks.%s.%s=%s; want a positive integer", label, k, ek, bytes.TrimSpace(ev))
				}
				switch ek {
				case "cpu_budget_ms":
					vCopy := val
					cb.CPUBudgetMS = &vCopy
				case "wall_target_ms":
					vCopy := val
					cb.WallTargetMS = &vCopy
				}
			}
		}
		out[k] = cb
	}
	return out, nil
}

func parseStructural(raw json.RawMessage, label string, def StructuralPolicy) (StructuralPolicy, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return StructuralPolicy{}, fmt.Errorf("gate policy %s: test_budgets.structural=null; want a JSON object", label)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return StructuralPolicy{}, fmt.Errorf("gate policy %s: test_budgets.structural=%s; want a JSON object", label, trimmed)
	}
	if _, bad := obj["cpu_block_multiplier"]; bad {
		return StructuralPolicy{}, fmt.Errorf("gate policy %s: test_budgets.structural.cpu_block_multiplier is forbidden", label)
	}

	out := def
	if v, ok := obj["forbid_explicit_sleep"]; ok {
		r, err := parseRuleObject(v, label, "forbid_explicit_sleep")
		if err != nil {
			return StructuralPolicy{}, err
		}
		if m, has := r["mode"]; has {
			mode, err := parseMode(m, label, "test_budgets.structural.forbid_explicit_sleep.mode")
			if err != nil {
				return StructuralPolicy{}, err
			}
			out.ForbidExplicitSleep.Mode = mode
		}
		if a, has := r["allowlist_file"]; has {
			af, err := parseNonNullString(a, label, "test_budgets.structural.forbid_explicit_sleep.allowlist_file")
			if err != nil {
				return StructuralPolicy{}, err
			}
			out.ForbidExplicitSleep.AllowlistFile = af
		}
	}

	if v, ok := obj["forbid_redundant_builds"]; ok {
		r, err := parseRuleObject(v, label, "forbid_redundant_builds")
		if err != nil {
			return StructuralPolicy{}, err
		}
		if m, has := r["mode"]; has {
			mode, err := parseMode(m, label, "test_budgets.structural.forbid_redundant_builds.mode")
			if err != nil {
				return StructuralPolicy{}, err
			}
			out.ForbidRedundantBuilds.Mode = mode
		}
		if a, has := r["allowlist_file"]; has {
			af, err := parseNonNullString(a, label, "test_budgets.structural.forbid_redundant_builds.allowlist_file")
			if err != nil {
				return StructuralPolicy{}, err
			}
			out.ForbidRedundantBuilds.AllowlistFile = af
		}
		if mb, has := r["max_builds_per_package"]; has {
			n, err := parsePositiveInt64(mb)
			if err != nil {
				return StructuralPolicy{}, fmt.Errorf("gate policy %s: test_budgets.structural.forbid_redundant_builds.max_builds_per_package=%s; want a positive integer", label, bytes.TrimSpace(mb))
			}
			out.ForbidRedundantBuilds.MaxBuildsPerPackage = int(n)
		}
	}

	if v, ok := obj["require_parallel_tests"]; ok {
		r, err := parseRuleObject(v, label, "require_parallel_tests")
		if err != nil {
			return StructuralPolicy{}, err
		}
		if m, has := r["mode"]; has {
			mode, err := parseMode(m, label, "test_budgets.structural.require_parallel_tests.mode")
			if err != nil {
				return StructuralPolicy{}, err
			}
			out.RequireParallelTests.Mode = mode
		}
		if om, has := r["opt_out_marker"]; has {
			marker, err := parseNonNullString(om, label, "test_budgets.structural.require_parallel_tests.opt_out_marker")
			if err != nil {
				return StructuralPolicy{}, err
			}
			out.RequireParallelTests.OptOutMarker = marker
		}
		if pkgs, has := r["packages"]; has {
			pTrim := bytes.TrimSpace(pkgs)
			if string(pTrim) == "null" {
				return StructuralPolicy{}, fmt.Errorf("gate policy %s: test_budgets.structural.require_parallel_tests.packages=null; want a string array", label)
			}
			var rawList []json.RawMessage
			if err := json.Unmarshal(pTrim, &rawList); err != nil {
				return StructuralPolicy{}, fmt.Errorf("gate policy %s: test_budgets.structural.require_parallel_tests.packages=%s; want a string array", label, pTrim)
			}
			parsed := make([]string, 0, len(rawList))
			for idx, elem := range rawList {
				s, err := parseNonNullString(elem, label, fmt.Sprintf("test_budgets.structural.require_parallel_tests.packages[%d]", idx))
				if err != nil {
					return StructuralPolicy{}, err
				}
				parsed = append(parsed, s)
			}
			out.RequireParallelTests.Packages = parsed
		}
	}

	return out, nil
}

func parseDrift(raw json.RawMessage, label string, def DriftPolicy) (DriftPolicy, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift=null; want a JSON object", label)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift=%s; want a JSON object", label, trimmed)
	}
	if _, bad := obj["cpu_block_multiplier"]; bad {
		return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift.cpu_block_multiplier is forbidden", label)
	}

	out := def
	if v, ok := obj["file_maintenance_item"]; ok {
		vt := bytes.TrimSpace(v)
		if string(vt) == "null" || json.Unmarshal(vt, &out.FileMaintenanceItem) != nil {
			return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift.file_maintenance_item=%s; want a boolean", label, vt)
		}
	}
	if v, ok := obj["window_runs"]; ok {
		n, err := parsePositiveInt64(v)
		if err != nil {
			return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift.window_runs=%s; want a positive integer", label, bytes.TrimSpace(v))
		}
		out.WindowRuns = int(n)
	}
	if v, ok := obj["min_over_target_runs"]; ok {
		n, err := parsePositiveInt64(v)
		if err != nil {
			return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift.min_over_target_runs=%s; want a positive integer", label, bytes.TrimSpace(v))
		}
		out.MinOverTargetRuns = int(n)
	}
	if v, ok := obj["throttle_over_budget_packages"]; ok {
		vt := bytes.TrimSpace(v)
		if string(vt) == "null" || json.Unmarshal(vt, &out.ThrottleOverBudgetPackages) != nil {
			return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift.throttle_over_budget_packages=%s; want a boolean", label, vt)
		}
	}
	if out.MinOverTargetRuns > out.WindowRuns {
		return DriftPolicy{}, fmt.Errorf("gate policy %s: test_budgets.drift.min_over_target_runs (%d) must be <= window_runs (%d)", label, out.MinOverTargetRuns, out.WindowRuns)
	}
	return out, nil
}

func parseRuleObject(raw json.RawMessage, label, name string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil, fmt.Errorf("gate policy %s: test_budgets.structural.%s=null; want a JSON object", label, name)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("gate policy %s: test_budgets.structural.%s=%s; want a JSON object", label, name, trimmed)
	}
	return obj, nil
}

func parseMode(raw json.RawMessage, label, field string) (string, error) {
	s, err := parseNonNullString(raw, label, field)
	if err != nil {
		return "", err
	}
	switch s {
	case "off", "profile", "block":
		return s, nil
	default:
		return "", fmt.Errorf("gate policy %s: %s=%s; want off, profile, or block", label, field, bytes.TrimSpace(raw))
	}
}

func parseStringArrayMap(raw json.RawMessage, label, field string) (map[string][]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil, fmt.Errorf("gate policy %s: %s=null; want a JSON object", label, field)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("gate policy %s: %s=%s; want a JSON object", label, field, trimmed)
	}
	out := make(map[string][]string, len(obj))
	for k, v := range obj {
		if strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("gate policy %s: %s contains an empty package key", label, field)
		}
		arr, err := parseStringArray(v, label, fmt.Sprintf("%s[%q]", field, k))
		if err != nil {
			return nil, err
		}
		out[k] = arr
	}
	return out, nil
}

func parseStringArray(raw json.RawMessage, label, field string) ([]string, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil, fmt.Errorf("gate policy %s: %s=null; want a string array", label, field)
	}
	var rawList []json.RawMessage
	if err := json.Unmarshal(trimmed, &rawList); err != nil {
		return nil, fmt.Errorf("gate policy %s: %s=%s; want a string array", label, field, trimmed)
	}
	out := make([]string, 0, len(rawList))
	for idx, elem := range rawList {
		s, err := parseNonNullString(elem, label, fmt.Sprintf("%s[%d]", field, idx))
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("gate policy %s: %s[%d] must be non-empty", label, field, idx)
		}
		out = append(out, s)
	}
	return out, nil
}

func parseNonNullString(raw json.RawMessage, label, field string) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return "", fmt.Errorf("gate policy %s: %s=null; want a string", label, field)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("gate policy %s: %s=%s; want a string", label, field, trimmed)
	}
	return s, nil
}

func parsePositiveInt64(raw json.RawMessage) (int64, error) {
	n, err := parseInt64Strict(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("not a positive integer")
	}
	return n, nil
}

func parseInt64Strict(raw json.RawMessage) (int64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0, fmt.Errorf("null")
	}
	// Reject booleans, strings, arrays, objects, floats.
	if trimmed[0] == '"' || trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == 't' || trimmed[0] == 'f' {
		return 0, fmt.Errorf("not an integer")
	}
	n, err := strconv.ParseInt(string(trimmed), 10, 64)
	if err != nil {
		return 0, err
	}
	return n, nil
}

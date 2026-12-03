package testbudgets

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// HeavyCadencePolicy configures when post-merge heavy suites run and whether
// their results are decoupled from trunk red/green outside release mode.
type HeavyCadencePolicy struct {
	Present         bool
	IntervalMinutes int64
	CommitThreshold int64
	DecoupleTrunk   bool
}

// Enabled reports whether a schedule interval or commit-count threshold is configured.
func (p HeavyCadencePolicy) Enabled() bool {
	return p.IntervalMinutes > 0 || p.CommitThreshold > 0
}

// DefaultHeavyCadenceAbsent returns the backward-compatible defaults when heavy_cadence is absent.
func DefaultHeavyCadenceAbsent() HeavyCadencePolicy {
	return HeavyCadencePolicy{}
}

// ReadHeavyCadenceFile reads config/tillr/gate-policy.json (or any given path) and parses heavy_cadence.
// If the file does not exist, DefaultHeavyCadenceAbsent() is returned with absent=true, err=nil.
func ReadHeavyCadenceFile(path string) (HeavyCadencePolicy, bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return DefaultHeavyCadenceAbsent(), true, nil
	}
	if err != nil {
		return HeavyCadencePolicy{}, false, fmt.Errorf("reading gate policy %s: %v", path, err)
	}
	p, err := ParseHeavyCadenceBytes(raw, path)
	return p, false, err
}

// ReadHeavyCadenceRepo reads <root>/config/tillr/gate-policy.json and parses heavy_cadence.
func ReadHeavyCadenceRepo(root string) (HeavyCadencePolicy, bool, error) {
	return ReadHeavyCadenceFile(filepath.Join(root, "config", "tillr", "gate-policy.json"))
}

// ParseHeavyCadenceBytes parses heavy_cadence from raw gate-policy.json bytes.
func ParseHeavyCadenceBytes(raw []byte, label string) (HeavyCadencePolicy, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return HeavyCadencePolicy{}, fmt.Errorf("gate policy %s must be a JSON object: %v", label, err)
	}
	hcRaw, ok := top["heavy_cadence"]
	if !ok {
		return DefaultHeavyCadenceAbsent(), nil
	}
	return ParseHeavyCadenceRaw(hcRaw, label)
}

// ParseHeavyCadenceRaw parses the heavy_cadence JSON object.
func ParseHeavyCadenceRaw(raw json.RawMessage, label string) (HeavyCadencePolicy, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "null" {
		return HeavyCadencePolicy{}, fmt.Errorf("gate policy %s: heavy_cadence=null; want a JSON object", label)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return HeavyCadencePolicy{}, fmt.Errorf("gate policy %s: heavy_cadence=%s; want a JSON object", label, trimmed)
	}
	for k := range fields {
		switch k {
		case "interval_minutes", "commit_threshold", "decouple_trunk":
		default:
			return HeavyCadencePolicy{}, fmt.Errorf("gate policy %s: heavy_cadence has unknown field %q", label, k)
		}
	}
	out := HeavyCadencePolicy{
		Present:       true,
		DecoupleTrunk: true,
	}
	parseNonNegInt := func(key string, target *int64) error {
		v, ok := fields[key]
		if !ok {
			return nil
		}
		if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, target) != nil || *target < 0 {
			return fmt.Errorf("gate policy %s: heavy_cadence.%s=%s; want a non-negative integer", label, key, strings.TrimSpace(string(v)))
		}
		return nil
	}
	if err := parseNonNegInt("interval_minutes", &out.IntervalMinutes); err != nil {
		return HeavyCadencePolicy{}, err
	}
	if err := parseNonNegInt("commit_threshold", &out.CommitThreshold); err != nil {
		return HeavyCadencePolicy{}, err
	}
	if v, ok := fields["decouple_trunk"]; ok {
		if strings.TrimSpace(string(v)) == "null" || json.Unmarshal(v, &out.DecoupleTrunk) != nil {
			return HeavyCadencePolicy{}, fmt.Errorf("gate policy %s: heavy_cadence.decouple_trunk=%s; want a boolean", label, strings.TrimSpace(string(v)))
		}
	}
	return out, nil
}

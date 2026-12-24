// Package loops implements composable audit and meta-loop configurations,
// mechanical checkpoint verification, failure-shape clustering, and Owner
// Brainstorm Brief emission (docs/reference/composable-audit-loops.md).
package loops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SchemaVersion is the supported loop configuration schema version.
const SchemaVersion = 1

// KindMetaLoop is the required kind for supervisory meta-loops.
const KindMetaLoop = "meta-loop"

var (
	slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

	validTriggerTypes = map[string]bool{
		"schedule":   true,
		"watch-wake": true,
		"threshold":  true,
		"manual":     true,
	}

	validViolationPolicies = map[string]bool{
		"refuse-close": true,
		"escalate":     true,
	}
)

// Config is one declarative composable loop configuration loaded from
// config/tillr/loops/<id>.json.
type Config struct {
	Version        int                   `json:"version"`
	ID             string                `json:"id"`
	Kind           string                `json:"kind"`
	Charters       []string              `json:"charters"`
	Trigger        TriggerConfig         `json:"trigger"`
	Prose          ProseConfig           `json:"prose"`
	Mechanical     MechanicalConfig      `json:"mechanical"`
	BugClassAudit  *BugClassAuditConfig  `json:"bug_class_audit,omitempty"`
	DeepDiveAudit  *DeepDiveAuditConfig  `json:"deep_dive_audit,omitempty"`
	SlowCheckAudit *SlowCheckAuditConfig `json:"slow_check_audit,omitempty"`
	DocDriftAudit  *DocDriftAuditConfig  `json:"doc_drift_audit,omitempty"`
	RunEfficiency  *RunEfficiencyConfig  `json:"run_efficiency_audit,omitempty"`
	CodeAudit      *CodeAuditConfig      `json:"code_audit,omitempty"`
	Responsibility string                `json:"responsibility,omitempty"`
	Responder      string                `json:"responder,omitempty"`
	Cadence        string                `json:"cadence,omitempty"`
	Grace          string                `json:"grace,omitempty"`
	PressureSteps  []PressureStepConfig  `json:"pressure_steps,omitempty"`
	Completion     string                `json:"completion,omitempty"`
}

// PressureStepConfig declares one age-based delivery level.
type PressureStepConfig struct {
	After string `json:"after"`
	Level string `json:"level"`
}

// TriggerConfig declares when a composable loop fires.
type TriggerConfig struct {
	Type          string   `json:"type"`
	Interval      string   `json:"interval,omitempty"`
	TimerName     string   `json:"timer_name,omitempty"`
	EveryLandings int      `json:"every_landings,omitempty"`
	RuleIDs       []string `json:"rule_ids,omitempty"`
	Events        []string `json:"events,omitempty"`
}

// ProseConfig holds natural-language guidance for the executing agent.
type ProseConfig struct {
	PlaybookFile  string   `json:"playbook_file,omitempty"`
	Instructions  string   `json:"instructions,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	ContextInputs []string `json:"context_inputs,omitempty"`
}

// MechanicalConfig declares deterministic checks enforced by tillr-audit.
type MechanicalConfig struct {
	Preconditions    []Precondition  `json:"preconditions"`
	EvidenceRequired []EvidenceSpec  `json:"evidence_required"`
	Postconditions   []Postcondition `json:"postconditions"`
	OnViolation      string          `json:"on_violation"`
}

// Precondition is a typed check verified before opening an audit cycle.
type Precondition struct {
	ID    string `json:"id"`
	Check string `json:"check"`
}

// EvidenceSpec declares a required evidence artifact kind and its required JSON fields.
type EvidenceSpec struct {
	Kind   string   `json:"kind"`
	Fields []string `json:"fields"`
}

// Postcondition is a deterministic predicate verified before closing a cycle.
type Postcondition struct {
	ID        string `json:"id"`
	Predicate string `json:"predicate"`
}

// BugClassAuditConfig configures rolling-window thresholds and structural
// failure shapes for the bug-class-audit loop.
type BugClassAuditConfig struct {
	Window          string             `json:"window,omitempty"`
	MinIncidents    int                `json:"min_incidents,omitempty"`
	MinSpendShare   float64            `json:"min_spend_share,omitempty"`
	MinAttemptShare float64            `json:"min_attempt_share,omitempty"`
	FailureShapes   []FailureShapeRule `json:"failure_shapes,omitempty"`
}

// FailureShapeRule defines one structural failure shape and its brief templates.
type FailureShapeRule struct {
	ID                    string        `json:"id"`
	Name                  string        `json:"name"`
	Description           string        `json:"description"`
	MatchAny              []string      `json:"match_any,omitempty"`
	MatchTags             []string      `json:"match_tags,omitempty"`
	DefaultOptions        []BriefOption `json:"default_options,omitempty"`
	DefaultRecommendation string        `json:"default_recommendation,omitempty"`
	WhatWouldChange       string        `json:"what_would_change,omitempty"`
	DecisionQuestion      string        `json:"decision_question,omitempty"`
}

// DeepDiveAuditConfig configures default audit targets and checks for the
// deep-dive-audit loop.
type DeepDiveAuditConfig struct {
	Packages      []string           `json:"packages,omitempty"`
	ReferenceDocs []string           `json:"reference_docs,omitempty"`
	SMSpecs       []SMSpecTarget     `json:"sm_specs,omitempty"`
	SwitchAudit   *SwitchAuditConfig `json:"switch_audit,omitempty"`
	CodeAnchors   []CodeAnchorCheck  `json:"code_anchors,omitempty"`
	MaxDocAgeDays int                `json:"max_doc_age_days,omitempty"`
	StatemapBin   string             `json:"statemap_bin,omitempty"`
}

// SwitchAuditConfig configures scanning core drain packages for remaining
// hand-rolled Go routing switch statements awaiting statemap migration.
type SwitchAuditConfig struct {
	Packages []string `json:"packages,omitempty"`
}

// SMSpecTarget declares one .sm transition specification and its optional
// generated Go and exported Markdown drift targets.
type SMSpecTarget struct {
	Spec     string `json:"spec"`
	Package  string `json:"package,omitempty"`
	GoOut    string `json:"go_out,omitempty"`
	MdOut    string `json:"md_out,omitempty"`
	Template string `json:"template,omitempty"`
}

// CodeAnchorCheck declares a reference doc + source file + symbol invariant
// verified during a deep-dive audit.
type CodeAnchorCheck struct {
	ID      string   `json:"id"`
	Doc     string   `json:"doc"`
	File    string   `json:"file"`
	Symbols []string `json:"symbols"`
}

// SlowCheckAuditConfig configures gate verdict timing scanning and
// fast/heavy check CPU and runtime regression budgets for slow-check-audit.
type SlowCheckAuditConfig struct {
	Window                  string                       `json:"window,omitempty"`
	BaselineWindow          string                       `json:"baseline_window,omitempty"`
	MinSamples              int                          `json:"min_samples,omitempty"`
	ChecksDir               string                       `json:"checks_dir,omitempty"`
	FastDefaultBudgetMS     int64                        `json:"fast_default_budget_ms,omitempty"`
	HeavyDefaultBudgetMS    int64                        `json:"heavy_default_budget_ms,omitempty"`
	FastDefaultCPUBudgetMS  int64                        `json:"fast_default_cpu_budget_ms,omitempty"`
	HeavyDefaultCPUBudgetMS int64                        `json:"heavy_default_cpu_budget_ms,omitempty"`
	MaxBaselineDeltaRatio   float64                      `json:"max_baseline_delta_ratio,omitempty"`
	CheckBudgets            map[string]CheckBudgetConfig `json:"check_budgets,omitempty"`
}

// CheckBudgetConfig declares tier and runtime/CPU budget overrides for one gate check.
type CheckBudgetConfig struct {
	Tier        string `json:"tier,omitempty"`
	BudgetMS    int64  `json:"budget_ms,omitempty"`
	CPUBudgetMS int64  `json:"cpu_budget_ms,omitempty"`
}

// DocDriftAuditConfig configures Markdown link/anchor, commit-SHA citation,
// and scratch-path hygiene checks for doc-drift-audit.
type DocDriftAuditConfig struct {
	Targets      []string `json:"targets,omitempty"`
	GateChecks   []string `json:"gate_checks,omitempty"`
	CitationBase string   `json:"citation_base,omitempty"`
	CitationHead string   `json:"citation_head,omitempty"`
	RepoGatePath string   `json:"repo_gate_path,omitempty"`
	VantageBin   string   `json:"vantage_bin,omitempty"`
}

// MatchesCharter reports whether the loop attaches to the given active charter.
func (c Config) MatchesCharter(charter string) bool {
	for _, ch := range c.Charters {
		if ch == "*" || (charter != "" && ch == charter) {
			return true
		}
	}
	return false
}

// LoadConfig reads, strictly decodes, and validates one loop JSON file.
// The filename stem must match the config's id field.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("loops: reading %s: %w", path, err)
	}
	cfg, err := LoadConfigBytes(raw)
	if err != nil {
		return Config{}, fmt.Errorf("loops: %s: %w", path, err)
	}
	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem != cfg.ID {
		return Config{}, fmt.Errorf("loops: %s: filename stem %q does not match id %q", path, stem, cfg.ID)
	}
	return cfg, nil
}

// LoadConfigBytes strictly decodes and validates a loop configuration from JSON bytes.
// Unknown fields and trailing tokens are rejected.
func LoadConfigBytes(raw []byte) (Config, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("decoding loop config: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("decoding loop config: unexpected trailing data")
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadDir loads all *.json loop configs from dir, sorted by id.
func LoadDir(dir string) ([]Config, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("loops: reading directory %s: %w", dir, err)
	}
	var configs []Config
	seen := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		cfg, err := LoadConfig(path)
		if err != nil {
			return nil, err
		}
		if prev, dup := seen[cfg.ID]; dup {
			return nil, fmt.Errorf("loops: duplicate loop id %q in %s and %s", cfg.ID, prev, path)
		}
		seen[cfg.ID] = path
		configs = append(configs, cfg)
	}
	sort.Slice(configs, func(i, j int) bool { return configs[i].ID < configs[j].ID })
	return configs, nil
}

// LoadForCharter returns all loop configs in dir that attach to charter.
func LoadForCharter(dir, charter string) ([]Config, error) {
	all, err := LoadDir(dir)
	if err != nil {
		return nil, err
	}
	var matched []Config
	for _, cfg := range all {
		if cfg.MatchesCharter(charter) {
			matched = append(matched, cfg)
		}
	}
	return matched, nil
}

// Validate checks all required fields and invariants on a loop Config.
func (c Config) Validate() error {
	if c.Version != SchemaVersion {
		return fmt.Errorf("version must be %d, got %d", SchemaVersion, c.Version)
	}
	if !slugPattern.MatchString(c.ID) {
		return fmt.Errorf("id %q must be a lowercase slug matching %s", c.ID, slugPattern.String())
	}
	if c.Kind != KindMetaLoop {
		return fmt.Errorf("kind must be %q, got %q", KindMetaLoop, c.Kind)
	}
	if len(c.Charters) == 0 {
		return errors.New("charters must be non-empty")
	}
	for i, ch := range c.Charters {
		if strings.TrimSpace(ch) == "" {
			return fmt.Errorf("charters[%d] must be non-empty", i)
		}
	}
	if !validTriggerTypes[c.Trigger.Type] {
		return fmt.Errorf("trigger.type %q must be one of schedule, watch-wake, threshold, manual", c.Trigger.Type)
	}
	if c.Trigger.Interval != "" {
		if _, err := time.ParseDuration(c.Trigger.Interval); err != nil {
			return fmt.Errorf("trigger.interval %q: %w", c.Trigger.Interval, err)
		}
	}
	if c.Trigger.EveryLandings < 0 {
		return fmt.Errorf("trigger.every_landings must be >= 0, got %d", c.Trigger.EveryLandings)
	}
	if err := c.validateDuty(); err != nil {
		return err
	}
	if strings.TrimSpace(c.Prose.PlaybookFile) == "" && strings.TrimSpace(c.Prose.Instructions) == "" {
		return errors.New("prose must specify playbook_file or instructions")
	}
	if c.Mechanical.Preconditions == nil {
		return errors.New("mechanical.preconditions is required")
	}
	preIDs := map[string]bool{}
	for i, pre := range c.Mechanical.Preconditions {
		if strings.TrimSpace(pre.ID) == "" || strings.TrimSpace(pre.Check) == "" {
			return fmt.Errorf("mechanical.preconditions[%d] requires id and check", i)
		}
		if preIDs[pre.ID] {
			return fmt.Errorf("mechanical.preconditions duplicate id %q", pre.ID)
		}
		preIDs[pre.ID] = true
	}
	if c.Mechanical.EvidenceRequired == nil {
		return errors.New("mechanical.evidence_required is required")
	}
	evKinds := map[string]bool{}
	for i, ev := range c.Mechanical.EvidenceRequired {
		if strings.TrimSpace(ev.Kind) == "" {
			return fmt.Errorf("mechanical.evidence_required[%d] requires kind", i)
		}
		if len(ev.Fields) == 0 {
			return fmt.Errorf("mechanical.evidence_required[%d] (%s) requires at least one field", i, ev.Kind)
		}
		if evKinds[ev.Kind] {
			return fmt.Errorf("mechanical.evidence_required duplicate kind %q", ev.Kind)
		}
		for j, f := range ev.Fields {
			if strings.TrimSpace(f) == "" {
				return fmt.Errorf("mechanical.evidence_required[%d].fields[%d] must be non-empty", i, j)
			}
		}
		evKinds[ev.Kind] = true
	}
	if c.Mechanical.Postconditions == nil {
		return errors.New("mechanical.postconditions is required")
	}
	postIDs := map[string]bool{}
	for i, post := range c.Mechanical.Postconditions {
		if strings.TrimSpace(post.ID) == "" || strings.TrimSpace(post.Predicate) == "" {
			return fmt.Errorf("mechanical.postconditions[%d] requires id and predicate", i)
		}
		if postIDs[post.ID] {
			return fmt.Errorf("mechanical.postconditions duplicate id %q", post.ID)
		}
		postIDs[post.ID] = true
	}
	if !validViolationPolicies[c.Mechanical.OnViolation] {
		return fmt.Errorf("mechanical.on_violation %q must be refuse-close or escalate", c.Mechanical.OnViolation)
	}
	if c.BugClassAudit != nil {
		if err := c.BugClassAudit.Validate(); err != nil {
			return fmt.Errorf("bug_class_audit: %w", err)
		}
	}
	if c.DeepDiveAudit != nil {
		if err := c.DeepDiveAudit.Validate(); err != nil {
			return fmt.Errorf("deep_dive_audit: %w", err)
		}
	}
	if c.ID == "statemap-drift-audit" {
		if c.DeepDiveAudit == nil || len(c.DeepDiveAudit.SMSpecs) == 0 {
			return errors.New("statemap-drift-audit requires deep_dive_audit.sm_specs to be non-empty")
		}
		if c.DeepDiveAudit.SwitchAudit == nil || len(c.DeepDiveAudit.SwitchAudit.Packages) == 0 {
			return errors.New("statemap-drift-audit requires deep_dive_audit.switch_audit.packages to be non-empty")
		}
	}
	if c.SlowCheckAudit != nil {
		if err := c.SlowCheckAudit.Validate(); err != nil {
			return fmt.Errorf("slow_check_audit: %w", err)
		}
	}
	if c.DocDriftAudit != nil {
		if err := c.DocDriftAudit.Validate(); err != nil {
			return fmt.Errorf("doc_drift_audit: %w", err)
		}
	}
	if c.RunEfficiency != nil {
		if err := c.RunEfficiency.Validate(); err != nil {
			return fmt.Errorf("run_efficiency_audit: %w", err)
		}
	}
	if c.ID == CodeAuditLoopID && c.CodeAudit == nil {
		return fmt.Errorf("%s requires a code_audit block", CodeAuditLoopID)
	}
	if c.CodeAudit != nil {
		if err := c.CodeAudit.Validate(); err != nil {
			return fmt.Errorf("code_audit: %w", err)
		}
		if c.Trigger.Type != "threshold" || c.Trigger.EveryLandings <= 0 {
			return fmt.Errorf("code_audit: trigger must be type threshold with a positive every_landings, got type %q and every_landings %d", c.Trigger.Type, c.Trigger.EveryLandings)
		}
	}
	return nil
}

// Run-window bounds for the run-efficiency-audit scout (design section 3.1).
const (
	RunEfficiencyMinWindow = 100
	RunEfficiencyMaxWindow = 200
)

// RunEfficiencyConfig configures the run-window and scout budgets for the
// run-efficiency-audit loop. Every field is required for that loop and must be
// positive; other loops never carry this block.
type RunEfficiencyConfig struct {
	RunWindow   int                   `json:"run_window"`
	Scout       RunEfficiencyScoutCfg `json:"scout"`
	SelfFileCap int                   `json:"self_file_cap"`
}

// RunEfficiencyScoutCfg bounds one read-only scout cycle.
type RunEfficiencyScoutCfg struct {
	MaxTurns       int     `json:"max_turns"`
	MaxSpendUSD    float64 `json:"max_spend_usd"`
	SoftWallBudget string  `json:"soft_wall_budget"`
}

// Validate checks the run window, scout ceilings, and self-filing cap.
func (r RunEfficiencyConfig) Validate() error {
	if r.RunWindow < RunEfficiencyMinWindow || r.RunWindow > RunEfficiencyMaxWindow {
		return fmt.Errorf("run_window %d must be within %d..%d", r.RunWindow, RunEfficiencyMinWindow, RunEfficiencyMaxWindow)
	}
	if r.Scout.MaxTurns <= 0 {
		return fmt.Errorf("scout.max_turns must be positive, got %d", r.Scout.MaxTurns)
	}
	if !(r.Scout.MaxSpendUSD > 0) {
		return fmt.Errorf("scout.max_spend_usd must be positive, got %v", r.Scout.MaxSpendUSD)
	}
	d, err := time.ParseDuration(r.Scout.SoftWallBudget)
	if err != nil {
		return fmt.Errorf("scout.soft_wall_budget %q: %w", r.Scout.SoftWallBudget, err)
	}
	if d <= 0 {
		return fmt.Errorf("scout.soft_wall_budget must be positive, got %s", r.Scout.SoftWallBudget)
	}
	if r.SelfFileCap <= 0 {
		return fmt.Errorf("self_file_cap must be positive, got %d", r.SelfFileCap)
	}
	return nil
}

func (c Config) validateDuty() error {
	declared := c.Responsibility != "" || c.Responder != "" || c.Cadence != "" || c.Grace != "" || len(c.PressureSteps) > 0 || c.Completion != ""
	if !declared {
		return nil
	}
	if strings.TrimSpace(c.Responsibility) == "" {
		return errors.New("duty responsibility is required")
	}
	if strings.TrimSpace(c.Completion) == "" {
		return errors.New("duty completion is required")
	}
	cadence, err := time.ParseDuration(c.Cadence)
	if err != nil || cadence <= 0 {
		return fmt.Errorf("duty cadence %q must be a positive duration", c.Cadence)
	}
	grace, err := time.ParseDuration(c.Grace)
	if err != nil || grace < 0 {
		return fmt.Errorf("duty grace %q must be a non-negative duration", c.Grace)
	}
	last := time.Duration(-1)
	validLevels := map[string]bool{"observe": true, "nudge": true, "urgent": true, "escalate": true}
	for i, step := range c.PressureSteps {
		after, err := time.ParseDuration(step.After)
		if err != nil || after < 0 {
			return fmt.Errorf("duty pressure_steps[%d].after %q must be a non-negative duration", i, step.After)
		}
		if after <= last {
			return fmt.Errorf("duty pressure_steps[%d].after must increase", i)
		}
		if !validLevels[step.Level] {
			return fmt.Errorf("duty pressure_steps[%d].level %q is invalid", i, step.Level)
		}
		last = after
	}
	return nil
}

// Validate checks BugClassAuditConfig fields.
func (b BugClassAuditConfig) Validate() error {
	if b.Window != "" {
		d, err := time.ParseDuration(b.Window)
		if err != nil {
			return fmt.Errorf("window %q: %w", b.Window, err)
		}
		if d <= 0 {
			return fmt.Errorf("window must be positive, got %s", b.Window)
		}
	}
	if b.MinIncidents < 0 {
		return fmt.Errorf("min_incidents must be >= 0, got %d", b.MinIncidents)
	}
	if b.MinSpendShare < 0 || b.MinSpendShare > 1 {
		return fmt.Errorf("min_spend_share must be in [0, 1], got %v", b.MinSpendShare)
	}
	if b.MinAttemptShare < 0 || b.MinAttemptShare > 1 {
		return fmt.Errorf("min_attempt_share must be in [0, 1], got %v", b.MinAttemptShare)
	}
	seen := map[string]bool{}
	for i, s := range b.FailureShapes {
		if !slugPattern.MatchString(s.ID) {
			return fmt.Errorf("failure_shapes[%d].id %q must be a lowercase slug", i, s.ID)
		}
		if seen[s.ID] {
			return fmt.Errorf("failure_shapes duplicate id %q", s.ID)
		}
		seen[s.ID] = true
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("failure_shapes[%d] (%s) requires name", i, s.ID)
		}
		if len(s.MatchAny) == 0 && len(s.MatchTags) == 0 {
			return fmt.Errorf("failure_shapes[%d] (%s) requires match_any or match_tags", i, s.ID)
		}
	}
	return nil
}

// Validate checks DeepDiveAuditConfig fields.
func (d DeepDiveAuditConfig) Validate() error {
	if d.MaxDocAgeDays < 0 {
		return fmt.Errorf("max_doc_age_days must be >= 0, got %d", d.MaxDocAgeDays)
	}
	for i, pkg := range d.Packages {
		if strings.TrimSpace(pkg) == "" {
			return fmt.Errorf("packages[%d] must be non-empty", i)
		}
	}
	for i, doc := range d.ReferenceDocs {
		if strings.TrimSpace(doc) == "" {
			return fmt.Errorf("reference_docs[%d] must be non-empty", i)
		}
	}
	seenSpecs := map[string]bool{}
	for i, sm := range d.SMSpecs {
		specPath := filepath.ToSlash(strings.TrimSpace(sm.Spec))
		if specPath == "" {
			return fmt.Errorf("sm_specs[%d].spec must be non-empty", i)
		}
		if seenSpecs[specPath] {
			return fmt.Errorf("sm_specs duplicate spec %q", specPath)
		}
		seenSpecs[specPath] = true
	}
	seenAnchors := map[string]bool{}
	for i, a := range d.CodeAnchors {
		if strings.TrimSpace(a.ID) == "" {
			return fmt.Errorf("code_anchors[%d].id must be non-empty", i)
		}
		if seenAnchors[a.ID] {
			return fmt.Errorf("code_anchors duplicate id %q", a.ID)
		}
		seenAnchors[a.ID] = true
		if strings.TrimSpace(a.Doc) == "" || strings.TrimSpace(a.File) == "" {
			return fmt.Errorf("code_anchors[%d] (%s) requires doc and file", i, a.ID)
		}
		if len(a.Symbols) == 0 {
			return fmt.Errorf("code_anchors[%d] (%s) requires at least one symbol", i, a.ID)
		}
		for j, sym := range a.Symbols {
			if strings.TrimSpace(sym) == "" {
				return fmt.Errorf("code_anchors[%d].symbols[%d] must be non-empty", i, j)
			}
		}
	}
	if d.SwitchAudit != nil {
		if err := d.SwitchAudit.Validate(); err != nil {
			return fmt.Errorf("switch_audit: %w", err)
		}
	}
	return nil
}

// Validate checks SwitchAuditConfig fields.
func (s SwitchAuditConfig) Validate() error {
	if len(s.Packages) == 0 {
		return errors.New("packages must be non-empty")
	}
	seen := map[string]bool{}
	for i, pkg := range s.Packages {
		norm := filepath.ToSlash(strings.TrimSpace(pkg))
		if norm == "" {
			return fmt.Errorf("packages[%d] must be non-empty", i)
		}
		if seen[norm] {
			return fmt.Errorf("duplicate package %q", norm)
		}
		seen[norm] = true
	}
	return nil
}

// Validate checks SlowCheckAuditConfig fields.
func (s SlowCheckAuditConfig) Validate() error {
	if s.Window != "" {
		d, err := time.ParseDuration(s.Window)
		if err != nil {
			return fmt.Errorf("window %q: %w", s.Window, err)
		}
		if d <= 0 {
			return fmt.Errorf("window must be positive, got %s", s.Window)
		}
	}
	if s.BaselineWindow != "" {
		d, err := time.ParseDuration(s.BaselineWindow)
		if err != nil {
			return fmt.Errorf("baseline_window %q: %w", s.BaselineWindow, err)
		}
		if d <= 0 {
			return fmt.Errorf("baseline_window must be positive, got %s", s.BaselineWindow)
		}
	}
	if s.MinSamples < 0 {
		return fmt.Errorf("min_samples must be >= 0, got %d", s.MinSamples)
	}
	if s.FastDefaultBudgetMS < 0 {
		return fmt.Errorf("fast_default_budget_ms must be >= 0, got %d", s.FastDefaultBudgetMS)
	}
	if s.HeavyDefaultBudgetMS < 0 {
		return fmt.Errorf("heavy_default_budget_ms must be >= 0, got %d", s.HeavyDefaultBudgetMS)
	}
	if s.FastDefaultCPUBudgetMS < 0 {
		return fmt.Errorf("fast_default_cpu_budget_ms must be >= 0, got %d", s.FastDefaultCPUBudgetMS)
	}
	if s.HeavyDefaultCPUBudgetMS < 0 {
		return fmt.Errorf("heavy_default_cpu_budget_ms must be >= 0, got %d", s.HeavyDefaultCPUBudgetMS)
	}
	if s.MaxBaselineDeltaRatio < 0 {
		return fmt.Errorf("max_baseline_delta_ratio must be >= 0, got %v", s.MaxBaselineDeltaRatio)
	}
	for checkID, cb := range s.CheckBudgets {
		if strings.TrimSpace(checkID) == "" {
			return errors.New("check_budgets key must be non-empty")
		}
		if cb.Tier != "" && cb.Tier != "fast" && cb.Tier != "heavy" {
			return fmt.Errorf("check_budgets[%q].tier %q must be fast or heavy", checkID, cb.Tier)
		}
		if cb.BudgetMS < 0 {
			return fmt.Errorf("check_budgets[%q].budget_ms must be >= 0, got %d", checkID, cb.BudgetMS)
		}
		if cb.CPUBudgetMS < 0 {
			return fmt.Errorf("check_budgets[%q].cpu_budget_ms must be >= 0, got %d", checkID, cb.CPUBudgetMS)
		}
	}
	return nil
}

// Validate checks DocDriftAuditConfig fields.
func (d DocDriftAuditConfig) Validate() error {
	for i, target := range d.Targets {
		if strings.TrimSpace(target) == "" {
			return fmt.Errorf("targets[%d] must be non-empty", i)
		}
	}
	validGateChecks := map[string]bool{
		"scratch":          true,
		"design-citations": true,
		"citations":        true,
	}
	for i, chk := range d.GateChecks {
		c := strings.TrimSpace(chk)
		if !validGateChecks[c] {
			return fmt.Errorf("gate_checks[%d] %q must be scratch, design-citations, or citations", i, chk)
		}
	}
	return nil
}

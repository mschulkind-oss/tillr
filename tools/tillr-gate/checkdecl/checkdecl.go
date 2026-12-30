// Package checkdecl parses and validates one gate check declaration: the JSON file
// beside a check's program. tillr-gate loads declarations with it, and tillr doctor
// applies the same rules, so a declaration that doctor accepts is one the gate accepts.
package checkdecl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// OfferCheckItemCapMS is the per-check budget_ms ceiling for any check declaration
// with "offer": true, ensuring offer checks remain seconds-long.
const OfferCheckItemCapMS = 10000

var liveEnvironmentPattern = regexp.MustCompile("^[a-z0-9][a-z0-9_-]*$")

// File is one JSON declaration beside its program and tests. Execution policy
// fields are required; the input and scheduling defaults are those in the gate
// reference (docs/reference/gate.md#a-check-is-one-declaration-file).
// Pointers distinguish an omitted field from an explicitly invalid zero or null.
type File struct {
	ID                  string   `json:"id"`
	Label               string   `json:"label"`
	Command             []string `json:"command"`
	Scope               string   `json:"scope"`
	Tier                string   `json:"tier"`
	Offer               *bool    `json:"offer"`
	Environment         string   `json:"environment"`
	UnavailableExitCode *int     `json:"unavailable_exit_code"`
	BudgetMS            *int     `json:"budget_ms"`
	CPUBudgetMS         *int     `json:"cpu_budget_ms"`
	TimeoutMS           *int     `json:"timeout_ms"`
	Reads               []string `json:"reads"`
	LaneGateSelects     []string `json:"lane_gate_selects"`
	Tools               []string `json:"tools"`
	Needs               []string `json:"needs"`
	OutsideInputs       []string `json:"outside_inputs"`
	Remember            *bool    `json:"remember"`
	Writes              []string `json:"writes"`
	Exclusive           bool     `json:"exclusive"`
}

// Parse decodes raw as exactly one JSON object with no unknown fields and validates
// it. Errors name the defect without the file, so a caller adds its own path.
func Parse(raw []byte) (File, error) {
	var file File
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return File{}, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return File{}, fmt.Errorf("expected exactly one JSON object")
	}
	if err := file.Validate(); err != nil {
		return File{}, err
	}
	return file, nil
}

// ValidateDirectory reads and validates every direct *.json check declaration in dir,
// rejecting non-regular files, invalid declarations, empty command entries, duplicate ids,
// and directories with no *.json declarations.
func ValidateDirectory(dir string) ([]File, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dir, err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("%s contains no *.json check declarations", dir)
	}
	decls := make([]File, 0, len(names))
	seenIDs := make(map[string]string, len(names))
	for _, name := range names {
		file := filepath.Join(dir, name)
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("check declaration %s: expected a regular file", file)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("reading check declaration %s: %w", file, err)
		}
		decl, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("check declaration %s: %w", file, err)
		}
		for _, arg := range decl.Command {
			if strings.TrimSpace(arg) == "" {
				return nil, fmt.Errorf("check declaration %s: command entries must not be empty", file)
			}
		}
		if prev, dup := seenIDs[decl.ID]; dup {
			return nil, fmt.Errorf("check declaration %s: id %q is already declared in %s", file, decl.ID, prev)
		}
		seenIDs[decl.ID] = file
		decls = append(decls, decl)
	}
	return decls, nil
}

// Validate applies the declaration rules for id, label, command, scope, tier,
// budgets, timeouts, environments, and read rules.
func (file File) Validate() error {
	for _, field := range []struct{ name, value string }{{"id", file.ID}, {"label", file.Label}} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%s is required", field.name)
		}
	}
	if len(file.Command) == 0 || strings.TrimSpace(file.Command[0]) == "" {
		return fmt.Errorf("command must name a program")
	}
	if file.Scope != "change" && file.Scope != "tree" {
		return fmt.Errorf("scope must be change or tree")
	}
	if file.Tier != "fast" && file.Tier != "heavy" && file.Tier != "live" {
		return fmt.Errorf("tier must be fast, heavy, or live")
	}
	if file.Tier == "fast" && file.TimeoutMS != nil {
		return fmt.Errorf("timeout_ms is not allowed for tier fast; use budget_ms as the target")
	}
	if file.Tier == "fast" && file.BudgetMS == nil && file.CPUBudgetMS == nil {
		return fmt.Errorf("budget_ms is required for tier fast")
	}
	if file.Tier == "heavy" && file.TimeoutMS == nil {
		return fmt.Errorf("timeout_ms is required for tier heavy")
	}
	if file.Tier == "live" {
		if file.Scope != "tree" {
			return fmt.Errorf("scope must be tree for tier live")
		}
		if file.TimeoutMS == nil {
			return fmt.Errorf("timeout_ms is required for tier live")
		}
		if !liveEnvironmentPattern.MatchString(file.Environment) {
			return fmt.Errorf("environment is required for tier live and must match ^[a-z0-9][a-z0-9_-]*$")
		}
	} else {
		if file.Environment != "" {
			return fmt.Errorf("environment is only allowed for tier live")
		}
		if file.UnavailableExitCode != nil {
			return fmt.Errorf("unavailable_exit_code is only allowed for tier live")
		}
	}
	if file.UnavailableExitCode != nil && (*file.UnavailableExitCode <= 0 || *file.UnavailableExitCode > 255) {
		return fmt.Errorf("unavailable_exit_code must be between 1 and 255")
	}
	if file.BudgetMS != nil && *file.BudgetMS <= 0 {
		return fmt.Errorf("budget_ms must be positive")
	}
	if file.CPUBudgetMS != nil && *file.CPUBudgetMS <= 0 {
		return fmt.Errorf("cpu_budget_ms must be positive")
	}
	if file.Offer != nil && *file.Offer {
		effectiveBudget := file.CPUBudgetMS
		if effectiveBudget == nil {
			effectiveBudget = file.BudgetMS
		}
		if effectiveBudget == nil {
			return fmt.Errorf("budget_ms is required when offer is true")
		}
		if *effectiveBudget > OfferCheckItemCapMS {
			return fmt.Errorf("budget_ms must be at most %d when offer is true", OfferCheckItemCapMS)
		}
	}
	if file.TimeoutMS != nil && *file.TimeoutMS <= 0 {
		return fmt.Errorf("timeout_ms must be positive")
	}
	for _, field := range []struct {
		name   string
		values []string
	}{{"reads", file.Reads}, {"lane_gate_selects", file.LaneGateSelects}, {"tools", file.Tools}, {"needs", file.Needs}, {"outside_inputs", file.OutsideInputs}, {"writes", file.Writes}} {
		for _, value := range field.values {
			if strings.TrimSpace(value) == "" {
				return fmt.Errorf("%s contains an empty value", field.name)
			}
		}
	}
	for _, ruleField := range []struct {
		name   string
		values []string
	}{{"reads", file.Reads}, {"lane_gate_selects", file.LaneGateSelects}} {
		if len(ruleField.values) == 0 {
			continue
		}
		included := 0
		for _, value := range ruleField.values {
			if err := ValidateReadRule(value); err != nil {
				return fmt.Errorf("%s %v", ruleField.name, err)
			}
			if !strings.HasPrefix(value, "!") {
				included++
			}
		}
		if included == 0 {
			return fmt.Errorf("%s exclusions require at least one included path", ruleField.name)
		}
	}
	return nil
}

// ParseReadRule splits a read rule into its glob pattern, whether it excludes, and
// whether it names a directory (a trailing slash).
func ParseReadRule(raw string) (pattern string, exclude, isDir bool) {
	if strings.HasPrefix(raw, "!") {
		exclude = true
		raw = raw[1:]
	}
	slashed := filepath.ToSlash(raw)
	isDir = strings.HasSuffix(slashed, "/")
	pattern = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(raw)), "./")
	return pattern, exclude, isDir
}

// ValidateReadRule refuses a read rule whose pattern does not compile as a glob.
func ValidateReadRule(raw string) error {
	if strings.HasPrefix(raw, "!") && strings.TrimSpace(raw[1:]) == "" {
		return fmt.Errorf("exclusion has an empty pattern")
	}
	pattern, _, _ := ParseReadRule(raw)
	if strings.ContainsAny(pattern, "*?[") {
		for _, seg := range strings.Split(pattern, "/") {
			if seg == "**" {
				continue
			}
			if _, err := path.Match(seg, ""); err != nil {
				return fmt.Errorf("pattern %q: %w", raw, err)
			}
		}
	}
	return nil
}

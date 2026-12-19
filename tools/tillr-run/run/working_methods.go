package run

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxWorkingMethodsPerRun is the most working_methods entries one ending call may carry (D-WM3).
const MaxWorkingMethodsPerRun = 3

// Per-entry bounds for working_methods, in UTF-8 bytes unless noted (D-WM3).
const (
	MaxMethodKeyBytes        = 64
	MaxMethodSummaryBytes    = 120
	MaxMethodCommands        = 8
	MaxMethodCommandBytes    = 80
	MaxMethodPaths           = 16
	MaxMethodSymptomBytes    = 160
	MaxMethodRecipeBytes     = 600
	MaxMethodRecipeLines     = 8
	MaxMethodRetireWhenBytes = 200
)

var (
	methodKeyShape  = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*$`)
	forbiddenItemID = regexp.MustCompile(`\bitem-[a-z0-9-]+\b`)
	forbiddenRunID  = regexp.MustCompile(`\brun-[a-z0-9-]+-a[0-9]+\b`)

	allowedWorkingMethodKeys = map[string]bool{
		"method_key":  true,
		"summary":     true,
		"commands":    true,
		"paths":       true,
		"symptom":     true,
		"recipe":      true,
		"retire_when": true,
	}
)

// WorkingMethodEntry is one working method: a compact operational recipe for a tool or
// environment need (docs/reference/tillr-working-methods.md, D-WM3).
type WorkingMethodEntry struct {
	MethodKey  string   `json:"method_key"`
	Summary    string   `json:"summary"`
	Commands   []string `json:"commands"`
	Paths      []string `json:"paths,omitempty"`
	Symptom    string   `json:"symptom,omitempty"`
	Recipe     string   `json:"recipe"`
	RetireWhen string   `json:"retire_when"`
}

func collapseMethodSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// NormalizeWorkingMethodEntry returns the entry in canonical form: whitespace collapsed
// in single-line fields, command and path lists cleaned, and recipe lines right-trimmed
// with blank edge lines removed.
func NormalizeWorkingMethodEntry(e WorkingMethodEntry) WorkingMethodEntry {
	out := WorkingMethodEntry{
		MethodKey:  strings.TrimSpace(e.MethodKey),
		Summary:    collapseMethodSpace(e.Summary),
		Symptom:    collapseMethodSpace(e.Symptom),
		RetireWhen: collapseMethodSpace(e.RetireWhen),
	}
	for _, c := range e.Commands {
		out.Commands = append(out.Commands, collapseMethodSpace(c))
	}
	for _, p := range e.Paths {
		p = strings.TrimSpace(p)
		if p != "" {
			p = strings.TrimRight(p, "/")
			if p != "" {
				p = path.Clean(p)
			}
		}
		out.Paths = append(out.Paths, p)
	}
	lines := strings.Split(strings.ReplaceAll(e.Recipe, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\r")
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	out.Recipe = strings.Join(lines, "\n")
	return out
}

// ValidateWorkingMethodEntry enforces every per-entry D-WM3 bound and hygiene rule.
func ValidateWorkingMethodEntry(e WorkingMethodEntry) error {
	for _, f := range []struct{ name, v string }{
		{"summary", e.Summary}, {"symptom", e.Symptom}, {"retire_when", e.RetireWhen},
	} {
		if strings.ContainsAny(f.v, "\r\n") {
			return fmt.Errorf("working method %s must be a single line", f.name)
		}
	}
	e = NormalizeWorkingMethodEntry(e)
	if n := len(e.MethodKey); n < 1 || n > MaxMethodKeyBytes || !methodKeyShape.MatchString(e.MethodKey) {
		return fmt.Errorf("working method method_key must be 1..%d ASCII bytes matching %s", MaxMethodKeyBytes, methodKeyShape)
	}
	if n := len(e.Summary); n < 1 || n > MaxMethodSummaryBytes {
		return fmt.Errorf("working method summary must be 1..%d bytes", MaxMethodSummaryBytes)
	}
	if n := len(e.Commands); n < 1 || n > MaxMethodCommands {
		return fmt.Errorf("working method commands must hold 1..%d entries", MaxMethodCommands)
	}
	for _, c := range e.Commands {
		if n := len(c); n < 1 || n > MaxMethodCommandBytes {
			return fmt.Errorf("working method command must be 1..%d bytes", MaxMethodCommandBytes)
		}
	}
	if len(e.Paths) > MaxMethodPaths {
		return fmt.Errorf("working method paths must hold 0..%d entries", MaxMethodPaths)
	}
	for _, p := range e.Paths {
		if p == "" || p == "." || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") || strings.Contains(p, "\\") {
			return fmt.Errorf("working method path %q must be a cleaned repo-relative prefix", p)
		}
	}
	if len(e.Symptom) > MaxMethodSymptomBytes {
		return fmt.Errorf("working method symptom must be at most %d bytes", MaxMethodSymptomBytes)
	}
	if n := len(e.Recipe); n < 1 || n > MaxMethodRecipeBytes {
		return fmt.Errorf("working method recipe must be 1..%d bytes", MaxMethodRecipeBytes)
	}
	if strings.Count(e.Recipe, "\n")+1 > MaxMethodRecipeLines {
		return fmt.Errorf("working method recipe must be at most %d lines", MaxMethodRecipeLines)
	}
	if n := len(e.RetireWhen); n < 1 || n > MaxMethodRetireWhenBytes {
		return fmt.Errorf("working method retire_when must be 1..%d bytes", MaxMethodRetireWhenBytes)
	}
	texts := []string{e.MethodKey, e.Summary, e.Symptom, e.Recipe, e.RetireWhen}
	texts = append(texts, e.Commands...)
	texts = append(texts, e.Paths...)
	for _, text := range texts {
		if !utf8.ValidString(text) {
			return fmt.Errorf("working method text must be valid UTF-8")
		}
		if forbiddenItemID.MatchString(text) {
			return fmt.Errorf("working method names an item id (%q); write it in repository terms", forbiddenItemID.FindString(text))
		}
		if forbiddenRunID.MatchString(text) {
			return fmt.Errorf("working method names a run id (%q); write it in repository terms", forbiddenRunID.FindString(text))
		}
		if strings.Contains(text, ".yolo/durable") || strings.Contains(text, "YOLO_DURABLE_DIR") {
			return fmt.Errorf("working method cites a durable scratch path; write the command, not the scratch location")
		}
	}
	return nil
}

// ValidateWorkingMethodsAny validates an untyped working_methods argument from a tool call
// against the D-WM3 schema and forbidden-token rules, returning normalized entries.
func ValidateWorkingMethodsAny(raw any) ([]WorkingMethodEntry, error) {
	if raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("working_methods must be an array")
	}
	if len(arr) > MaxWorkingMethodsPerRun {
		return nil, fmt.Errorf("working_methods may have at most %d entries, got %d", MaxWorkingMethodsPerRun, len(arr))
	}
	seen := make(map[string]bool, len(arr))
	out := make([]WorkingMethodEntry, 0, len(arr))
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("working_methods[%d] must be an object", i)
		}
		for k := range m {
			if !allowedWorkingMethodKeys[k] {
				return nil, fmt.Errorf("working_methods[%d] has unknown field %q", i, k)
			}
		}
		entry, err := decodeWorkingMethodMap(m, fmt.Sprintf("working_methods[%d]", i))
		if err != nil {
			return nil, err
		}
		if err := ValidateWorkingMethodEntry(entry); err != nil {
			return nil, fmt.Errorf("working_methods[%d]: %w", i, err)
		}
		norm := NormalizeWorkingMethodEntry(entry)
		if seen[norm.MethodKey] {
			return nil, fmt.Errorf("working_methods[%d]: working method %q is repeated in one ending call", i, norm.MethodKey)
		}
		seen[norm.MethodKey] = true
		out = append(out, norm)
	}
	return out, nil
}

func decodeWorkingMethodMap(m map[string]any, prefix string) (WorkingMethodEntry, error) {
	var e WorkingMethodEntry
	var err error
	if e.MethodKey, err = reqStringField(m, prefix, "method_key"); err != nil {
		return e, err
	}
	if e.Summary, err = reqStringField(m, prefix, "summary"); err != nil {
		return e, err
	}
	if e.Commands, err = reqStringSliceField(m, prefix, "commands", true); err != nil {
		return e, err
	}
	if e.Paths, err = reqStringSliceField(m, prefix, "paths", false); err != nil {
		return e, err
	}
	if e.Symptom, err = optStringField(m, prefix, "symptom"); err != nil {
		return e, err
	}
	if e.Recipe, err = reqStringField(m, prefix, "recipe"); err != nil {
		return e, err
	}
	if e.RetireWhen, err = reqStringField(m, prefix, "retire_when"); err != nil {
		return e, err
	}
	return e, nil
}

func reqStringField(m map[string]any, prefix, key string) (string, error) {
	v, ok := m[key]
	if !ok {
		return "", fmt.Errorf("%s.%s is required", prefix, key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s must be a string", prefix, key)
	}
	return s, nil
}

func optStringField(m map[string]any, prefix, key string) (string, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s must be a string", prefix, key)
	}
	return s, nil
}

func reqStringSliceField(m map[string]any, prefix, key string, required bool) ([]string, error) {
	v, ok := m[key]
	if !ok || v == nil {
		if required {
			return nil, fmt.Errorf("%s.%s is required", prefix, key)
		}
		return nil, nil
	}
	arr, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s must be an array of strings", prefix, key)
	}
	out := make([]string, len(arr))
	for i, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s.%s[%d] must be a string", prefix, key, i)
		}
		out[i] = s
	}
	return out, nil
}

// Package yardstick compares paired benchmark runs cleanly and emits canonical v1 results.
package yardstick

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

type experiment struct {
	Version  string    `json:"version"`
	CaseID   string    `json:"case_id"`
	PairID   string    `json:"pair_id"`
	Revision string    `json:"revision"`
	Units    string    `json:"units"`
	Settings settings  `json:"settings"`
	Expected string    `json:"expected"`
	Attempts []attempt `json:"attempts"`
}

type settings struct {
	Model   string `json:"model"`
	Backend string `json:"backend"`
	Effort  string `json:"effort"`
	Tools   string `json:"tools"`
	Policy  string `json:"policy"`
}

type attempt struct {
	PairID   string   `json:"pair_id"`
	ID       string   `json:"id"`
	Arm      string   `json:"arm"`
	Input    string   `json:"input_sha256"`
	Decision decision `json:"decision"`
	Usage    measures `json:"usage"`
}

// An explicit null records a fault. A missing decision is malformed.
type decision struct {
	present bool
	value   *string
}

func (d *decision) UnmarshalJSON(data []byte) error {
	d.present = true
	return json.Unmarshal(data, &d.value)
}

type measures map[string]*int64

var metrics = [...]string{"tokens", "searches", "cost_micros"}
var fingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

type score struct {
	SelectedID *string  `json:"selected_id"`
	Correct    *bool    `json:"correct"`
	Selected   measures `json:"selected"`
	Total      measures `json:"total"`
	input      string
}

type result struct {
	PairID    string   `json:"pair_id"`
	Version   string   `json:"version"`
	CaseID    string   `json:"case_id"`
	Revision  string   `json:"revision"`
	Units     string   `json:"units"`
	Status    string   `json:"status"`
	Baseline  *score   `json:"baseline"`
	Treatment *score   `json:"treatment"`
	SameInput *bool    `json:"same_input"`
	Change    measures `json:"change"`
}

func (a *attempt) validate() error {
	if a.PairID == "" || a.ID == "" || (a.Arm != "baseline" && a.Arm != "treatment") || !fingerprint.MatchString(a.Input) || a.Usage == nil {
		return fmt.Errorf("invalid pair_id, id, arm, input_sha256 or usage")
	}
	if !a.Decision.present || (a.Decision.value != nil && *a.Decision.value == "") {
		return fmt.Errorf("decision must be a nonempty string or null")
	}
	for k, v := range a.Usage {
		if (k != "tokens" && k != "searches" && k != "cost_micros") || v == nil || *v < 0 || *v > 2147483647 {
			return fmt.Errorf("invalid usage.%s", k)
		}
	}
	return nil
}

// Charge every distinct run, but select only the runner-authorized pair.
func (s *score) add(a attempt, pairID, expected string) {
	for _, k := range metrics {
		if v := a.Usage[k]; v == nil {
			s.Total[k] = nil
		} else if total := s.Total[k]; total != nil {
			*total += *v
		}
	}
	if a.PairID != pairID {
		return
	}
	s.SelectedID = &a.ID
	s.input = a.Input
	if d := a.Decision.value; d != nil {
		correct := *d == expected
		s.Correct = &correct
	}
	s.Selected = measures{}
	for _, k := range metrics {
		s.Selected[k] = a.Usage[k]
	}
}

func (r *result) finish() {
	b, t := r.Baseline, r.Treatment
	if b == nil || t == nil || b.SelectedID == nil || t.SelectedID == nil {
		r.Status = "incomplete"
		return
	}
	same := b.input == t.input
	r.SameInput = &same
	if b.Correct == nil || t.Correct == nil {
		r.Status = "fault"
		return
	}
	if same {
		r.Status = "inconclusive"
		return
	}
	r.Status = "compared"
	var correct int64
	if *t.Correct {
		correct++
	}
	if *b.Correct {
		correct--
	}
	delta := measures{"correct": &correct}
	for _, k := range metrics {
		delta[k] = nil
		if x, y := b.Total[k], t.Total[k]; x != nil && y != nil {
			d := *y - *x
			delta[k] = &d
		}
	}
	r.Change = delta
}

// Compare checks one v1 case and returns its JSON report. Invalid records and
// conflicting replays fail; incomplete evidence and runner faults are reportable.
func Compare(data []byte) ([]byte, error) {
	if err := validateStrictCaseJSON(data); err != nil {
		return nil, err
	}
	var c experiment
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, err
	}
	s := c.Settings
	if s.Model == "" || s.Backend == "" || s.Effort == "" || s.Tools == "" || s.Policy == "" {
		return nil, fmt.Errorf("settings require model, backend, effort, tools and policy")
	}
	if c.Version != "1" || c.PairID == "" || c.CaseID == "" || c.Revision == "" || c.Expected == "" ||
		(c.Units != "synthetic" && c.Units != "measured") || c.Attempts == nil {
		return nil, fmt.Errorf("invalid v1 case or missing required fields; see case.schema.json")
	}
	type slot struct{ pairID, arm string }
	claimed := map[slot]string{}
	seen := map[string]attempt{}
	arms := map[string]*score{}
	for i, a := range c.Attempts {
		if err := a.validate(); err != nil {
			return nil, fmt.Errorf("attempts[%d]: %w", i, err)
		}
		if old, ok := seen[a.ID]; ok {
			if !reflect.DeepEqual(old, a) {
				return nil, fmt.Errorf("conflicting attempt %q", a.ID)
			}
			continue
		}
		key := slot{a.PairID, a.Arm}
		if id, ok := claimed[key]; ok {
			return nil, fmt.Errorf("attempts %q and %q both claim pair %q arm %q", id, a.ID, a.PairID, a.Arm)
		}
		claimed[key] = a.ID
		seen[a.ID] = a
		if arms[a.Arm] == nil {
			total := measures{}
			for _, k := range metrics {
				total[k] = new(int64)
			}
			arms[a.Arm] = &score{Total: total}
		}
		arms[a.Arm].add(a, c.PairID, c.Expected)
	}
	r := result{PairID: c.PairID, Version: c.Version, CaseID: c.CaseID, Revision: c.Revision, Units: c.Units, Baseline: arms["baseline"], Treatment: arms["treatment"]}
	r.finish()
	out, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// validateStrictCaseJSON enforces exact-case keys, no duplicate keys, no trailing tokens,
// and non-null int32 values on usage fields (matching json/v2 strictness).
func validateStrictCaseJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := validateObject(dec, ""); err != nil {
		return err
	}
	if tok, err := dec.Token(); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected trailing token %v", tok)
	}
	return nil
}

var allowedKeysByPath = map[string]map[string]bool{
	"": {
		"version": true, "case_id": true, "pair_id": true, "revision": true,
		"units": true, "settings": true, "expected": true, "attempts": true,
	},
	"settings": {
		"model": true, "backend": true, "effort": true, "tools": true, "policy": true,
	},
	"attempts[]": {
		"id": true, "pair_id": true, "arm": true, "input_sha256": true,
		"decision": true, "usage": true,
	},
	"attempts[].usage": {
		"tokens": true, "searches": true, "cost_micros": true,
	},
}

func validateObject(dec *json.Decoder, path string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return fmt.Errorf("%s: expected JSON object", path)
	}
	allowed := allowedKeysByPath[path]
	seen := map[string]bool{}
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := kTok.(string)
		if !ok {
			return fmt.Errorf("%s: expected string key", path)
		}
		if seen[key] {
			return fmt.Errorf("%s: duplicate key %q", path, key)
		}
		seen[key] = true
		if allowed != nil && !allowed[key] {
			return fmt.Errorf("%s: unknown key %q", path, key)
		}
		childPath := key
		if path != "" {
			childPath = path + "." + key
		}
		if err := validateValue(dec, childPath); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if endTok != json.Delim('}') {
		return fmt.Errorf("%s: expected '}'", path)
	}
	return nil
}

func validateArray(dec *json.Decoder, path string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return fmt.Errorf("%s: expected JSON array", path)
	}
	elemPath := path + "[]"
	for dec.More() {
		if err := validateValue(dec, elemPath); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if endTok != json.Delim(']') {
		return fmt.Errorf("%s: expected ']'", path)
	}
	return nil
}

func validateValue(dec *json.Decoder, path string) error {
	switch path {
	case "settings", "attempts[].usage":
		return validateObject(dec, path)
	case "attempts":
		return validateArray(dec, path)
	case "attempts[]":
		return validateObject(dec, path)
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); ok {
		switch delim {
		case '{':
			if err := skipComposite(dec, '}'); err != nil {
				return err
			}
			return fmt.Errorf("%s: unexpected object", path)
		case '[':
			if err := skipComposite(dec, ']'); err != nil {
				return err
			}
			return fmt.Errorf("%s: unexpected array", path)
		}
	}
	if strings.HasPrefix(path, "attempts[].usage.") {
		num, ok := tok.(json.Number)
		if !ok {
			return fmt.Errorf("%s: expected integer, got %T", path, tok)
		}
		if _, err := strconv.ParseInt(num.String(), 10, 32); err != nil {
			return fmt.Errorf("%s: invalid int32 %q: %w", path, num.String(), err)
		}
	}
	return nil
}

func skipComposite(dec *json.Decoder, end json.Delim) error {
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{':
				if err := skipComposite(dec, '}'); err != nil {
					return err
				}
			case '[':
				if err := skipComposite(dec, ']'); err != nil {
					return err
				}
			}
		}
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != end {
		return fmt.Errorf("expected %q", end)
	}
	return nil
}

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// cleanBench is the post-guard pass of design section 2.3. It records, before the guard runs,
// every copied string holding a currency character or an escape spelling of one. Then it runs
// marshalClean, decodes the result and cleans every key and string by one recursive rule.
func cleanBench(body any) (any, *apiFailure) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding benchmark: %v", err)
	}
	c := &cleaner{}
	var pre any
	if json.Unmarshal(raw, &pre) == nil {
		disclosePre(pre, "", c)
	}
	guarded, err := marshalClean(body)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding benchmark: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(guarded))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, failure(codeStoreUnreadable, "decoding benchmark: %v", err)
	}
	cleaned := c.value(value, "")
	if obj, ok := cleaned.(map[string]any); ok {
		obj["currency_symbols_removed"] = stringsToAny(c.currency)
		obj["price_fields_removed"] = stringsToAny(c.price)
		cleaned = obj
	}
	out, err := json.Marshal(cleaned)
	if err != nil {
		return nil, failure(codeStoreUnreadable, "encoding benchmark: %v", err)
	}
	return precleaned{json.RawMessage(out)}, nil
}

// cleaner collects fixed field paths whose text changed. Paths name fields, never data values.
type cleaner struct {
	currency []string
	price    []string
}

func addUnique(list *[]string, s string) {
	for _, x := range *list {
		if x == s {
			return
		}
	}
	*list = append(*list, s)
}

var currencyChars = regexp.MustCompile(`[$€£¥]`)
var escapeSpelling = regexp.MustCompile(`(?i)\\u(0024|20ac|00a3|00a5)`)
var priceKeyWords = regexp.MustCompile(`(?i)usd|cost`)

// priceFragment matches a name, a separator and a number or null.
var priceFragment = regexp.MustCompile(`"?([A-Za-z0-9_-]+)"?\s*[:=]\s*(-?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?|null)`)

// isPriceKey names a key that carries a dollar figure or its provenance.
func isPriceKey(key string) bool {
	switch strings.ToLower(key) {
	case "actual_basis", "shadow_basis", "mpi_profile", "mpi_index", "ppi_anchor", "ppi_shape_source", "ppi_index":
		return true
	}
	return priceKeyWords.MatchString(key)
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// disclosePre records, before the guard, each copied string holding a currency character or escape.
func disclosePre(v any, path string, c *cleaner) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			disclosePre(child, join(path, k), c)
		}
	case []any:
		for i, child := range x {
			disclosePre(child, fmt.Sprintf("%s[%d]", path, i), c)
		}
	case string:
		if currencyChars.MatchString(x) || escapeSpelling.MatchString(x) {
			addUnique(&c.currency, path)
		}
	}
}

// value cleans a decoded value. Keys lose currency characters first, then are tested as emitted.
func (c *cleaner) value(v any, path string) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, child := range x {
			kc := currencyChars.ReplaceAllString(k, "")
			if kc != k {
				addUnique(&c.currency, path)
			}
			if isPriceKey(kc) {
				addUnique(&c.price, path)
				continue
			}
			out[kc] = c.value(child, join(path, kc))
		}
		return out
	case []any:
		out := make([]any, 0, len(x))
		for i, child := range x {
			if obj, ok := child.(map[string]any); ok {
				if key, ok := obj["key"].(string); ok && isPriceKey(currencyChars.ReplaceAllString(key, "")) {
					addUnique(&c.price, path)
					continue
				}
			}
			out = append(out, c.value(child, fmt.Sprintf("%s[%d]", path, i)))
		}
		return out
	case string:
		return c.str(x, path)
	}
	return v
}

// str cleans one string. A whole string that decodes as one JSON value is cleaned as that value;
// otherwise each line is cleaned on its own, so a line that is itself JSON is decoded too.
func (c *cleaner) str(s, path string) string {
	if out, ok := c.jsonText(s, path); ok {
		return out
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if out, ok := c.jsonText(line, path); ok {
			lines[i] = out
			continue
		}
		lines[i] = c.line(line, path)
	}
	return strings.Join(lines, "\n")
}

// jsonText decodes a string that is exactly one JSON object or array and cleans it as a value.
func (c *cleaner) jsonText(s, path string) (string, bool) {
	t := strings.TrimSpace(s)
	if !(strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) || !json.Valid([]byte(t)) {
		return "", false
	}
	dec := json.NewDecoder(strings.NewReader(t))
	dec.UseNumber()
	var nested any
	if dec.Decode(&nested) != nil {
		return "", false
	}
	if currencyChars.MatchString(s) {
		addUnique(&c.currency, path)
	}
	out, err := json.Marshal(c.value(nested, path))
	if err != nil {
		return "", false
	}
	return string(out), true
}

// line removes currency characters, then rewrites each price fragment to the marker the guard uses.
func (c *cleaner) line(line, path string) string {
	if currencyChars.MatchString(line) {
		line = currencyChars.ReplaceAllString(line, "")
		addUnique(&c.currency, path)
	}
	return priceFragment.ReplaceAllStringFunc(line, func(m string) string {
		sub := priceFragment.FindStringSubmatch(m)
		name := strings.ToLower(sub[1])
		if strings.Contains(name, "usd") || strings.Contains(name, "cost") {
			addUnique(&c.price, path)
			return `"price_omitted":null`
		}
		return m
	})
}

func stringsToAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

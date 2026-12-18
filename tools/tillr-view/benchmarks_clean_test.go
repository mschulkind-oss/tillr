package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// cleanOne runs the cleaning pass over one copied text field and returns the cleaned field
// and the currency and price field lists.
func cleanOne(t *testing.T, text string) (string, []string, []string) {
	t.Helper()
	out, fail := cleanBench(map[string]any{"text": text})
	if fail != nil {
		t.Fatalf("cleanBench(%q): %v", text, fail)
	}
	pre, ok := out.(precleaned)
	if !ok {
		t.Fatalf("cleanBench returned %T, want precleaned", out)
	}
	raw, ok := pre.raw.(json.RawMessage)
	if !ok {
		t.Fatalf("precleaned raw is %T", pre.raw)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decoding cleaned body %s: %v", raw, err)
	}
	if strings.ContainsAny(string(raw), "$€£¥") {
		t.Errorf("raw body still carries a currency character: %s", raw)
	}
	cleaned, _ := body["text"].(string)
	return cleaned, stringList(t, body["currency_symbols_removed"]), stringList(t, body["price_fields_removed"])
}

// listsField reports whether a field list names the text field or one nested under it.
func listsField(list []string) bool {
	return slices.ContainsFunc(list, func(s string) bool {
		return s == "text" || strings.HasPrefix(s, "text.") || strings.HasPrefix(s, "text[")
	})
}

func stringList(t *testing.T, v any) []string {
	t.Helper()
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		s, ok := x.(string)
		if !ok {
			t.Fatalf("list element %v is %T, want string", x, x)
		}
		out = append(out, s)
	}
	return out
}

func TestCleanBenchCopiedTextCases(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		want     string
		currency bool // "text" listed in currency_symbols_removed
		price    bool // "text" listed in price_fields_removed
	}{
		{name: "plain HOME line", in: "$HOME/bin", want: "HOME/bin", currency: true},
		{name: "schema context line", in: `{"$schema":1}`, want: `{"schema":1}`, currency: true},
		{name: "escaped dollar key", in: `{"\u0024schema":1}`, want: `{"schema":1}`, currency: true},
		{name: "escaped euro key", in: `{"\u20ac":1}`, want: `{"":1}`, currency: true},
		{name: "pound line", in: "£ spent", want: " spent", currency: true},
		{name: "plain escape text left and listed", in: `schema \u0024`, want: `schema \u0024`, currency: true},
		{name: "json actual_usd member", in: `{"actual_usd":1.25,"ok":true}`, want: `{"ok":true}`, price: true},
		{name: "nested shadow_usd and mpi_profile", in: `{"note":"{\"shadow_usd\":2}","mpi_profile":"list"}`, want: `{"note":"{}"}`, price: true},
		{name: "ppi_anchor, ppi_shape_source, and ppi_index", in: `{"ppi_anchor":"claude-sonnet-4-6","ppi_shape_source":"run","ppi_index":1.25,"ok":true}`, want: `{"ok":true}`, price: true},
		{name: "array key avg_usd element", in: `[{"key":"avg_usd","value":3}]`, want: `[]`, price: true},
		{name: "diff baseline_usd line", in: `+  "baseline_usd": 4,`, want: `+  "price_omitted":null,`, price: true},
		{name: "diff blended_usd json line", in: `+{"blended_usd":3}`, want: `+{"price_omitted":null}`, price: true},
		{name: "effective_usd assignment", in: `effective_usd=5`, want: `"price_omitted":null`, price: true},
		{name: "ActualUSD float64 unchanged", in: `ActualUSD float64`, want: `ActualUSD float64`},
		{name: "key with dollar hiding actual_usd", in: `{"actual_u$sd":1.25}`, want: `{}`, currency: true, price: true},
		{name: "nested escaped shadow_usd", in: `{"note":"{\"shadow_u\\u0024sd\":2}"}`, want: `{"note":"{}"}`, currency: true, price: true},
		{name: "euro inside named usd", in: `effective_u€sd=5`, want: `"price_omitted":null`, currency: true, price: true},
		{name: "dollar inside cost key keeps ok", in: `{"co$st":1,"ok":true}`, want: `{"ok":true}`, currency: true, price: true},
		{name: "euro inside cost assignment", in: `co€st=2`, want: `"price_omitted":null`, currency: true, price: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, currency, price := cleanOne(t, tc.in)
			if got != tc.want {
				t.Errorf("cleaned = %q, want %q", got, tc.want)
			}
			if has := listsField(currency); has != tc.currency {
				t.Errorf("currency_symbols_removed = %v, want text listed=%v", currency, tc.currency)
			}
			if has := listsField(price); has != tc.price {
				t.Errorf("price_fields_removed = %v, want text listed=%v", price, tc.price)
			}
			if strings.ContainsAny(got, "$€£¥") {
				t.Errorf("cleaned text still carries a currency character: %q", got)
			}
		})
	}
}

func TestCleanBenchKeepsNonPriceMembers(t *testing.T) {
	got, _, price := cleanOne(t, `{"actual_usd":1.25,"ok":true}`)
	var obj map[string]any
	if err := json.Unmarshal([]byte(got), &obj); err != nil {
		t.Fatalf("decoding %q: %v", got, err)
	}
	if obj["ok"] != true {
		t.Errorf("ok = %v, want true", obj["ok"])
	}
	if _, ok := obj["actual_usd"]; ok {
		t.Errorf("actual_usd survived: %q", got)
	}
	if len(price) == 0 {
		t.Errorf("price_fields_removed empty for a removed price member")
	}
}

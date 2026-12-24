package watch

import (
	"strings"
	"testing"
)

func TestRenderGuidanceLineEventFallback(t *testing.T) {
	lookup := func(values map[string]any) func(string) any {
		return func(name string) any { return values[name] }
	}
	const def = "Fix any underlying fault on the closed backend without falling back to another model or backend."
	tmpl := "{{event.guidance ?? " + def + "}}"
	cases := []struct {
		name   string
		values map[string]any
		want   string
	}{
		{"present guidance wins", map[string]any{"guidance": "Reauthenticate now."}, "Reauthenticate now."},
		{"missing uses default", map[string]any{}, def},
		{"empty uses default", map[string]any{"guidance": ""}, def},
		{"literal unknown string is a present value", map[string]any{"guidance": "unknown"}, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := renderGuidanceLine(tmpl, nil, lookup(tc.values))
			if got != tc.want {
				t.Fatalf("renderGuidanceLine = %q; want %q", got, tc.want)
			}
		})
	}
	if got := renderGuidanceLine("{{event.failure_class ?? probe}} failure", nil, lookup(map[string]any{})); got != "probe failure" {
		t.Fatalf("summary default = %q", got)
	}
	if got := renderGuidanceLine("{{event.failure_class ?? probe}}", nil, lookup(map[string]any{"failure_class": "auth"})); got != "auth" {
		t.Fatalf("summary auth = %q", got)
	}
	if got := renderGuidanceLine("{{event.guidance}}", nil, lookup(map[string]any{})); got != "unknown" {
		t.Fatalf("bare missing placeholder must keep unknown, got %q", got)
	}
	if got := renderGuidanceLine("{{event.flag}}", nil, lookup(map[string]any{"flag": false})); got != "false" {
		t.Fatalf("false must render verbatim, got %q", got)
	}
}

func TestValidGuidancePlaceholderFallback(t *testing.T) {
	if !validGuidancePlaceholder("event.guidance ?? Do the safe thing.", When{}, nil, nil, true) {
		t.Fatal("event fallback placeholder rejected")
	}
	if validGuidancePlaceholder("event.guidance ?? ", When{}, nil, nil, true) {
		t.Fatal("empty fallback accepted")
	}
	if validGuidancePlaceholder("event.guidance ?? x", When{}, nil, nil, false) {
		t.Fatal("event placeholder accepted without event projection")
	}
	if validGuidancePlaceholder("event. bad ?? x", When{}, nil, nil, true) {
		t.Fatal("whitespace path accepted")
	}
	if _, err := extractGuidancePlaceholders("{{event.a ?? {nested}}}"); err == nil || !strings.Contains(err.Error(), "nested") {
		t.Fatalf("nested braces not rejected: %v", err)
	}
}

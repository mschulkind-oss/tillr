package definition

import (
	"strings"
	"testing"
)

func TestForeignPolicyFixtures(t *testing.T) {
	base := strings.Replace(sample, `"names":["complete-item"]`, `"names":["graph-policy"]`, 1)
	fixture := `{"name":"example","input":{"graph":{},"facts":{}},"want":{"transformation":{},"waits":[]}}`
	withFixtures := func(input, fixtures string) string {
		return strings.TrimSuffix(input, "}") + `,"graph_policy_fixtures":` + fixtures + `}`
	}
	valid := withFixtures(base, `[`+fixture+`]`)
	if d, err := Read(strings.NewReader(valid)); err != nil || len(d.GraphPolicyFixtures) != 1 {
		t.Fatalf("valid fixtures: %+v %v", d, err)
	}
	for _, tc := range []struct{ name, raw string }{
		{"missing", base},
		{"empty", withFixtures(base, `[]`)},
		{"no hook", withFixtures(sample, `[`+fixture+`]`)},
		{"blank name", strings.Replace(valid, `"example"`, `" "`, 1)},
		{"duplicate name", withFixtures(base, `[`+fixture+`,`+fixture+`]`)},
		{"missing input", strings.Replace(valid, `"input":{"graph":{},"facts":{}},`, ``, 1)},
		{"null input", strings.Replace(valid, `"input":{"graph":{},"facts":{}}`, `"input":null`, 1)},
		{"null want", strings.Replace(valid, `"want":{"transformation":{},"waits":[]}`, `"want":null`, 1)},
		{"missing want", strings.Replace(valid, `,"want":{"transformation":{},"waits":[]}`, ``, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Read(strings.NewReader(tc.raw)); err == nil {
				t.Fatalf("accepted %s", tc.raw)
			}
		})
	}
}

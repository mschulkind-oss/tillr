package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/graphstore"
)

const noChange = `{"transformation":{"rule":"","facts":[],"add":[],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[]}`

func TestForeignPolicy(t *testing.T) {
	t.Run("double evaluation refuses nondeterminism", func(t *testing.T) {
		root := t.TempDir()
		script := filepath.Join(root, "policy.sh")
		body := `#!/bin/sh
if [ "$1" = describe ]; then printf '%s\n' '{"hooks":{"graph-policy":[]}}'; exit 0; fi
cat > input-current
if [ -f counter ]; then
 cmp input-current input-first || exit 9
 printf '%s\n' '{"transformation":{"rule":"","facts":[],"add":[],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[{"reason":"owner","mover":"owner","node":""}]}'
else
 cp input-current input-first
 : > counter
 printf '%s\n' '` + noChange + `'
fi
`
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		input, err := json.Marshal(graphpolicy.ForeignRequest{Graph: graphstore.NewGraph("item"), Facts: graphpolicy.FactsJSON{}})
		if err != nil {
			t.Fatal(err)
		}
		steps := &ProcessSteps{Root: root, GraphPolicyFixtures: []definition.GraphPolicyFixture{{Name: "changing-answer", Input: input, Want: json.RawMessage(noChange)}}}
		steps.ConfigureHooks(&definition.Hooks{Argv: []string{script}, Names: []string{"graph-policy"}}, nil)
		err = steps.CheckPrograms(context.Background(), nil)
		if err == nil || !strings.Contains(err.Error(), "graph-policy") || !strings.Contains(err.Error(), "changing-answer") || !strings.Contains(err.Error(), "unequal") {
			t.Fatalf("nondeterminism: %v", err)
		}
	})
}

func TestForeignPolicyFixtureChecks(t *testing.T) {
	input := json.RawMessage(`{"graph":{"item_id":"item","revision":0,"nodes":{}},"facts":{}}`)
	badSeat := strings.Replace(noChange, `"rule":""`, `"rule":"new-work"`, 1)
	badSeat = strings.Replace(badSeat, `"add":[]`, `"add":[{"id":"w","kind":"work","seat":"not-declared"}]`, 1)
	for _, tc := range []struct {
		name, output, want, failure string
		exit                        int
	}{
		{name: "valid", output: noChange, want: noChange},
		{name: "wrong answer", output: strings.Replace(noChange, `"rule":""`, `"rule":"other"`, 1), want: noChange, failure: "differs from want"},
		{name: "unknown field", output: strings.Replace(noChange, `"rule":""`, `"unknown":true,"rule":""`, 1), want: noChange, failure: "unknown field"},
		{name: "trailing JSON", output: noChange + ` {}`, want: noChange, failure: "trailing data"},
		{name: "invalid want", output: noChange, want: `{}`, failure: "required field"},
		{name: "invalid wait", output: strings.Replace(noChange, `"waits":[]`, `"waits":[{"reason":"owner","mover":"","node":""}]`, 1), want: noChange, failure: "mover"},
		{name: "store refusal", output: badSeat, want: badSeat, failure: "store refusal"},
		{name: "nonzero exit", output: noChange, want: noChange, exit: 7, failure: "invocation 1 failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			script := filepath.Join(root, "policy.sh")
			body := "#!/bin/sh\nif [ \"$1\" = describe ]; then printf '%s\\n' '{\"hooks\":{\"graph-policy\":[]}}'; exit 0; fi\ncat >/dev/null\nprintf '%s\\n' '" + tc.output + "'\n"
			if tc.exit != 0 {
				body += "exit 7\n"
			}
			if err := os.WriteFile(script, []byte(body), 0700); err != nil {
				t.Fatal(err)
			}
			steps := &ProcessSteps{Root: root, GraphPolicyFixtures: []definition.GraphPolicyFixture{{Name: tc.name, Input: input, Want: json.RawMessage(tc.want)}}}
			steps.ConfigureHooks(&definition.Hooks{Argv: []string{script}, Names: []string{"graph-policy"}}, nil)
			err := steps.CheckPrograms(context.Background(), nil)
			if tc.failure == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "graph-policy") || !strings.Contains(err.Error(), tc.name) || !strings.Contains(err.Error(), tc.failure) {
				t.Fatalf("wanted %q for fixture %q: %v", tc.failure, tc.name, err)
			}
		})
	}
	steps := &ProcessSteps{}
	steps.ConfigureHooks(&definition.Hooks{Argv: []string{"unused"}, Names: []string{"graph-policy"}}, nil)
	if err := steps.checkGraphPolicyFixtures(context.Background()); err == nil || !strings.Contains(err.Error(), "nonempty") {
		t.Fatalf("missing fixtures: %v", err)
	}
}

func TestForeignPolicyJSONEquality(t *testing.T) {
	withWaits := `{"transformation":{"rule":"","facts":[],"add":[],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[{"reason":"owner","mover":"owner","node":""},{"reason":"item","mover":"m","node":"n","detail":"d"}]}`
	for _, tc := range []struct {
		name  string
		a, b  string
		equal bool
	}{
		{"whitespace and key order", noChange, " { \"waits\" : [ ] , \"transformation\":{\"remove_edges\":[],\"remove\":[],\"add_edges\":[],\"add\":[],\"facts\":[],\"rule\":\"\"}} ", true},
		{"omitted optional detail equals empty", withWaits, strings.Replace(withWaits, `"detail":"d"`, `"detail":"d"`, 1), true},
		{"explicit empty detail equals omitted", strings.Replace(withWaits, `,"detail":"d"`, ``, 1), strings.Replace(withWaits, `,"detail":"d"`, `,"detail":""`, 1), true},
		{"wait order is significant", withWaits, strings.Replace(withWaits, `{"reason":"owner","mover":"owner","node":""},{"reason":"item","mover":"m","node":"n","detail":"d"}`, `{"reason":"item","mover":"m","node":"n","detail":"d"},{"reason":"owner","mover":"owner","node":""}`, 1), false},
		{"facts order is significant", strings.Replace(noChange, `"facts":[]`, `"facts":["backend","owner"]`, 1), strings.Replace(noChange, `"facts":[]`, `"facts":["owner","backend"]`, 1), false},
		{"wrong wait mover differs", withWaits, strings.Replace(withWaits, `"mover":"m"`, `"mover":"other"`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := foreignJSONEqual([]byte(tc.a), []byte(tc.b)); got != tc.equal {
				t.Errorf("equal(%s, %s) = %v", tc.a, tc.b, got)
			}
		})
	}
}

func TestForeignPolicyWaitsObservable(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "graph.db")
	gs, err := graphstore.OpenSQLite(ctx, path, graphwire.Policy())
	if err != nil {
		t.Fatal(err)
	}
	if result, err := gs.CreateItem(ctx, graphstore.CreateItemRequest{RequestID: "create", ItemID: "item"}); err != nil || !result.Applied {
		t.Fatal(result, err)
	}
	gs.Close()
	script := filepath.Join(root, "policy.sh")
	response := `{"transformation":{"rule":"","facts":[],"add":[],"add_edges":[],"remove":[],"remove_edges":[]},"waits":[{"reason":"owner","mover":"owner-x","node":""}]}`
	body := "#!/bin/sh\nif [ \"$1\" = describe ]; then printf '%s\\n' '{\"hooks\":{\"graph-policy\":[]}}'; exit 0; fi\ncat >/dev/null\nprintf '%s\\n' '" + response + "'\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	var report bytes.Buffer
	steps := &ProcessSteps{Root: root}
	steps.ConfigureHooks(&definition.Hooks{Argv: []string{script}, Names: []string{"graph-policy"}}, nil)
	l := &Loop{cfg: LoopConfig{Store: path, Steps: steps, Report: &report}}
	waits, err := l.graphWriter().Apply(ctx, "item", graphpolicy.Facts{})
	if err != nil {
		t.Fatalf("valid hook response refused: %v", err)
	}
	if len(waits) != 1 || waits[0].Mover != "owner-x" {
		t.Fatalf("waits: %+v", waits)
	}
	if !strings.Contains(report.String(), "graph-policy wait on item: reason=owner mover=owner-x") {
		t.Fatalf("wait not observable: %q", report.String())
	}
}

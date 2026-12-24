package workflow

import (
	"strings"
	"testing"
	"time"
)

func TestCompileTOMLVarsDefaultsConditionsAndScopes(t *testing.T) {
	const head = "workflow = \"w\"\n"
	const step = "[[steps]]\nid = \"a\"\nkind = \"agent\"\n"
	tests := []struct {
		name    string
		raw     string
		opts    CompileOptions
		wantErr string
		check   func(t *testing.T, wf *Workflow)
	}{
		{
			name:    "required var missing",
			raw:     head + "[vars.x]\nrequired = true\n" + step,
			wantErr: "workflow-var-missing",
		},
		{
			name:    "required and default conflict",
			raw:     head + "[vars.x]\nrequired = true\ndefault = \"a\"\n" + step,
			wantErr: "cannot be both required",
		},
		{
			name:    "pattern mismatch",
			raw:     head + "[vars.x]\npattern = \"[a-z]+\"\n" + step,
			opts:    CompileOptions{Vars: map[string]string{"x": "A1"}},
			wantErr: "workflow-var-pattern",
		},
		{
			name:    "undeclared supplied var",
			raw:     head + step,
			opts:    CompileOptions{Vars: map[string]string{"y": "1"}},
			wantErr: "undeclared var",
		},
		{
			name: "substitutes title and argv",
			raw:  head + "[vars.n]\ndefault = \"ok\"\n[[steps]]\nid = \"a\"\nkind = \"command\"\ntitle = \"t-{{n}}\"\nargv = [\"echo\", \"{{n}}\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				s := wf.Stages[0]
				if s.Title != "t-ok" || s.Argv[1] != "ok" {
					t.Fatalf("substitution: title=%q argv=%v", s.Title, s.Argv)
				}
				if wf.ResolvedVars["n"] != "ok" || !wf.Vars["n"].HasDefault {
					t.Fatalf("resolved vars not recorded: %v %v", wf.ResolvedVars, wf.Vars)
				}
			},
		},
		{
			name:    "unresolved var reference",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\ntitle = \"{{nope}}\"\n",
			wantErr: "unresolved {{nope}}",
		},
		{
			name: "condition prunes excluded step",
			raw: head + "[vars.mode]\ndefault = \"dev\"\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\ncondition = \"{{mode}} == \\\"prod\\\"\"\nneeds = [\"a\"]\n" +
				"[[steps]]\nid = \"c\"\nkind = \"agent\"\nneeds = [\"b\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if len(wf.Stages) != 2 {
					t.Fatalf("want 2 stages after prune, got %d", len(wf.Stages))
				}
				for _, e := range wf.Edges {
					if e.From == "b" || e.To == "b" {
						t.Fatalf("edge to pruned stage kept: %+v", e)
					}
				}
			},
		},
		{
			name: "falsy negated condition keeps step",
			raw:  head + "[vars.f]\ndefault = \"false\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ncondition = \"!{{f}}\"\n",
			check: func(t *testing.T, wf *Workflow) {
				if len(wf.Stages) != 1 {
					t.Fatalf("negated falsy condition should keep step")
				}
			},
		},
		{
			name: "pruning required exit node fails",
			raw: head + "[exit]\nrequires_nodes = [\"b\"]\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\ncondition = \"false\"\n",
			wantErr: "prunes required exit node",
		},
		{
			name: "defaults apply and override",
			raw: head + "[defaults]\ncheck_timeout = \"2m\"\ninfra_backoff = [\"1s\"]\ndescription_file_inline_limit_bytes = 100\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				d := wf.Defaults
				if d.CheckTimeoutDuration != 2*time.Minute || d.InfraRetryMax != DefaultInfraRetryMax || d.MalformedRetryMax != DefaultMalformedRetryMax || d.DescriptionFileInlineLimitBytes != 100 {
					t.Fatalf("defaults not applied: %+v", d)
				}
				c := wf.Stages[1].Check
				if c == nil || wf.Stages[1].ID != "a.check" {
					t.Fatalf("expected a.check node at index 1: %+v", wf.Stages)
				}
				if c.TimeoutDuration != 2*time.Minute || len(c.InfraBackoffDurations) != 1 || c.InfraBackoffDurations[0] != time.Second {
					t.Fatalf("check did not inherit defaults: %+v", c)
				}
			},
		},
		{
			name:    "defaults forbid infra_retry_max",
			raw:     head + "[defaults]\ninfra_retry_max = 5\n" + step,
			wantErr: "workflow-forbidden-knob",
		},
		{
			name:    "step forbids malformed_retry_max",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\nmalformed_retry_max = -1\n",
			wantErr: "malformed_retry_max are forbidden",
		},
		{
			name:    "check forbids infra_retry_max",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\ninfra_retry_max = 0\n",
			wantErr: "infra_retry_max and malformed_retry_max are forbidden",
		},
		{
			name: "var substitutes numeric knobs and duration",
			raw: head + "max_parallel = \"{{mp}}\"\n[vars.mp]\ndefault = \"2\"\n[vars.dur]\ndefault = \"3m\"\n[vars.lim]\ndefault = \"64\"\n" +
				"[defaults]\ncheck_timeout = \"{{dur}}\"\ndescription_file_inline_limit_bytes = \"{{lim}}\"\n" +
				"[[steps]]\nid = \"a\"\nkind = \"command\"\nargv = [\"echo\"]\ntimeout_ms = \"{{mp}}00\"\ncheck_timeout = \"{{dur}}\"\n",
			check: func(t *testing.T, wf *Workflow) {
				if wf.MaxParallel != 2 || wf.Defaults.CheckTimeoutDuration != 3*time.Minute || wf.Defaults.DescriptionFileInlineLimitBytes != 64 {
					t.Fatalf("numeric/duration substitution: mp=%d defaults=%+v", wf.MaxParallel, wf.Defaults)
				}
				if wf.Stages[0].TimeoutMS != 200 || wf.Stages[0].CheckTimeoutDuration != 3*time.Minute {
					t.Fatalf("step substitution: %+v", wf.Stages[0])
				}
			},
		},
		{
			name:    "unresolved var in numeric knob",
			raw:     head + "[defaults]\ndescription_file_inline_limit_bytes = \"{{nope}}\"\n" + step,
			wantErr: "unresolved {{nope}}",
		},
		{
			name: "empty-string var makes condition falsy",
			raw: head + "[vars.flag]\ndefault = \"\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ncondition = \"{{flag}}\"\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\nneeds = [\"a\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if len(wf.Stages) != 1 || wf.Stages[0].ID != "b" {
					t.Fatalf("empty-string condition should prune a: %+v", wf.Stages)
				}
			},
		},
		{
			name: "pruning intermediate node disconnects required exit",
			raw: head + "[exit]\nrequires_nodes = [\"c\"]\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\ncondition = \"false\"\nneeds = [\"a\"]\n" +
				"[[steps]]\nid = \"c\"\nkind = \"agent\"\nneeds = [\"b\"]\n",
			wantErr: "pruning disconnects required exit stage",
		},
		{
			name: "pruning one branch of a diamond keeps exit reachable",
			raw: head + "[exit]\nrequires_nodes = [\"d\"]\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\nneeds = [\"a\"]\n" +
				"[[steps]]\nid = \"c\"\nkind = \"agent\"\nneeds = [\"a\"]\ncondition = \"false\"\n" +
				"[[steps]]\nid = \"d\"\nkind = \"agent\"\nneeds = [\"b\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if len(wf.Stages) != 3 {
					t.Fatalf("want 3 stages after prune, got %d", len(wf.Stages))
				}
			},
		},
		{
			name: "step check expands to a check node",
			raw: head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\nneeds = [\"a\"]\n" +
				"[watch]\n[watch.cycle_anchor]\nfrom = \"a.check\"\nto = \"a\"\nmax_cycles = 2\n",
			check: func(t *testing.T, wf *Workflow) {
				var check *Stage
				for i := range wf.Stages {
					if wf.Stages[i].ID == "a.check" {
						check = &wf.Stages[i]
					}
					if wf.Stages[i].ID == "a" && wf.Stages[i].Check == nil {
						t.Fatalf("parent must keep its check spec for checkloop")
					}
				}
				if check == nil || check.Kind != "check" || check.Check == nil || check.Check.Mode != "exec" {
					t.Fatalf("missing check node: %+v", wf.Stages)
				}
				var sawEdge, rewired bool
				for _, e := range wf.Edges {
					if e.From == "a" && e.To == "a.check" {
						sawEdge = true
					}
					if e.From == "a.check" && e.To == "b" {
						rewired = true
					}
				}
				if !sawEdge || !rewired {
					t.Fatalf("check edges not wired: %+v", wf.Edges)
				}
			},
		},
		{
			name: "file edge keeps producer and waits on check",
			raw: head + "[[steps]]\nid = \"r\"\nkind = \"agent\"\noutputs = { o = \"file\" }\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n" +
				"[[steps]]\nid = \"z\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"r\"\nto_node = \"z\"\nfrom_output = \"o\"\nto_input = \"i\"\n",
			check: func(t *testing.T, wf *Workflow) {
				for _, e := range wf.Edges {
					if e.To == "z" {
						if e.From != "r" || len(e.RequiresPassed) != 1 || e.RequiresPassed[0] != "r.check" {
							t.Fatalf("file edge rewired wrongly: %+v", e)
						}
					}
				}
			},
		},
		{
			name:    "check node id collides with declared step",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n[[steps]]\nid = \"a.check\"\nkind = \"agent\"\n",
			wantErr: "collides with a declared step",
		},
		{
			name:    "step description and description_file conflict",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\nprompt = \"p\"\ndescription_file = \"../assets/x.md\"\n",
			wantErr: "workflow-description-conflict",
		},
		{
			name:    "defaults check_timeout zero",
			raw:     head + "[defaults]\ncheck_timeout = \"0s\"\n" + step,
			wantErr: "check_timeout must be a duration > 0s",
		},
		{
			name:    "defaults inline limit zero",
			raw:     head + "[defaults]\ndescription_file_inline_limit_bytes = 0\n" + step,
			wantErr: "description_file_inline_limit_bytes must be > 0",
		},
		{
			name:    "scope on_fail unsupported",
			raw:     head + "[scopes.s]\non_fail = \"continue\"\n" + step,
			wantErr: "on_fail must be",
		},
		{
			name:    "step references undeclared scope",
			raw:     head + step + "scope = \"missing\"\n",
			wantErr: "undeclared scope",
		},
		{
			name: "scope and teardown role compile",
			raw:  head + "[scopes.s]\non_fail = \"abort_scope\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\nscope = \"s\"\nrole = \"teardown\"\n",
			check: func(t *testing.T, wf *Workflow) {
				if wf.Scopes["s"].OnFail != "abort_scope" || wf.Stages[0].Role != "teardown" {
					t.Fatalf("scope/role not wired: %+v", wf.Scopes)
				}
			},
		},
		{
			name:    "unknown role",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\nrole = \"boss\"\n",
			wantErr: "role \"boss\" is not supported",
		},
		{
			name:    "check group empty children",
			raw:     head + "[[steps]]\nid = \"g\"\nkind = \"check_group\"\nrepair_actor_order = [\"a\"]\n",
			wantErr: "needs non-empty children",
		},
		{
			name:    "check group empty repair order",
			raw:     head + step + "[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"a\"]\n",
			wantErr: "needs non-empty repair_actor_order",
		},
		{
			name:    "check group unknown child",
			raw:     head + step + "[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"zzz\"]\nrepair_actor_order = [\"a\"]\n",
			wantErr: "is not a declared step",
		},
		{
			name:    "step check_timeout zero",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\ncheck_timeout = \"0s\"\n",
			wantErr: "check_timeout must be > 0s",
		},
		{
			name: "check group default infra_backoff is 10s 30s 90s",
			raw:  head + step + "[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"a\"]\nrepair_actor_order = [\"a\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if got := strings.Join(stageByID(t, wf, "g").InfraBackoff, ","); got != "10s,30s,90s" {
					t.Fatalf("check_group default backoff = %q, want 10s,30s,90s", got)
				}
			},
		},
		{
			name: "check group inherits [defaults] infra_backoff",
			raw: head + "[defaults]\ninfra_backoff = [\"2s\", \"4s\"]\n" + step +
				"[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"a\"]\nrepair_actor_order = [\"a\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if got := strings.Join(stageByID(t, wf, "g").InfraBackoff, ","); got != "2s,4s" {
					t.Fatalf("check_group defaults backoff = %q, want 2s,4s", got)
				}
			},
		},
		{
			name: "check group own infra_backoff wins over [defaults]",
			raw: head + "[defaults]\ninfra_backoff = [\"2s\", \"4s\"]\n" + step +
				"[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"a\"]\nrepair_actor_order = [\"a\"]\ninfra_backoff = [\"7s\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if got := strings.Join(stageByID(t, wf, "g").InfraBackoff, ","); got != "7s" {
					t.Fatalf("check_group own backoff = %q, want 7s", got)
				}
			},
		},
		{
			name: "variable substitutes into description",
			raw:  head + "[vars.d]\ndefault = \"hello\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ndescription = \"say {{d}}\"\n",
			check: func(t *testing.T, wf *Workflow) {
				if s := stageByID(t, wf, "a"); s.Description != "say hello" || s.Prompt != "say hello" {
					t.Fatalf("description substitution: description=%q prompt=%q", s.Description, s.Prompt)
				}
			},
		},
		{
			name: "condition keeps step when variable value contains ==",
			raw: head + "[vars.mode]\ndefault = \"p==q\"\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\ncondition = \"{{mode}} == \\\"p==q\\\"\"\n",
			check: func(t *testing.T, wf *Workflow) {
				if len(wf.Stages) != 1 || wf.Stages[0].ID != "a" {
					t.Fatalf("== inside a value must not change the comparison: %+v", wf.Stages)
				}
			},
		},
		{
			name: "condition prunes step when variable value contains != and does not equal",
			raw: head + "[vars.mode]\ndefault = \"a!=b\"\n" +
				"[[steps]]\nid = \"a\"\nkind = \"agent\"\ncondition = \"{{mode}} == \\\"zzz\\\"\"\n" +
				"[[steps]]\nid = \"b\"\nkind = \"agent\"\n",
			check: func(t *testing.T, wf *Workflow) {
				if len(wf.Stages) != 1 || wf.Stages[0].ID != "b" {
					t.Fatalf("!= inside a value must not change the comparison: %+v", wf.Stages)
				}
			},
		},
		{
			name: "pruned step leaves check_group children and surviving requires_passed",
			raw: head + "[vars.on]\ndefault = \"no\"\n" +
				"[[steps]]\nid = \"p\"\nkind = \"agent\"\ncondition = \"{{on}}\"\n" +
				"[[steps]]\nid = \"q\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"p\", \"q\"]\nrepair_actor_order = [\"q\"]\n" +
				"[[steps]]\nid = \"z\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"q\"\nto_node = \"z\"\nrequires_passed = [\"p\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if got := strings.Join(stageByID(t, wf, "g").Children, ","); got != "q" {
					t.Fatalf("pruned child kept in check_group children: %q", got)
				}
				for _, e := range wf.Edges {
					if e.From == "q" && e.To == "z" && len(e.RequiresPassed) != 0 {
						t.Fatalf("pruned node kept in requires_passed: %+v", e)
					}
				}
			},
		},
		{
			name: "pass-outcome file edge keeps producer and lists check once",
			raw: head + "[[steps]]\nid = \"r\"\nkind = \"agent\"\noutputs = { o = \"file\" }\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n" +
				"[[steps]]\nid = \"z\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"r\"\nto_node = \"z\"\nfrom_output = \"o\"\nto_input = \"i\"\nwhen_outcome = \"pass\"\nrequires_passed = [\"r\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				e := edgeTo(t, wf, "z")
				if e.From != "r" || strings.Join(e.RequiresPassed, ",") != "r.check" {
					t.Fatalf("pass file edge: from=%q requires_passed=%v, want r with [r.check] once", e.From, e.RequiresPassed)
				}
			},
		},
		{
			name: "fail-outcome file edge does not gain the check node",
			raw: head + "[[steps]]\nid = \"r\"\nkind = \"agent\"\noutputs = { o = \"file\" }\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n" +
				"[[steps]]\nid = \"z\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"r\"\nto_node = \"z\"\nfrom_output = \"o\"\nto_input = \"i\"\nwhen_outcome = \"fail\"\n",
			check: func(t *testing.T, wf *Workflow) {
				e := edgeTo(t, wf, "z")
				if e.From != "r" || len(e.RequiresPassed) != 0 {
					t.Fatalf("fail file edge: from=%q requires_passed=%v, want r with none", e.From, e.RequiresPassed)
				}
			},
		},
		{
			name: "requires_passed on an edge from elsewhere names the check node",
			raw: head + "[[steps]]\nid = \"r\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n" +
				"[[steps]]\nid = \"s\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"z\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"s\"\nto_node = \"z\"\nrequires_passed = [\"r\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				e := edgeTo(t, wf, "z")
				if e.From != "s" || strings.Join(e.RequiresPassed, ",") != "r.check" {
					t.Fatalf("requires_passed not renamed: from=%q requires_passed=%v", e.From, e.RequiresPassed)
				}
			},
		},
		{
			name: "check node defaults to five minute timeout",
			raw:  head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				n := stageByID(t, wf, "a.check")
				if n.CheckTimeoutDuration != DefaultCheckTimeout || n.Check.TimeoutDuration != DefaultCheckTimeout {
					t.Fatalf("default check_timeout: node=%v spec=%v", n.CheckTimeoutDuration, n.Check.TimeoutDuration)
				}
			},
		},
		{
			name: "check node inherits the parent step scope",
			raw:  head + "[scopes.s]\non_fail = \"abort_scope\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\nscope = \"s\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if n := stageByID(t, wf, "a.check"); n.Scope != "s" {
					t.Fatalf("check node scope = %q, want s", n.Scope)
				}
			},
		},
		{
			name:    "zero steps rejected",
			raw:     head,
			wantErr: "at least one step",
		},
		{
			name:    "duplicate step ids rejected",
			raw:     head + step + step,
			wantErr: "duplicate step id",
		},
		{
			name:    "check and gate on one step rejected",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\ngate = \"x\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n",
			wantErr: "cannot combine check and gate",
		},
		{
			name:    "step escalate_after_rounds forbidden",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\nescalate_after_rounds = 3\n",
			wantErr: "escalate_after_rounds is forbidden",
		},
		{
			name:    "top-level escalate_after_rounds forbidden",
			raw:     head + "escalate_after_rounds = 3\n" + step,
			wantErr: "escalate_after_rounds is forbidden",
		},
		{
			name:    "step infra_retry_max forbidden",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\ninfra_retry_max = 2\n",
			wantErr: "infra_retry_max and malformed_retry_max are forbidden",
		},
		{
			name:    "step check_timeout negative rejected",
			raw:     head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\ncheck_timeout = \"-1s\"\n",
			wantErr: "check_timeout must be > 0s",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wf, err := CompileBytes([]byte(tc.raw), "t.toml", tc.opts)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if tc.check != nil {
				tc.check(t, wf)
			}
		})
	}
}

func stageByID(t *testing.T, wf *Workflow, id string) Stage {
	t.Helper()
	for _, s := range wf.Stages {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no stage %q in %+v", id, wf.Stages)
	return Stage{}
}

func edgeTo(t *testing.T, wf *Workflow, to string) Edge {
	t.Helper()
	for _, e := range wf.Edges {
		if e.To == to {
			return e
		}
	}
	t.Fatalf("no edge to %q in %+v", to, wf.Edges)
	return Edge{}
}

package workflow

import (
	"strings"
	"testing"
	"time"
)

func TestExpandCheckRefusals(t *testing.T) {
	const head = "workflow = \"w\"\n"
	const stepA = "[[steps]]\nid = \"a\"\nkind = \"agent\"\n"
	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{
			name:    "unknown check mode",
			raw:     head + stepA + "[steps.check]\nmode = \"shell\"\nargv = [\"true\"]\n",
			wantErr: "workflow-check-mode",
		},
		{
			name:    "write access on exec check",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\naccess = \"write\"\n",
			wantErr: "workflow-check-access",
		},
		{
			name:    "write access on agent check",
			raw:     head + stepA + "[steps.check]\nmode = \"agent\"\naccess = \"write\"\n",
			wantErr: "workflow-check-access",
		},
		{
			name:    "unknown check access",
			raw:     head + stepA + "[steps.check]\nmode = \"agent\"\naccess = \"append\"\n",
			wantErr: "workflow-check-access",
		},
		{
			name:    "exec check with empty argv",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = []\n",
			wantErr: "workflow-check-argv",
		},
		{
			name:    "exec check with empty binary name",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"\"]\n",
			wantErr: "workflow-check-argv",
		},
		{
			name:    "exec check runs sh",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"sh\", \"-c\", \"true\"]\n",
			wantErr: "workflow-check-shell",
		},
		{
			name:    "exec check runs a shell by relative path",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"tools/bash\"]\n",
			wantErr: "workflow-check-shell",
		},
		{
			name:    "exec check uses absolute path",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"/usr/bin/true\"]\n",
			wantErr: "workflow-check-path-escape",
		},
		{
			name:    "exec check escapes with leading parent",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"../bin/check\"]\n",
			wantErr: "workflow-check-path-escape",
		},
		{
			name:    "exec check escapes after a subdirectory",
			raw:     head + stepA + "[steps.check]\nmode = \"exec\"\nargv = [\"scripts/../../check\"]\n",
			wantErr: "workflow-check-path-escape",
		},
		{
			name: "requires_passed names no step",
			raw: head + stepA + "[[steps]]\nid = \"b\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"a\"\nto_node = \"b\"\nrequires_passed = [\"ghost\"]\n",
			wantErr: "workflow-unknown-node",
		},
		{
			name: "requires_passed closes a loop",
			raw: head + stepA + "[[steps]]\nid = \"b\"\nkind = \"agent\"\n[[steps]]\nid = \"c\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"a\"\nto_node = \"b\"\n" +
				"[[edges]]\nfrom_node = \"c\"\nto_node = \"a\"\nrequires_passed = [\"b\"]\n",
			wantErr: "workflow-cycle",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompileBytes([]byte(tc.raw), "w.toml", CompileOptions{})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestExpandCheckAccepted(t *testing.T) {
	const head = "workflow = \"w\"\n"
	tests := []struct {
		name  string
		raw   string
		check func(t *testing.T, wf *Workflow)
	}{
		{
			name: "relative exec path with inner parent that stays inside",
			raw:  head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"scripts/../check.sh\", \"--strict\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if c := findStage(wf, "a.check"); c == nil || c.Check.Mode != "exec" {
					t.Fatalf("exec check not expanded: %+v", wf.Stages)
				}
			},
		},
		{
			name: "check node carries parent id, checkpoint, and read_only access",
			raw: head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\naccess = \"write\"\ncheckpoint = true\n" +
				"[steps.check]\nmode = \"agent\"\n",
			check: func(t *testing.T, wf *Workflow) {
				c := findStage(wf, "a.check")
				if c == nil {
					t.Fatalf("missing check node: %+v", wf.Stages)
				}
				if c.Parent != "a" || !c.Checkpoint || c.Access != "read_only" || c.Kind != "check" {
					t.Fatalf("check node fields wrong: parent=%q checkpoint=%v access=%q kind=%q", c.Parent, c.Checkpoint, c.Access, c.Kind)
				}
				if p := findStage(wf, "a"); p == nil || p.Access != "write" || p.Parent != "" {
					t.Fatalf("parent must keep its own access and no parent: %+v", p)
				}
			},
		},
		{
			name: "ordinary agent step gains no check_timeout",
			raw:  head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\n",
			check: func(t *testing.T, wf *Workflow) {
				a := findStage(wf, "a")
				if a.CheckTimeout != "" || a.CheckTimeoutDuration != 0 {
					t.Fatalf("ordinary step gained check_timeout %q (%v)", a.CheckTimeout, a.CheckTimeoutDuration)
				}
			},
		},
		{
			name: "ordinary agent step keeps its own check_timeout",
			raw:  head + "[[steps]]\nid = \"a\"\nkind = \"agent\"\ncheck_timeout = \"30s\"\n",
			check: func(t *testing.T, wf *Workflow) {
				a := findStage(wf, "a")
				if a.CheckTimeout != "30s" || a.CheckTimeoutDuration != 30*time.Second {
					t.Fatalf("explicit check_timeout lost: %q (%v)", a.CheckTimeout, a.CheckTimeoutDuration)
				}
			},
		},
		{
			name: "check_group inherits the default check_timeout",
			raw: head + "[[steps]]\nid = \"r\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"g\"\nkind = \"check_group\"\nchildren = [\"r\"]\nrepair_actor_order = [\"worker\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				g := findStage(wf, "g")
				if g.CheckTimeout != "5m" || g.CheckTimeoutDuration != 5*time.Minute {
					t.Fatalf("check_group default timeout missing: %q (%v)", g.CheckTimeout, g.CheckTimeoutDuration)
				}
			},
		},
		{
			name: "requires_passed orders a stage after the entry it names",
			raw: head + "[[steps]]\nid = \"z\"\nkind = \"agent\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\n" +
				"[[steps]]\nid = \"m\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"a\"\nto_node = \"z\"\nrequires_passed = [\"m\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				if idx(wf, "m") > idx(wf, "z") || idx(wf, "a") > idx(wf, "z") {
					t.Fatalf("z must come after m and a: %v", stageIDs(wf))
				}
			},
		},
		{
			name: "requires_passed on a checked step names its check node and orders after it",
			raw: head + "[[steps]]\nid = \"p\"\nkind = \"agent\"\n[steps.check]\nmode = \"exec\"\nargv = [\"true\"]\n" +
				"[[steps]]\nid = \"z\"\nkind = \"agent\"\n" +
				"[[edges]]\nfrom_node = \"p\"\nto_node = \"z\"\nrequires_passed = [\"p\"]\n",
			check: func(t *testing.T, wf *Workflow) {
				for _, e := range wf.Edges {
					if e.To == "z" && strings.Join(e.RequiresPassed, ",") != "p.check" {
						t.Fatalf("requires_passed not rewritten to check node: %v", e.RequiresPassed)
					}
				}
				if idx(wf, "p.check") > idx(wf, "z") {
					t.Fatalf("z must come after p.check: %v", stageIDs(wf))
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			wf, err := CompileBytes([]byte(tc.raw), "w.toml", CompileOptions{})
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			tc.check(t, wf)
		})
	}
}

func findStage(wf *Workflow, id string) *Stage {
	for i := range wf.Stages {
		if wf.Stages[i].ID == id {
			return &wf.Stages[i]
		}
	}
	return nil
}

func idx(wf *Workflow, id string) int {
	for i := range wf.Stages {
		if wf.Stages[i].ID == id {
			return i
		}
	}
	return -1
}

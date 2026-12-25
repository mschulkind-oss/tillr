package workflow

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// wfDoc renders a workflow file: its name, then top-level keys, then steps.
// Top-level keys must precede the [[steps]] tables, so they come first.
func wfDoc(name, top string, steps ...string) string {
	return fmt.Sprintf("workflow = %q\n%s", name, top) + strings.Join(steps, "")
}

// step renders one agent [[steps]] table with a prompt and optional extra lines.
func step(id, prompt string, extra ...string) string {
	s := fmt.Sprintf("[[steps]]\nid = %q\nkind = \"agent\"\nprompt = %q\n", id, prompt)
	for _, line := range extra {
		s += line + "\n"
	}
	return s
}

func stageIDs(wf *Workflow) []string {
	ids := make([]string, 0, len(wf.Stages))
	for _, s := range wf.Stages {
		ids = append(ids, s.ID)
	}
	return ids
}

func hasEdge(wf *Workflow, from, to string) bool {
	return slices.ContainsFunc(wf.Edges, func(e Edge) bool { return e.From == from && e.To == to })
}

func wantIDs(t *testing.T, wf *Workflow, want ...string) {
	t.Helper()
	if got := stageIDs(wf); !slices.Equal(got, want) {
		t.Fatalf("stage IDs = %v, want %v", got, want)
	}
}

// TestResolveExtendsCompileFile compiles real parent and child files through
// CompileFile, so the compiler's call to resolveExtends is covered too.
func TestResolveExtendsCompileFile(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		child   string
		wantErr string
		check   func(t *testing.T, wf *Workflow)
	}{
		{
			name: "child with no steps inherits the parent's steps and edges",
			files: map[string]string{
				"p.toml":     wfDoc("p", "", step("a", "A"), step("b", "B", `needs = ["a"]`)),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n"),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				if wf.Name != "child" || !slices.Equal(wf.Extends, []string{"p"}) {
					t.Fatalf("identity: name=%q extends=%v", wf.Name, wf.Extends)
				}
				wantIDs(t, wf, "a", "b")
				if !hasEdge(wf, "a", "b") {
					t.Fatalf("inherited edge a->b missing: %+v", wf.Edges)
				}
			},
		},
		{
			name: "child adds a step after an inherited one",
			files: map[string]string{
				"p.toml":     wfDoc("p", "", step("a", "A"), step("b", "B", `needs = ["a"]`)),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n", step("c", "C", `needs = ["b"]`)),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				wantIDs(t, wf, "a", "b", "c")
				if !hasEdge(wf, "a", "b") || !hasEdge(wf, "b", "c") {
					t.Fatalf("edges: %+v", wf.Edges)
				}
			},
		},
		{
			name: "several parents fold left to right and replace a shared step in place",
			files: map[string]string{
				"p1.toml":    wfDoc("p1", "", step("a", "A"), step("s", "one")),
				"p2.toml":    wfDoc("p2", "", step("s", "two"), step("y", "Y")),
				"child.toml": wfDoc("child", "extends = [\"p1\", \"p2\"]\n"),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				wantIDs(t, wf, "a", "s", "y")
				if got := stageByID(t, wf, "s").Prompt; got != "two" {
					t.Fatalf("step s prompt = %q, want the later parent's \"two\"", got)
				}
			},
		},
		{
			name: "two parents sharing a grandparent resolve without a false cycle",
			files: map[string]string{
				"g.toml":     wfDoc("g", "", step("g1", "G")),
				"p1.toml":    wfDoc("p1", "extends = [\"g\"]\n", step("p1s", "P1")),
				"p2.toml":    wfDoc("p2", "extends = [\"g\"]\n", step("p2s", "P2")),
				"child.toml": wfDoc("child", "extends = [\"p1\", \"p2\"]\n"),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				wantIDs(t, wf, "g1", "p1s", "p2s")
			},
		},
		{
			name: "replacing a step drops the parent's needs for it",
			files: map[string]string{
				"p.toml":     wfDoc("p", "", step("a", "A"), step("b", "B", `needs = ["a"]`)),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n", step("b", "CHILD")),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				wantIDs(t, wf, "a", "b")
				if hasEdge(wf, "a", "b") {
					t.Fatalf("whole-step replacement kept the parent's needs edge: %+v", wf.Edges)
				}
				if got := stageByID(t, wf, "b").Prompt; got != "CHILD" {
					t.Fatalf("step b prompt = %q, want CHILD", got)
				}
			},
		},
		{
			name: "child with no steps and no parent steps still fails as empty",
			files: map[string]string{
				"p.toml":     wfDoc("p", ""),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n"),
			},
			child:   "child.toml",
			wantErr: "workflow-empty-stages",
		},
		{
			name: "inherited workflow checkpoint is kept when the child omits it",
			files: map[string]string{
				"p.toml":     wfDoc("p", "checkpoint = true\n", step("a", "A")),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n"),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				if !wf.Checkpoint {
					t.Fatal("inherited checkpoint = true was dropped")
				}
			},
		},
		{
			name: "child checkpoint = false against an inherited true fails",
			files: map[string]string{
				"p.toml":     wfDoc("p", "checkpoint = true\n", step("a", "A")),
				"child.toml": wfDoc("child", "extends = [\"p\"]\ncheckpoint = false\n"),
			},
			child:   "child.toml",
			wantErr: "workflow-checkpoint-monotonic",
		},
		{
			name: "inherited step checkpoint is kept when the child replaces the step",
			files: map[string]string{
				"p.toml":     wfDoc("p", "", step("s", "P", "checkpoint = true")),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n", step("s", "CHILD")),
			},
			child: "child.toml",
			check: func(t *testing.T, wf *Workflow) {
				s := stageByID(t, wf, "s")
				if !s.Checkpoint || s.Prompt != "CHILD" {
					t.Fatalf("step s: checkpoint=%v prompt=%q, want checkpoint kept and CHILD", s.Checkpoint, s.Prompt)
				}
			},
		},
		{
			name: "child step checkpoint = false against an inherited true fails",
			files: map[string]string{
				"p.toml":     wfDoc("p", "", step("s", "P", "checkpoint = true")),
				"child.toml": wfDoc("child", "extends = [\"p\"]\n", step("s", "CHILD", "checkpoint = false")),
			},
			child:   "child.toml",
			wantErr: "workflow-checkpoint-monotonic",
		},
		{
			name: "missing parent fails with workflow-extends-missing",
			files: map[string]string{
				"child.toml": wfDoc("child", "extends = [\"nope\"]\n", step("a", "A")),
			},
			child:   "child.toml",
			wantErr: "workflow-extends-missing",
		},
		{
			name: "direct cycle reports the full path",
			files: map[string]string{
				"a.toml": wfDoc("a", "extends = [\"b\"]\n", step("a", "A")),
				"b.toml": wfDoc("b", "extends = [\"a\"]\n", step("b", "B")),
			},
			child:   "a.toml",
			wantErr: "a -> b -> a",
		},
		{
			name: "self-extension reports the full path",
			files: map[string]string{
				"a.toml": wfDoc("a", "extends = [\"a\"]\n", step("a", "A")),
			},
			child:   "a.toml",
			wantErr: "a -> a",
		},
		{
			name: "three-workflow cycle reports the full path",
			files: map[string]string{
				"a.toml": wfDoc("a", "extends = [\"b\"]\n", step("a", "A")),
				"b.toml": wfDoc("b", "extends = [\"c\"]\n", step("b", "B")),
				"c.toml": wfDoc("c", "extends = [\"a\"]\n", step("c", "C")),
			},
			child:   "a.toml",
			wantErr: "a -> b -> c -> a",
		},
		{
			name: "empty extends entry fails",
			files: map[string]string{
				"child.toml": wfDoc("child", "extends = [\"\"]\n", step("a", "A")),
			},
			child:   "child.toml",
			wantErr: "workflow-extends-ref",
		},
		{
			name: "parent with upward traversal fails with workflow-extends-escape",
			files: map[string]string{
				"child.toml": wfDoc("child", "extends = [\"../p\"]\n", step("a", "A")),
			},
			child:   "child.toml",
			wantErr: "workflow-extends-escape",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for rel, content := range tt.files {
				writeLayerTestFile(t, root, rel, content)
			}
			opts := CompileOptions{WorkflowLayers: []Layer{{Name: "local", Root: root}}}
			wf, err := CompileFile(filepath.Join(root, tt.child), opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if tt.check != nil {
				tt.check(t, wf)
			}
		})
	}
}

// TestResolveExtendsHighestLayerWins checks that a parent present in two layers
// comes from the higher one, and that a parent present in only a lower layer
// still resolves.
func TestResolveExtendsHighestLayerWins(t *testing.T) {
	hi, lo := t.TempDir(), t.TempDir()
	writeLayerTestFile(t, hi, "p.toml", wfDoc("p", "", step("hi", "HIGH")))
	writeLayerTestFile(t, lo, "p.toml", wfDoc("p", "", step("lo", "LOW")))
	writeLayerTestFile(t, lo, "q.toml", wfDoc("q", "", step("q", "Q")))
	child := t.TempDir()
	writeLayerTestFile(t, child, "child.toml", wfDoc("child", "extends = [\"p\", \"q\"]\n"))

	layers := []Layer{{Name: "hi", Root: hi}, {Name: "lo", Root: lo}}
	wf, err := CompileFile(filepath.Join(child, "child.toml"), CompileOptions{WorkflowLayers: layers})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	wantIDs(t, wf, "hi", "q")
	if got := stageByID(t, wf, "hi").Prompt; got != "HIGH" {
		t.Fatalf("parent p came from the wrong layer: prompt %q", got)
	}
}

// TestResolveExtendsRefusesEscapingParent checks that a parent reached through
// a symlink that leaves its layer fails with workflow-extends-escape. It does
// not fall through to a valid copy in a lower layer, for both layer kinds.
func TestResolveExtendsRefusesEscapingParent(t *testing.T) {
	tests := []struct {
		name  string
		ref   string
		setup func(t *testing.T, hi, outside string)
	}{
		{
			name: "symlinked parent file",
			ref:  "p",
			setup: func(t *testing.T, hi, outside string) {
				writeLayerTestFile(t, outside, "p.toml", wfDoc("p", "", step("out", "OUT")))
				symlinkLayerTest(t, filepath.Join(outside, "p.toml"), filepath.Join(hi, "p.toml"))
			},
		},
		{
			name: "symlinked directory holding the parent",
			ref:  "sub/p",
			setup: func(t *testing.T, hi, outside string) {
				writeLayerTestFile(t, outside, "p.toml", wfDoc("p", "", step("out", "OUT")))
				symlinkLayerTest(t, outside, filepath.Join(hi, "sub"))
			},
		},
	}
	for _, tt := range tests {
		for _, variant := range []string{"root", "fs"} {
			t.Run(tt.name+"/"+variant, func(t *testing.T) {
				hi, outside, lo, child := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
				tt.setup(t, hi, outside)
				writeLayerTestFile(t, lo, tt.ref+".toml", wfDoc("p", "", step("lo", "LOW")))
				writeLayerTestFile(t, child, "child.toml", wfDoc("child", fmt.Sprintf("extends = [%q]\n", tt.ref)))

				layers := []Layer{layerVariants(hi)[variant], {Name: "lo", Root: lo}}
				_, err := CompileFile(filepath.Join(child, "child.toml"), CompileOptions{WorkflowLayers: layers})
				if err == nil || !strings.Contains(err.Error(), "workflow-extends-escape") {
					t.Fatalf("want workflow-extends-escape, got %v", err)
				}
			})
		}
	}
}

// TestMergeEdgesDropsOnlyExactDuplicates covers edge de-duplication when parents
// are merged: a repeated edge collapses, but one that differs only in
// requires_passed survives, and nil and empty requires_passed count as equal.
func TestMergeEdgesDropsOnlyExactDuplicates(t *testing.T) {
	ab := Edge{From: "a", To: "b"}
	gated := Edge{From: "a", To: "b", RequiresPassed: []string{"c"}}
	tests := []struct {
		name    string
		base    []Edge
		overlay []Edge
		want    int
	}{
		{"exact duplicate collapses", []Edge{ab}, []Edge{ab}, 1},
		{"differs only in requires_passed survives", []Edge{ab}, []Edge{gated}, 2},
		{"nil and empty requires_passed match", []Edge{ab}, []Edge{{From: "a", To: "b", RequiresPassed: []string{}}}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := mergeTOMLWorkflows(tomlWorkflow{Edges: tt.base}, tomlWorkflow{Edges: tt.overlay}, "test")
			if err != nil {
				t.Fatalf("merge: %v", err)
			}
			if len(out.Edges) != tt.want {
				t.Fatalf("edges = %d (%+v), want %d", len(out.Edges), out.Edges, tt.want)
			}
		})
	}
}

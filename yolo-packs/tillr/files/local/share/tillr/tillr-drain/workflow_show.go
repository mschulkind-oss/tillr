package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr/setupcheck"
	workflowir "github.com/mschulkind-oss/tillr/workflow"
)

const workflowShowUsage = `Usage: tillr drain workflow show <name|path> [--json]
Prints the compiled workflow: its DAG, resolved description_file paths, defaults and watch rules.
<name> is a <ref>@v<N> resolved like a stage's workflow; a path to a .json or .toml file also works.
--json prints the compiled IR instead of the summary.
`

// workflowShow compiles one workflow through the shared tools/tillr/workflow IR and prints it.
func workflowShow(args []string, stdout, stderr io.Writer) int {
	asJSON := false
	var target string
	for _, arg := range args {
		switch {
		case arg == "--help" || arg == "-h":
			fmt.Fprint(stdout, workflowShowUsage)
			return 0
		case arg == "--json":
			asJSON = true
		case strings.HasPrefix(arg, "-"):
			fmt.Fprintf(stderr, "workflow show: unknown flag %q\n%s", arg, workflowShowUsage)
			return 2
		case target == "":
			target = arg
		default:
			fmt.Fprintf(stderr, "workflow show: expects exactly one workflow\n%s", workflowShowUsage)
			return 2
		}
	}
	if target == "" {
		fmt.Fprint(stderr, workflowShowUsage)
		return 2
	}
	path, ref, err := resolveWorkflowShowTarget(target)
	if err != nil {
		fmt.Fprintf(stderr, "workflow show: %v\n", err)
		return 1
	}
	wf, err := workflowir.CompileFile(path, workflowir.CompileOptions{Ref: ref})
	if err != nil {
		fmt.Fprintf(stderr, "workflow show: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(wf); err != nil {
			fmt.Fprintf(stderr, "workflow show: %v\n", err)
			return 1
		}
		return 0
	}
	printWorkflowShow(stdout, path, wf)
	return 0
}

// resolveWorkflowShowTarget returns the file to compile and the ref to check its name against.
// A path names its own file, so it carries no ref; a <ref>@v<N> resolves through setupcheck.
func resolveWorkflowShowTarget(target string) (string, string, error) {
	switch filepath.Ext(target) {
	case ".json", ".toml":
		abs, err := filepath.Abs(target)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Stat(abs); err != nil {
			return "", "", err
		}
		return abs, "", nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", "", err
	}
	path, _, err := setupcheck.ResolveWorkflow(workflowRoot(cwd), target)
	if err != nil {
		return "", "", err
	}
	return path, target, nil
}

// printWorkflowShow writes the human summary of a compiled workflow.
func printWorkflowShow(w io.Writer, source string, wf *workflowir.Workflow) {
	fmt.Fprintf(w, "workflow %s (version %d)\nsource: %s\n", wf.Name, wf.Version, source)
	d := wf.Defaults
	fmt.Fprintf(w, "defaults: check_timeout=%s infra_backoff=%s description_file_inline_limit_bytes=%d",
		d.CheckTimeout, strings.Join(d.InfraBackoff, ","), d.DescriptionFileInlineLimitBytes)
	if wf.MaxParallel > 0 {
		fmt.Fprintf(w, " max_parallel=%d", wf.MaxParallel)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "stages:")
	for _, s := range wf.Stages {
		fmt.Fprintf(w, "  %s kind=%s", s.ID, s.Kind)
		if s.Seat != "" {
			fmt.Fprintf(w, " seat=%s", s.Seat)
		}
		if s.Access != "" {
			fmt.Fprintf(w, " access=%s", s.Access)
		}
		if s.Role != "" {
			fmt.Fprintf(w, " role=%s", s.Role)
		}
		fmt.Fprintln(w)
		if s.ResolvedDescriptionFile != "" {
			fmt.Fprintf(w, "    description_file=%s (%s, %d bytes)\n", s.ResolvedDescriptionFile, s.PromptMode, s.PromptBytes)
		}
		if s.Check != nil {
			fmt.Fprintf(w, "    check node %s.check (mode=%s)\n", s.ID, s.Check.Mode)
			if s.Check.ResolvedDescriptionFile != "" {
				fmt.Fprintf(w, "    check description_file=%s (%s, %d bytes)\n", s.Check.ResolvedDescriptionFile, s.Check.PromptMode, s.Check.PromptBytes)
			}
		}
	}
	fmt.Fprintln(w, "edges:")
	for _, e := range wf.Edges {
		fmt.Fprintf(w, "  %s -> %s", e.From, e.To)
		if e.WhenOutcome != "" {
			fmt.Fprintf(w, " when_outcome=%s", e.WhenOutcome)
		}
		if e.FromOutput != "" {
			fmt.Fprintf(w, " from_output=%s", e.FromOutput)
		}
		if len(e.RequiresPassed) > 0 {
			fmt.Fprintf(w, " requires_passed=%s", strings.Join(e.RequiresPassed, ","))
		}
		fmt.Fprintln(w)
	}
	if wf.Watch == nil {
		fmt.Fprintln(w, "watch: none")
		return
	}
	fmt.Fprintln(w, "watch:")
	if ca := wf.Watch.CycleAnchor; ca != nil {
		fmt.Fprintf(w, "  cycle_anchor %s -> %s max_cycles=%d\n", ca.From, ca.To, ca.MaxCycles)
	}
	for _, p := range wf.Watch.OscillationPairs {
		fmt.Fprintf(w, "  oscillation_pairs %s <-> %s threshold=%d\n", p.A, p.B, p.Threshold)
	}
}

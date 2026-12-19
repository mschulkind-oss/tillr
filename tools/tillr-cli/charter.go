package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/setupcheck"
)

type charterSummary struct {
	Name         string   `json:"name"`
	Origin       string   `json:"origin"`
	Builtin      bool     `json:"builtin"`
	Dir          string   `json:"dir,omitempty"`
	Definition   string   `json:"definition,omitempty"`
	WorkflowsDir string   `json:"workflows_dir,omitempty"`
	CommandsJSON string   `json:"commands_json,omitempty"`
	BriefTpl     string   `json:"brief_template,omitempty"`
	HookArgv     []string `json:"hook_argv,omitempty"`
	HookNames    []string `json:"hook_names,omitempty"`
	Workflows    []string `json:"workflows,omitempty"`
}

func runCharter(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "tillr charter: a face is required; name one of: list, show")
		return record.ExitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, "Usage: tillr charter <face> [flags]\n\nFaces:\n  list   list discovered charter bundles across repo, TILLR_CHARTER_PATH, XDG dirs, and built-ins\n  show   inspect a charter bundle's definition, workflows, commands, and hooks")
		return record.ExitOK
	case "list":
		return runCharterList(args[1:], stdout, stderr)
	case "show":
		return runCharterShow(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tillr charter: %q is not a face; name one of: list, show\n", args[0])
		return record.ExitUsage
	}
}

func runCharterList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr charter list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "emit JSON array of discovered charters")
	root := fs.String("root", ".", "repository root for repo-local charter overrides")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr charter list [--root <path>] [--json]")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr charter list: %v\n", err)
		return record.ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "tillr charter list: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return record.ExitUsage
	}
	charters, err := setupcheck.ListCharters(*root)
	if err != nil {
		fmt.Fprintf(stderr, "tillr charter list: %v\n", err)
		return record.ExitInternal
	}
	if *asJSON {
		out := make([]charterSummary, 0, len(charters))
		for _, c := range charters {
			out = append(out, charterSummary{
				Name:         c.Name,
				Origin:       c.Origin,
				Builtin:      c.Builtin,
				Dir:          c.CharterDir,
				Definition:   c.DefinitionPath,
				WorkflowsDir: c.WorkflowsDir,
				CommandsJSON: c.CommandsPath,
			})
		}
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(out); err != nil {
			fmt.Fprintf(stderr, "tillr charter list: %v\n", err)
			return record.ExitInternal
		}
		return record.ExitOK
	}
	for _, c := range charters {
		loc := c.CharterDir
		if loc == "" {
			loc = "(embedded)"
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", c.Name, c.Origin, loc)
	}
	return record.ExitOK
}

func runCharterShow(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("tillr charter show", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "emit JSON charter summary")
	root := fs.String("root", ".", "repository root for repo-local charter overrides")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tillr charter show [--root <path>] [--json] <name|path>")
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			return record.ExitOK
		}
		fmt.Fprintf(stderr, "tillr charter show: %v\n", err)
		return record.ExitUsage
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "tillr charter show: requires <name|path>")
		return record.ExitUsage
	}
	ref := fs.Arg(0)
	res, err := setupcheck.ResolveCharterRef(*root, ref)
	if err != nil {
		fmt.Fprintf(stderr, "tillr charter show: %v\n", err)
		return record.ExitUsage
	}
	var def definition.Definition
	if res.Builtin {
		d, ok, dErr := definition.BuiltinDefinition(res.Name)
		if !ok || dErr != nil {
			fmt.Fprintf(stderr, "tillr charter show: built-in charter %q: %v\n", res.Name, dErr)
			return record.ExitUsage
		}
		def = d
	} else {
		if _, statErr := os.Stat(res.DefinitionPath); statErr != nil {
			fmt.Fprintf(stderr, "tillr charter show: charter %q not found (%s: %v)\n", ref, res.DefinitionPath, statErr)
			return record.ExitUsage
		}
		d, dErr := definition.Load(res.DefinitionPath)
		if dErr != nil {
			fmt.Fprintf(stderr, "tillr charter show: %s: %v\n", res.DefinitionPath, dErr)
			return record.ExitUsage
		}
		def = d
	}
	name := res.Name
	if name == "" {
		name = def.Name
	}
	workflows := listWorkflowNames(res.WorkflowsDir)
	summary := charterSummary{
		Name:         name,
		Origin:       res.Origin,
		Builtin:      res.Builtin,
		Dir:          res.CharterDir,
		Definition:   res.DefinitionPath,
		WorkflowsDir: res.WorkflowsDir,
		CommandsJSON: res.CommandsPath,
		BriefTpl:     def.BriefTemplate,
		Workflows:    workflows,
	}
	if def.Hooks != nil {
		resolvedHooks := setupcheck.ResolveHookArgv(res.CharterDir, def.Hooks)
		summary.HookArgv = resolvedHooks.Argv
		summary.HookNames = resolvedHooks.Names
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(summary); err != nil {
			fmt.Fprintf(stderr, "tillr charter show: %v\n", err)
			return record.ExitInternal
		}
		return record.ExitOK
	}
	fmt.Fprintf(stdout, "name: %s\norigin: %s\n", summary.Name, summary.Origin)
	if summary.Dir != "" {
		fmt.Fprintf(stdout, "dir: %s\n", summary.Dir)
	}
	if summary.Definition != "" {
		fmt.Fprintf(stdout, "definition: %s\n", summary.Definition)
	}
	if summary.WorkflowsDir != "" {
		fmt.Fprintf(stdout, "workflows_dir: %s\n", summary.WorkflowsDir)
	}
	if summary.CommandsJSON != "" {
		fmt.Fprintf(stdout, "commands_json: %s\n", summary.CommandsJSON)
	}
	if summary.BriefTpl != "" {
		fmt.Fprintf(stdout, "brief_template: %s\n", summary.BriefTpl)
	}
	if len(summary.HookArgv) > 0 {
		fmt.Fprintf(stdout, "hooks: %s (%s)\n", strings.Join(summary.HookArgv, " "), strings.Join(summary.HookNames, ", "))
	}
	if len(summary.Workflows) > 0 {
		fmt.Fprintf(stdout, "workflows: %s\n", strings.Join(summary.Workflows, ", "))
	}
	return record.ExitOK
}

func listWorkflowNames(dir string) []string {
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if filepath.Ext(entry.Name()) == ".json" {
			out = append(out, strings.TrimSuffix(entry.Name(), ".json"))
		}
	}
	sort.Strings(out)
	return out
}

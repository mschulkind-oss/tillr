package main

import (
	"fmt"
	"io"

	"github.com/mschulkind-oss/tillr/tools/statemap/discovery"
)

func statemapSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "statemap",
		Version:              "0.1.0",
		Description:          "Static checker, exporter, and code generator for declarative .sm state-machine specs",
		ReservedMetaCommands: []string{"__schema"},
		Commands: []discovery.Command{
			{
				Name:    "check",
				Group:   "Verify",
				Short:   "Statically verify a .sm state-machine specification",
				Usage:   "statemap check <spec> [--liveness] [--json]",
				Example: "statemap check order.sm\n  statemap check order.sm --liveness --json",
			},
			{
				Name:    "export",
				Group:   "Generate",
				Short:   "Export a .sm spec to Markdown + Mermaid or deterministic JSON AST",
				Usage:   "statemap export <--md|--json> <spec> [--template <file>] [--out <file>] [--check]",
				Example: "statemap export --md order.sm --out order.md\n  statemap export --json order.sm",
			},
			{
				Name:    "gen",
				Group:   "Generate",
				Short:   "Generate Go router/storage code or SQLite trigger DDL from a .sm spec",
				Usage:   "statemap gen <--go|--sql> <spec> [--pkg <pkg>] [--prefix <name>] [--out <file>] [--check]",
				Example: "statemap gen --go order.sm --pkg order --out zz_generated_transitions.go\n  statemap gen --sql order.sm",
			},
			{
				Name:    "verify",
				Group:   "Verify",
				Short:   "Verify all .sm specs and generated artifacts across a repository",
				Usage:   "statemap verify [--root <dir>] [--config <file>] [--md-dir <dir>] [--go-file <name>] [--exclude <prefix>] [--liveness] [--json] [repo-root]",
				Example: "statemap verify\n  statemap verify --root . --liveness --json",
			},
		},
	}
}

func runSchema(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		if args[0] == "-h" || args[0] == "--help" {
			fmt.Fprintln(stdout, "usage: statemap __schema")
			return 0
		}
		fmt.Fprintf(stderr, "statemap __schema: unexpected argument %q\n", args[0])
		fmt.Fprintln(stderr, "usage: statemap __schema")
		return 2
	}
	if err := discovery.WriteSchema(stdout, statemapSchema()); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	return 0
}

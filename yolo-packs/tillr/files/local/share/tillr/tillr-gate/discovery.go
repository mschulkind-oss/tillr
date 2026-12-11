package main

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrGateSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-gate",
		Version:              buildstamp.Read().String(),
		Description:          "Derive change records, plan checks, run verdicts, and measure landing tiers",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "change",
				Group:   "Gate Pipeline",
				Short:   "Derive a gate.change record from a candidate diff and worktree",
				Usage:   "tillr-gate change --base SHA --head SHA --run ID --worktree DIR [--output FILE]",
				Example: "tillr-gate change --base main --head HEAD --run r1 --worktree . --output change.json",
			},
			{
				Name:    "plan",
				Group:   "Gate Pipeline",
				Short:   "Choose the checks a gate.change needs and write a gate.plan",
				Usage:   "tillr-gate plan --input FILE --registry DIR [--output FILE] [flags]",
				Example: "tillr-gate plan --input change.json --registry tools/gate/checks --output plan.json",
			},
			{
				Name:    "run",
				Group:   "Gate Pipeline",
				Short:   "Judge a gate.plan in a worktree and emit a gate.verdict",
				Usage:   "tillr-gate run --input FILE --worktree DIR [flags]",
				Example: "tillr-gate run --input plan.json --worktree .",
			},
			{
				Name:    "change-gate",
				Group:   "Gate Pipeline",
				Short:   "Run change, plan, and verdict in one command for a candidate",
				Usage:   "tillr-gate change-gate --base SHA --head SHA [--runner NAME] [--logs DIR] [flags]",
				Example: "tillr-gate change-gate --base main --head HEAD",
			},
			{
				Name:    "shadow",
				Group:   "Gate Pipeline",
				Short:   "Measure what a landing tier change would cost without judging",
				Usage:   "tillr-gate shadow --input FILE --worktree DIR [--output FILE] [--logs DIR]",
				Example: "tillr-gate shadow --input plan.json --worktree . --output shadow.json",
			},
			{
				Name:    "checks",
				Group:   "Checks & Analysis",
				Short:   "Inspect or validate check definitions in a registry directory",
				Usage:   "tillr-gate checks [--registry DIR] [flags]",
				Example: "tillr-gate checks --registry tools/gate/checks",
			},
			{
				Name:    "classify",
				Group:   "Checks & Analysis",
				Short:   "Classify check results or site changes",
				Usage:   "tillr-gate classify [flags]",
				Example: "tillr-gate classify --help",
			},
			{
				Name:    "go-affected",
				Group:   "Checks & Analysis",
				Short:   "Name the Go packages and modules reached by a change",
				Usage:   "tillr-gate go-affected --base SHA --head SHA [--worktree DIR] [flags]",
				Example: "tillr-gate go-affected --base main --head HEAD --worktree .",
			},
			{
				Name:    "shards",
				Group:   "Checks & Analysis",
				Short:   "Partition Go tests into balanced shards",
				Usage:   "tillr-gate shards <module> [-k N] [flags]",
				Example: "tillr-gate shards tools/tillr -k 6",
			},
			{
				Name:    "tree-check",
				Group:   "Checks & Analysis",
				Short:   "Run repository tree invariants against a worktree",
				Usage:   "tillr-gate tree-check [--root DIR] [flags]",
				Example: "tillr-gate tree-check --root .",
			},
			{
				Name:    "enable",
				Group:   "Registry & Evidence",
				Short:   "Enable a disabled check in the registry",
				Usage:   "tillr-gate enable --check ID [flags]",
				Example: "tillr-gate enable --help",
			},
			{
				Name:    "disabled-args",
				Group:   "Registry & Evidence",
				Short:   "Emit disabled-check arguments for gate execution",
				Usage:   "tillr-gate disabled-args [flags]",
				Example: "tillr-gate disabled-args --help",
			},
			{
				Name:    "forget",
				Group:   "Registry & Evidence",
				Short:   "Forget recorded check evidence",
				Usage:   "tillr-gate forget [flags]",
				Example: "tillr-gate forget --help",
			},
			{
				Name:    "landlock-exec",
				Group:   "Sandboxing",
				Short:   "Execute a command under a landlock filesystem policy",
				Usage:   "tillr-gate landlock-exec --policy FILE -- <cmd> [args...]",
				Example: "tillr-gate landlock-exec --help",
			},
			{
				Name:    "gocache-overlay",
				Group:   "Sandboxing",
				Short:   "Run a command with a copy-on-write Go build cache overlay",
				Usage:   "tillr-gate gocache-overlay [flags] -- <cmd> [args...]",
				Example: "tillr-gate gocache-overlay --help",
			},
		},
	}
}

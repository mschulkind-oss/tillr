package loop

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrLoopSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-loop",
		Version:              buildstamp.Read().String(),
		Description:          "Git-landing definition hook adapter for gate, land, verdict, and revision checks",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "gate",
				Group:   "Candidate Hooks",
				Short:   "Gate a candidate against repository checks",
				Usage:   "tillr-loop gate [--registry DIR] [--gate-program CMD] --item ID --run ID --worktree DIR --base SHA --head SHA [flags]",
				Example: "tillr-loop gate --item item-1 --run run-1 --worktree . --base main --head HEAD",
			},
			{
				Name:    "land",
				Group:   "Candidate Hooks",
				Short:   "Land a judged candidate onto the trunk",
				Usage:   "tillr-loop land [--observed-trunk SHA] [--base-ref REF] [--message-from SHA] [--kind final|early] --item ID --run ID --worktree DIR --base SHA --head SHA [flags]",
				Example: "tillr-loop land --item item-1 --run run-1 --worktree . --base main --head HEAD --kind final",
			},
			{
				Name:    "verdict",
				Group:   "Candidate Hooks",
				Short:   "Record a gate verdict for a candidate",
				Usage:   "tillr-loop verdict --verdict (pass|pass-inherited|fail) --item ID --run ID --worktree DIR --base SHA --head SHA [flags]",
				Example: "tillr-loop verdict --verdict pass --item item-1 --run run-1 --worktree . --base main --head HEAD",
			},
			{
				Name:    "fixer-gate",
				Group:   "Revision Hooks",
				Short:   "Run a single named check on a candidate",
				Usage:   "tillr-loop fixer-gate --only CHECK --item ID --run ID --worktree DIR --base SHA --head SHA [flags]",
				Example: "tillr-loop fixer-gate --only go-test-tillr --item item-1 --run run-1 --worktree . --base main --head HEAD",
			},
			{
				Name:    "replay",
				Group:   "Revision Hooks",
				Short:   "Replay a single failing check",
				Usage:   "tillr-loop replay --only CHECK [--check-argv]",
				Example: "tillr-loop replay --only go-test-tillr",
			},
			{
				Name:    "rolling",
				Group:   "Revision Hooks",
				Short:   "Run rolling checks since a commit or across all",
				Usage:   "tillr-loop rolling (--since SHA | --all) [--check-argv]",
				Example: "tillr-loop rolling --since HEAD~1",
			},
			{
				Name:    "describe",
				Group:   "Diagnostics",
				Short:   "Print hook capabilities without running anything",
				Usage:   "tillr-loop describe [--check-argv]",
				Example: "tillr-loop describe",
			},
			{
				Name:    "self-check",
				Group:   "Diagnostics",
				Short:   "Print composed steps for a candidate without running anything",
				Usage:   "tillr-loop self-check --item ID --run ID --worktree DIR --base SHA --head SHA [flags]",
				Example: "tillr-loop self-check --item item-1 --run run-1 --worktree . --base main --head HEAD",
			},
		},
	}
}

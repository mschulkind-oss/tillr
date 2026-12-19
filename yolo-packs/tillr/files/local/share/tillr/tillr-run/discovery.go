package main

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrRunSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-run",
		Version:              buildstamp.Read().String(),
		Description:          "Execute run requests, manage run leases and walls, and inspect run state",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "exec",
				Group:   "Run",
				Short:   "Execute one run.request to a terminal run.record",
				Usage:   "tillr-run exec --store PATH --lane-root DIR --input FILE [--resume] [--now RFC3339] [--backends-dir DIR] [--max-idle-timeout DURATION]",
				Example: "tillr-run exec --store .tillr/state.db --lane-root .tillr/lanes --input req.json",
			},
			{
				Name:    "wall",
				Group:   "Run",
				Short:   "Run a command under a wall-clock deadline and process-group kill",
				Usage:   "tillr-run wall --seconds N [--grace-seconds N] -- <cmd> [args...]",
				Example: "tillr-run wall --seconds 60 -- go test ./...",
			},
			{
				Name:    "pause",
				Group:   "Run",
				Short:   "Record a cooperative pause request for a live run",
				Usage:   "tillr-run pause --store PATH --run ID [--pause-timeout-seconds N]",
				Example: "tillr-run pause --store .tillr/state.db --run run-123",
			},
			{
				Name:    "request",
				Group:   "Run",
				Short:   "Build a run.request record for an item",
				Usage:   "tillr-run request --store PATH --item ID [--seat SEAT] [--backend NAME] [--lane-root DIR]",
				Example: "tillr-run request --store .tillr/state.db --item item-1",
			},
			{
				Name:    "lanes",
				Group:   "Inspect",
				Short:   "List lane directories and lease state from the store",
				Usage:   "tillr-run lanes --store PATH",
				Example: "tillr-run lanes --store .tillr/state.db",
			},
			{
				Name:    "status",
				Group:   "Inspect",
				Short:   "Show the current run record and status for a run or lane",
				Usage:   "tillr-run status --store PATH [--run ID | --lane NAME]",
				Example: "tillr-run status --store .tillr/state.db --run run-123",
			},
			{
				Name:    "release",
				Group:   "Run",
				Short:   "Release a leased lane in the store",
				Usage:   "tillr-run release --store PATH --lane NAME",
				Example: "tillr-run release --store .tillr/state.db --lane slot-1",
			},
			{
				Name:    "lane-rebase",
				Group:   "Run",
				Short:   "Rebase a lane worktree onto a target commit and advance its recorded base",
				Usage:   "tillr-run lane-rebase --store PATH --lane NAME --target SHA [--reconcile]",
				Example: "tillr-run lane-rebase --store .tillr/state.db --lane slot-1 --target HEAD",
			},
			{
				Name:    "mark-copied-usage",
				Group:   "Usage",
				Short:   "Record that usage has been copied for a run",
				Usage:   "tillr-run mark-copied-usage --store PATH --run ID",
				Example: "tillr-run mark-copied-usage --store .tillr/state.db --run run-123",
			},
			{
				Name:    "copied-usage",
				Group:   "Usage",
				Short:   "Read copied usage state from the store",
				Usage:   "tillr-run copied-usage --store PATH --run ID",
				Example: "tillr-run copied-usage --store .tillr/state.db --run run-123",
			},
			{
				Name:    "claude-landing",
				Group:   "Backends",
				Short:   "Translate Claude stream-json events and handle landing calls",
				Usage:   "tillr-run claude-landing [flags]",
				Example: "tillr-run claude-landing --help",
			},
			{
				Name:    "claude-quota",
				Group:   "Backends",
				Short:   "Inspect Claude quota reset state",
				Usage:   "tillr-run claude-quota [flags]",
				Example: "tillr-run claude-quota --help",
			},
			{
				Name:    "pi-stop-at-gap",
				Group:   "Backends",
				Short:   "Watch for a pause request and stop a Pi session at a turn gap",
				Usage:   "tillr-run pi-stop-at-gap [flags]",
				Example: "tillr-run pi-stop-at-gap --help",
			},
			{
				Name:    "pi-compact",
				Group:   "Backends",
				Short:   "Compact a Pi session transcript",
				Usage:   "tillr-run pi-compact [flags]",
				Example: "tillr-run pi-compact --help",
			},
			{
				Name:    "pi-landing-call-held",
				Group:   "Backends",
				Short:   "Check whether a Pi landing call is held",
				Usage:   "tillr-run pi-landing-call-held [flags]",
				Example: "tillr-run pi-landing-call-held --help",
			},
			{
				Name:    "migrate-agy-home",
				Group:   "Backends",
				Short:   "Idempotently migrate tillr agy worker sessions into the isolated XDG agy home",
				Usage:   "tillr-run migrate-agy-home [--source DIR] [--dest DIR] [--dry-run] [--force] [--json]",
				Example: "tillr-run migrate-agy-home --dry-run --json",
			},
			{
				Name:    "extract-report",
				Group:   "Backends",
				Short:   "Extract a normalized run report from backend output",
				Usage:   "tillr-run extract-report [flags]",
				Example: "tillr-run extract-report --help",
			},
			{
				Name:    "probe-check",
				Group:   "Run",
				Short:   "Run a readiness probe check command",
				Usage:   "tillr-run probe-check [flags]",
				Example: "tillr-run probe-check --help",
			},
			{
				Name:    "offer-check",
				Group:   "Run",
				Short:   "Check whether a run candidate can be offered",
				Usage:   "tillr-run offer-check [flags]",
				Example: "tillr-run offer-check --help",
			},
			{
				Name:    "native-agent",
				Group:   "Backends",
				Short:   "Run the native agent backend",
				Usage:   "tillr-run native-agent [flags]",
				Example: "tillr-run native-agent --help",
			},
		},
	}
}

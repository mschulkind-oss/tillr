package main

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrWatchSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-watch",
		Version:              buildstamp.Read().String(),
		Description:          "Observe tillr events and report alert episodes without applying remedies",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "eval",
				Group:   "Evaluate",
				Short:   "Evaluate watch rules once against a store or state file",
				Usage:   "tillr-watch eval --once (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]",
				Example: "tillr-watch eval --once --store .tillr/state.db",
			},
			{
				Name:    "status",
				Group:   "Evaluate",
				Short:   "Show current alerts and unsettled episodes",
				Usage:   "tillr-watch status (--store PATH | --state PATH) [--unsettled] [--include-resolved] [--recent DUR] [--json]",
				Example: "tillr-watch status --store .tillr/state.db --unsettled",
			},
			{
				Name:    "wait",
				Group:   "Subscribe",
				Short:   "Block until a notice arrives, then print it",
				Usage:   "tillr-watch wait (--store PATH | --state PATH) [--timeout DUR | --follow] [--owner ID]",
				Example: "tillr-watch wait --store .tillr/state.db --timeout 10m",
			},
			{
				Name:    "daemon",
				Group:   "Subscribe",
				Short:   "Run the background watch evaluation daemon",
				Usage:   "tillr-watch daemon (--store PATH | --state PATH) [--rules DIR] [--root DIR] [--no-shipped-rules]",
				Example: "tillr-watch daemon --store .tillr/state.db",
			},
			{
				Name:    "subscribe",
				Group:   "Subscribe",
				Short:   "Subscribe to alert notices for a consumer",
				Usage:   "tillr-watch subscribe (--store PATH | --state PATH) --consumer ID [--once] [--timeout DUR]",
				Example: "tillr-watch subscribe --store .tillr/state.db --consumer whale --once",
			},
			{
				Name:    "seen",
				Group:   "Subscribe",
				Short:   "Confirm delivery of notices through a sequence cursor",
				Usage:   "tillr-watch seen (--store PATH | --state PATH) --through SEQ [--owner ID]",
				Example: "tillr-watch seen --store .tillr/state.db --through 42",
			},
			{
				Name:    "ack",
				Group:   "Episodes",
				Short:   "Acknowledge an alert episode",
				Usage:   "tillr-watch ack ID (--store PATH | --state PATH) --by ACTOR [--note TEXT]",
				Example: "tillr-watch ack ALERT_ID --store .tillr/state.db --by whale --note \"looking\"",
			},
			{
				Name:    "investigate",
				Group:   "Episodes",
				Short:   "Record an investigation finding on an alert episode",
				Usage:   "tillr-watch investigate ID (--store PATH | --state PATH) --by ACTOR --cause TEXT --evidence TEXT",
				Example: "tillr-watch investigate ALERT_ID --store .tillr/state.db --by whale --cause \"...\" --evidence \"...\"",
			},
			{
				Name:    "settle",
				Group:   "Episodes",
				Short:   "Close an alert episode with an outcome",
				Usage:   "tillr-watch settle ID (--store PATH | --state PATH) --by ACTOR --outcome KIND [flags]",
				Example: "tillr-watch settle ALERT_ID --store .tillr/state.db --by whale --outcome no-change --cause \"...\" --evidence \"...\"",
			},
			{
				Name:    "claim-triage",
				Group:   "Triage",
				Short:   "Claim an alert episode for a triage run",
				Usage:   "tillr-watch claim-triage ID --run RUN_ID --store PATH",
				Example: "tillr-watch claim-triage ALERT_ID --run run-123 --store .tillr/state.db",
			},
			{
				Name:    "record-triage",
				Group:   "Triage",
				Short:   "Record the outcome of a triage run",
				Usage:   "tillr-watch record-triage ID --run RUN_ID --outcome (filed|linked|escalated) --finding TEXT --store PATH",
				Example: "tillr-watch record-triage ALERT_ID --run run-123 --outcome filed --finding \"...\" --item item-1 --store .tillr/state.db",
			},
			{
				Name:    "silence",
				Group:   "Rules & Silences",
				Short:   "Mute a rule or alert episode, list silences, or lift one",
				Usage:   "tillr-watch silence (ID | --rule ID | list | lift SILENCE_ID) [flags]",
				Example: "tillr-watch silence list --store .tillr/state.db",
			},
			{
				Name:    "rule",
				Group:   "Rules & Silences",
				Short:   "List, show, add, tune, reset, or export watch rules",
				Usage:   "tillr-watch rule (list|show|add|tune|reset|export) [flags]",
				Example: "tillr-watch rule list --store .tillr/state.db",
			},
			{
				Name:    "add",
				Group:   "Ad-hoc Watches",
				Short:   "Add an ad-hoc watch in a standalone --state file",
				Usage:   "tillr-watch add --state PATH (--jsonl PATH | --log PATH | --git-repo DIR | --pid N | --pid-file PATH | --lock-file PATH) [flags]",
				Example: "tillr-watch add --state watch.db --pid 1234",
			},
			{
				Name:    "list",
				Group:   "Ad-hoc Watches",
				Short:   "List ad-hoc watches in a standalone --state file",
				Usage:   "tillr-watch list --state PATH [--all] [--json]",
				Example: "tillr-watch list --state watch.db --json",
			},
			{
				Name:    "edit",
				Group:   "Ad-hoc Watches",
				Short:   "Edit an ad-hoc watch in a standalone --state file",
				Usage:   "tillr-watch edit ID --state PATH [flags]",
				Example: "tillr-watch edit watch-1 --state watch.db --note \"updated\"",
			},
			{
				Name:    "drop",
				Group:   "Ad-hoc Watches",
				Short:   "Remove an ad-hoc watch from a standalone --state file",
				Usage:   "tillr-watch drop ID --state PATH",
				Example: "tillr-watch drop watch-1 --state watch.db",
			},
			{
				Name:    "lint",
				Group:   "Rules & Silences",
				Short:   "Lint watch rules and repository workflow/policy references",
				Usage:   "tillr-watch lint [<repo-or-dir>] [--charter PATH] [--workflows PATH] [--policy PATH] [--rules PATH]",
				Example: "tillr-watch lint .",
			},
		},
	}
}

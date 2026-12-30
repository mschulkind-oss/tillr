package main

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

// discoveryMetaRequested reports whether args name a discovery meta-command (`__schema`
// or `__docs`), the only invocations that answer from the schema.
func discoveryMetaRequested(args []string) bool {
	return len(args) > 0 && (args[0] == discovery.MetaSchema || args[0] == discovery.MetaDocs)
}

func tillrViewSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-view",
		Version:              buildstamp.Read().String(),
		Description:          "Render tillr board status, events, lanes, runs, and observatory UI",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "status",
				Group:   "Board",
				Short:   "Render board or item status from a store or record stream",
				Usage:   "tillr-view status --store PATH [--item ID] [--json | --text]",
				Example: "tillr-view status --store .tillr/state.db --text",
			},
			{
				Name:    "statusline",
				Group:   "Board",
				Short:   "Render a compact one-line status summary",
				Usage:   "tillr-view statusline --store PATH [--json | --ansi] [--width N]",
				Example: "tillr-view statusline --store .tillr/state.db --ansi --width 80",
			},
			{
				Name:    "events",
				Group:   "History",
				Short:   "Stream or list recorded store events",
				Usage:   "tillr-view events --store PATH [--since SEQ] [--limit N | --tail N]",
				Example: "tillr-view events --store .tillr/state.db --limit 20",
			},
			{
				Name:    "statemap-snapshot",
				Group:   "History",
				Short:   "Export read-only item observations for the statemap atlas",
				Usage:   "tillr-view statemap-snapshot [--root DIR] --store PATH",
				Example: "tillr-view statemap-snapshot --root . --store .tillr/state.db > snapshot.json",
			},
			{
				Name:    "heavy-misses",
				Group:   "History",
				Short:   "List heavy-gate miss records from the store",
				Usage:   "tillr-view heavy-misses --store PATH",
				Example: "tillr-view heavy-misses --store .tillr/state.db",
			},
			{
				Name:    "waiting",
				Group:   "Board",
				Short:   "Show items currently waiting and why",
				Usage:   "tillr-view waiting --store PATH [--json | --text]",
				Example: "tillr-view waiting --store .tillr/state.db --text",
			},
			{
				Name:    "alarms",
				Group:   "Board",
				Short:   "Report active board alarms",
				Usage:   "tillr-view alarms --store PATH [--json | --text]",
				Example: "tillr-view alarms --store .tillr/state.db",
			},
			{
				Name:    "alerts",
				Group:   "Board",
				Short:   "Show alert episodes from the store",
				Usage:   "tillr-view alerts --store PATH [--json | --text]",
				Example: "tillr-view alerts --store .tillr/state.db",
			},
			{
				Name:    "audits",
				Group:   "History",
				Short:   "Show recorded audit summaries",
				Usage:   "tillr-view audits --store PATH",
				Example: "tillr-view audits --store .tillr/state.db",
			},
			{
				Name:    "passes",
				Group:   "History",
				Short:   "Show pass and gate verdict records",
				Usage:   "tillr-view passes --store PATH [--item ID]",
				Example: "tillr-view passes --store .tillr/state.db",
			},
			{
				Name:    "lanes",
				Group:   "Lanes & Runs",
				Short:   "Show lane leases and active lane state",
				Usage:   "tillr-view lanes --store PATH",
				Example: "tillr-view lanes --store .tillr/state.db",
			},
			{
				Name:    "running",
				Group:   "Lanes & Runs",
				Short:   "Show currently running dispatches",
				Usage:   "tillr-view running --store PATH",
				Example: "tillr-view running --store .tillr/state.db",
			},
			{
				Name:    "run",
				Group:   "Lanes & Runs",
				Short:   "Show one run's details",
				Usage:   "tillr-view run --store PATH --run ID",
				Example: "tillr-view run --store .tillr/state.db --run run-123",
			},
			{
				Name:    "trace",
				Group:   "Lanes & Runs",
				Short:   "Show a run's execution trace",
				Usage:   "tillr-view trace --store PATH --run ID",
				Example: "tillr-view trace --store .tillr/state.db --run run-123",
			},
			{
				Name:    "serve",
				Group:   "Server",
				Short:   "Serve the observatory HTTP/WebSocket UI",
				Usage:   "tillr-view serve --store PATH [--listen ADDR] [--write]",
				Example: "tillr-view serve --store .tillr/state.db --listen 127.0.0.1:8080",
			},
			{
				Name:    "restart",
				Group:   "Server",
				Short:   "Request a running tillr-view server to restart",
				Usage:   "tillr-view restart --store PATH",
				Example: "tillr-view restart --store .tillr/state.db",
			},
			{
				Name:    "perf-log",
				Group:   "History",
				Short:   "Read performance log entries",
				Usage:   "tillr-view perf-log --store PATH",
				Example: "tillr-view perf-log --store .tillr/state.db",
			},
			{
				Name:    "efficiency",
				Group:   "History",
				Short:   "Report drain efficiency over a time window",
				Usage:   "tillr-view efficiency --store PATH [--window 24h | --since RFC3339 --until RFC3339] [--bucket 1h|6h|1d] [--top N] [--json]",
				Example: "tillr-view efficiency --store .tillr/state.db --window 7d --bucket 1d",
			},
		},
	}
}

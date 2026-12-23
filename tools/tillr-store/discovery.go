package main

import (
	"io"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrStoreSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-store",
		Version:              buildstamp.Read().String(),
		Description:          "Create, verify, and inspect a tillr SQLite store",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{Name: "init", Group: "Setup", Short: "Create a store and initialize its schema", Usage: "tillr-store init --store PATH", Example: "tillr-store init --store .tillr/state.db"},
			{Name: "charter", Group: "Setup", Short: "Inspect or replace the store charter", Usage: "tillr-store charter --store PATH [--set FILE]", Example: "tillr-store charter --store .tillr/state.db"},
			{Name: "definition", Group: "Setup", Short: "Compatibility alias for charter", Usage: "tillr-store definition --store PATH [--set FILE]", Example: "tillr-store definition --store .tillr/state.db"},
			{Name: "seed", Group: "Setup", Short: "Import a record bundle into a fixture store", Usage: "tillr-store seed --store PATH [flags]", Example: "tillr-store seed --store .tillr/state.db"},
			{Name: "check", Group: "Inspection", Short: "Verify store invariants and report counts and WAL size", Usage: "tillr-store check --store PATH", Example: "tillr-store check --store .tillr/state.db"},
			{Name: "recover", Group: "Maintenance", Short: "Recover a store", Usage: "tillr-store recover --store PATH [flags]", Example: "tillr-store recover --store .tillr/state.db"},
			{Name: "checkpoint", Group: "Maintenance", Short: "Flush the SQLite WAL into the database file", Usage: "tillr-store checkpoint --store PATH", Example: "tillr-store checkpoint --store .tillr/state.db"},
			{Name: "compact", Group: "Maintenance", Short: "Compact a store", Usage: "tillr-store compact --store PATH [flags]", Example: "tillr-store compact --store .tillr/state.db"},
			{Name: "adjudicate", Group: "Maintenance", Short: "Adjudicate a store record", Usage: "tillr-store adjudicate --store PATH [flags]", Example: "tillr-store adjudicate --store .tillr/state.db"},
			{Name: "inventory", Group: "Inspection", Short: "Summarize store files, tables, and refs read-only", Usage: "tillr-store inventory --store PATH", Example: "tillr-store inventory --store .tillr/state.db"},
			{Name: "events", Group: "Inspection", Short: "Export raw event envelopes from a cursor", Usage: "tillr-store events --store PATH --since N [--output FILE]", Example: "tillr-store events --store .tillr/state.db --since 0"},
			{Name: "trials", Group: "Maintenance", Short: "Run store trials", Usage: "tillr-store trials [flags]", Example: "tillr-store trials --help"},
		},
	}
}

// tillrStoreDiscovery answers `__schema` and `docs` before any face runs, with no store or
// filesystem access. handled is false for every other invocation.
func tillrStoreDiscovery(args []string, stdout, stderr io.Writer) (handled bool, code int) {
	return discovery.HandleMeta(args, stdout, stderr, tillrStoreSchema)
}

package main

import (
	"io"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrAuditSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-audit",
		Version:              buildstamp.Read().String(),
		Description:          "Enforce audit loop checkpoints and run audit loops",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{Name: "start", Group: "Audit", Short: "Open an audit cycle for a loop", Usage: "tillr-audit start --store PATH --loop ID [flags]", Example: "tillr-audit start --store .tillr/state.db --loop bug-class-audit"},
			{Name: "record", Group: "Audit", Short: "Record evidence on a cycle", Usage: "tillr-audit record --store PATH --cycle ID --kind KIND --payload JSON", Example: "tillr-audit record --store .tillr/state.db --cycle c1 --kind note --payload '{}'"},
			{Name: "verify", Group: "Audit", Short: "Verify a cycle has its required evidence", Usage: "tillr-audit verify --store PATH --cycle ID", Example: "tillr-audit verify --store .tillr/state.db --cycle c1"},
			{Name: "close", Group: "Audit", Short: "Close a verified cycle", Usage: "tillr-audit close --store PATH --cycle ID --by ACTOR", Example: "tillr-audit close --store .tillr/state.db --cycle c1 --by whale"},
			{Name: "list", Group: "Inspection", Short: "List audit cycles", Usage: "tillr-audit list --store PATH [--loop ID] [--limit N]", Example: "tillr-audit list --store .tillr/state.db"},
			{Name: "audit-bugs", Group: "Loops", Short: "Run the bug-class audit loop", Usage: "tillr-audit audit-bugs --store PATH [flags]", Example: "tillr-audit audit-bugs --store .tillr/state.db"},
			{Name: "deep-dive", Group: "Loops", Short: "Run the deep-dive audit loop", Usage: "tillr-audit deep-dive --store PATH [flags]", Example: "tillr-audit deep-dive --store .tillr/state.db"},
			{Name: "statemap-drift", Group: "Loops", Short: "Run the statemap drift audit loop", Usage: "tillr-audit statemap-drift --store PATH [flags]", Example: "tillr-audit statemap-drift --store .tillr/state.db"},
			{Name: "slow-check", Group: "Loops", Short: "Audit slow checks", Usage: "tillr-audit slow-check --store PATH [flags]", Example: "tillr-audit slow-check --store .tillr/state.db"},
			{Name: "doc-drift", Group: "Loops", Short: "Audit documentation drift", Usage: "tillr-audit doc-drift --store PATH [flags]", Example: "tillr-audit doc-drift --store .tillr/state.db"},
		},
	}
}

// tillrAuditDiscovery answers `__schema` and `docs` before any face runs, with no store or
// filesystem access. handled is false for every other invocation.
func tillrAuditDiscovery(args []string, stdout, stderr io.Writer) (handled bool, code int) {
	if handled, code := discovery.HandleSchema(args, stdout, stderr, tillrAuditSchema()); handled {
		return true, code
	}
	return discovery.HandleDocs(args, stdout, stderr, tillrAuditSchema())
}

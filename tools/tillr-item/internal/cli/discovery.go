package cli

import (
	"io"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrItemSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-item",
		Version:              buildstamp.Read().String(),
		Description:          "Create and read work items and their records in a tillr store",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{Name: "apply", Group: "Items", Short: "Run the apply face", Usage: "tillr-item apply --store PATH [flags]", Example: "tillr-item apply --help"},
			{Name: "rank", Group: "Items", Short: "Run the rank face", Usage: "tillr-item rank [<id>] --store PATH [flags]", Example: "tillr-item rank --help"},
			{Name: "dep", Group: "Items", Short: "Run the dep face", Usage: "tillr-item dep [<id>] --store PATH [flags]", Example: "tillr-item dep --help"},
			{Name: "schedule", Group: "Items", Short: "Run the schedule face", Usage: "tillr-item schedule [<id>] --store PATH [flags]", Example: "tillr-item schedule --help"},
			{Name: "wait-question", Group: "Items", Short: "Run the wait-question face", Usage: "tillr-item wait-question [<id>] --store PATH [flags]", Example: "tillr-item wait-question --help"},
			{Name: "wait-condition", Group: "Items", Short: "Run the wait-condition face", Usage: "tillr-item wait-condition [<id>...] --store PATH [flags]", Example: "tillr-item wait-condition --help"},
			{Name: "answer-condition", Group: "Items", Short: "Run the answer-condition face", Usage: "tillr-item answer-condition --store PATH [flags]", Example: "tillr-item answer-condition --help"},
			{Name: "triage-condition", Group: "Items", Short: "Run the triage-condition face", Usage: "tillr-item triage-condition --store PATH --condition KEY (--confirm | --rename-to TARGET) --by WHO --why REASON", Example: "tillr-item triage-condition --help"},
			{Name: "sync", Group: "Items", Short: "Run the sync face", Usage: "tillr-item sync --store PATH [flags]", Example: "tillr-item sync --help"},
			{Name: "stamp-audit", Group: "Items", Short: "Run the stamp-audit face", Usage: "tillr-item stamp-audit --store PATH [flags]", Example: "tillr-item stamp-audit --help"},
			{Name: "reconcile", Group: "Items", Short: "Run the reconcile face", Usage: "tillr-item reconcile --store PATH [flags]", Example: "tillr-item reconcile --help"},
			{Name: "comments", Group: "Items", Short: "Run the comments face", Usage: "tillr-item comments --store PATH [flags]", Example: "tillr-item comments --help"},
			{Name: "comment", Group: "Items", Short: "Run the comment face", Usage: "tillr-item comment --store PATH [flags]", Example: "tillr-item comment --help"},
			{Name: "list", Group: "Items", Short: "Run the list face", Usage: "tillr-item list --store PATH [flags]", Example: "tillr-item list --help"},
			{Name: "show", Group: "Items", Short: "Run the show face", Usage: "tillr-item show [<id>] --store PATH [flags]", Example: "tillr-item show --help"},
			{Name: "state", Group: "Items", Short: "Run the state face", Usage: "tillr-item state [<id>] --store PATH [flags]", Example: "tillr-item state --help"},
			{Name: "place", Group: "Items", Short: "Run the place face", Usage: "tillr-item place [<id>] --store PATH [flags]", Example: "tillr-item place --help"},
			{Name: "idea", Group: "Items", Short: "Run the idea face", Usage: "tillr-item idea --store PATH [flags]", Example: "tillr-item idea --help"},
			{Name: "doc-triage", Group: "Items", Short: "Run the doc-triage face", Usage: "tillr-item doc-triage --store PATH [flags]", Example: "tillr-item doc-triage --help"},
			{Name: "request", Group: "Items", Short: "Run the request face", Usage: "tillr-item request --store PATH --title TITLE [--body TEXT | --body-file PATH] [flags]", Example: "tillr-item request --help"},
			{Name: "edit", Group: "Items", Short: "Run the edit face", Usage: "tillr-item edit --store PATH [flags]", Example: "tillr-item edit --help"},
			{Name: "close", Group: "Items", Short: "Run the close face", Usage: "tillr-item close [<id>] --store PATH [flags]", Example: "tillr-item close --help"},
			{Name: "reopen", Group: "Items", Short: "Run the reopen face", Usage: "tillr-item reopen [<id>] --store PATH [flags]", Example: "tillr-item reopen --help"},
			{Name: "supersede", Group: "Items", Short: "Replace one frozen criterion of an item", Usage: "tillr-item supersede [<id>] --store PATH [flags]", Example: "tillr-item supersede --help"},
			{Name: "class", Group: "Items", Short: "Run the class face", Usage: "tillr-item class [<id>] --store PATH [flags]", Example: "tillr-item class --help"},
			{Name: "decision", Group: "Items", Short: "Run the decision face", Usage: "tillr-item decision --store PATH [flags]", Example: "tillr-item decision --help"},
			{Name: "mail", Group: "Items", Short: "Run the mail face", Usage: "tillr-item mail --store PATH [flags]", Example: "tillr-item mail --help"},
			{Name: "verdict", Group: "Items", Short: "Run the verdict face", Usage: "tillr-item verdict --store PATH [flags]", Example: "tillr-item verdict --help"},
			{Name: "judge", Group: "Items", Short: "Run the judge face", Usage: "tillr-item judge --store PATH [flags]", Example: "tillr-item judge --help"},
			{Name: "amend-call", Group: "Items", Short: "Run the amend-call face", Usage: "tillr-item amend-call --store PATH [flags]", Example: "tillr-item amend-call --help"},
			{Name: "release-deferred", Group: "Items", Short: "Run the release-deferred face", Usage: "tillr-item release-deferred --store PATH [flags]", Example: "tillr-item release-deferred --help"},
			{Name: "outside-work", Group: "Items", Short: "Run the outside-work face", Usage: "tillr-item outside-work --store PATH [flags]", Example: "tillr-item outside-work --help"},
			{Name: "export", Group: "Items", Short: "Run the export face", Usage: "tillr-item export --store PATH [flags]", Example: "tillr-item export --help"},
			{Name: "import", Group: "Items", Short: "Run the import face", Usage: "tillr-item import --store PATH [flags]", Example: "tillr-item import --help"},
			{Name: "compete-select", Group: "Items", Short: "Run the compete-select face", Usage: "tillr-item compete-select --store PATH [flags]", Example: "tillr-item compete-select --help"},
		},
	}
}

// tillrItemDiscovery answers `__schema` and `docs` before any face runs, with no store or
// filesystem access. handled is false for every other invocation.
func tillrItemDiscovery(args []string, stdout, stderr io.Writer) (handled bool, code int) {
	return discovery.HandleMeta(args, stdout, stderr, tillrItemSchema)
}

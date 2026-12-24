package main

import (
	"io"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr",
		Version:              buildstamp.Read().String(),
		Description:          "Control surface that resolves tillr <noun> to tillr-<noun>",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{Name: "store", Group: "Nouns", Short: "Run tillr-store (or the built-in store)", Usage: "tillr store [args...]", Example: "tillr store --help"},
			{Name: "item", Group: "Nouns", Short: "Run tillr-item (or the built-in item)", Usage: "tillr item [args...]", Example: "tillr item --help"},
			{Name: "land", Group: "Nouns", Short: "Run tillr-land (or the built-in land)", Usage: "tillr land [args...]", Example: "tillr land --help"},
			{Name: "drain", Group: "Nouns", Short: "Run tillr-drain (or the built-in drain)", Usage: "tillr drain [args...]", Example: "tillr drain --help"},
			{Name: "run", Group: "Nouns", Short: "Run tillr-run (or the built-in run)", Usage: "tillr run [args...]", Example: "tillr run --help"},
			{Name: "gate", Group: "Nouns", Short: "Run tillr-gate (or the built-in gate)", Usage: "tillr gate [args...]", Example: "tillr gate --help"},
			{Name: "view", Group: "Nouns", Short: "Run tillr-view (or the built-in view)", Usage: "tillr view [args...]", Example: "tillr view --help"},
			{Name: "watch", Group: "Nouns", Short: "Run tillr-watch (or the built-in watch)", Usage: "tillr watch [args...]", Example: "tillr watch --help"},
			{Name: "trace", Group: "Nouns", Short: "Run tillr-trace (or the built-in trace)", Usage: "tillr trace [args...]", Example: "tillr trace --help"},
			{Name: "notify", Group: "Nouns", Short: "Run tillr-notify (or the built-in notify)", Usage: "tillr notify [args...]", Example: "tillr notify --help"},
			{Name: "doctor", Group: "Nouns", Short: "Run tillr-doctor (or the built-in doctor)", Usage: "tillr doctor [args...]", Example: "tillr doctor --help"},
			{Name: "operator", Group: "Nouns", Short: "Run tillr-operator (or the built-in operator)", Usage: "tillr operator [args...]", Example: "tillr operator --help"},
			{Name: "policy", Group: "Nouns", Short: "Run tillr-policy (or the built-in policy)", Usage: "tillr policy [args...]", Example: "tillr policy --help"},
			{Name: "escalation", Group: "Nouns", Short: "Verify escalation policy routes", Usage: "tillr escalation [args...]", Example: "tillr escalation check --json"},
			{Name: "scout", Group: "Nouns", Short: "Run read-only ad-hoc scouts on the scout seat", Usage: "tillr scout [args...]", Example: "tillr scout --help"},
			{Name: "charter", Group: "Nouns", Short: "List and inspect charter bundles", Usage: "tillr charter [list|show] [args...]", Example: "tillr charter list"},
		},
	}
}

// tillrDiscovery answers `__schema` and `docs` before any face runs, with no store or
// filesystem access. handled is false for every other invocation.
func tillrDiscovery(args []string, stdout, stderr io.Writer) (handled bool, code int) {
	return discovery.HandleMeta(args, stdout, stderr, tillrSchema)
}

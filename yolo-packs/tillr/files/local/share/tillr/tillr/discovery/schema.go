package discovery

import (
	"encoding/json"
	"io"
)

// SchemaVersion is the CLI Schema version emitted by WriteSchema.
const SchemaVersion = 1

// Command describes one subcommand in a CLI Schema v1 document.
type Command struct {
	Name    string `json:"name"`
	Group   string `json:"group,omitempty"`
	Short   string `json:"short"`
	Usage   string `json:"usage"`
	Example string `json:"example,omitempty"`
}

// Schema is a CLI Schema v1 discovery document.
type Schema struct {
	SchemaVersion        int       `json:"schemaVersion"`
	Name                 string    `json:"name"`
	Version              string    `json:"version,omitempty"`
	Description          string    `json:"description"`
	ReservedMetaCommands []string  `json:"reservedMetaCommands,omitempty"`
	Commands             []Command `json:"commands"`
}

// WriteSchema writes s as indented CLI Schema v1 JSON to w with no HTML escaping
// and no ANSI escape sequences.
func WriteSchema(w io.Writer, s Schema) error {
	if s.SchemaVersion == 0 {
		s.SchemaVersion = SchemaVersion
	}
	if s.Version == "" {
		s.Version = "dev"
	}
	if len(s.ReservedMetaCommands) == 0 {
		s.ReservedMetaCommands = []string{"__schema"}
	}
	if s.Commands == nil {
		s.Commands = []Command{}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// MetaSchema is the reserved meta-command that prints the CLI Schema.
const MetaSchema = "__schema"

// HandleSchema serves `<tool> __schema`. When args (the arguments after the
// program name) start with MetaSchema it writes s to stdout and returns
// handled=true with the process exit code (0 on success, 1 on a write error,
// with the error text on stderr). Otherwise it does nothing and returns
// handled=false, so callers can run it first thing in main without side effects.
func HandleSchema(args []string, stdout, stderr io.Writer, s Schema) (handled bool, code int) {
	if len(args) == 0 || args[0] != MetaSchema {
		return false, 0
	}
	if err := WriteSchema(stdout, s); err != nil {
		_, _ = io.WriteString(stderr, "error: "+err.Error()+"\n")
		return true, 1
	}
	return true, 0
}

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

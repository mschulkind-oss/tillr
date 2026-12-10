package discovery

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteSchemaDefaultsAndValidJSON(t *testing.T) {
	var buf bytes.Buffer
	err := WriteSchema(&buf, Schema{
		Name:        "example",
		Description: "Example CLI",
		Commands: []Command{
			{
				Name:    "run",
				Group:   "Core",
				Short:   "Run something",
				Usage:   "example run <target>",
				Example: "example run foo",
			},
		},
	})
	if err != nil {
		t.Fatalf("WriteSchema error: %v", err)
	}

	raw := buf.String()
	if strings.Contains(raw, "\x1b") {
		t.Fatalf("WriteSchema output contains ANSI escape sequence: %q", raw)
	}
	if strings.Contains(raw, `\u003c`) || strings.Contains(raw, `\u003e`) {
		t.Fatalf("WriteSchema should not HTML-escape angle brackets: %s", raw)
	}

	var decoded Schema
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, raw)
	}
	if decoded.SchemaVersion != SchemaVersion {
		t.Fatalf("schemaVersion = %d, want %d", decoded.SchemaVersion, SchemaVersion)
	}
	if decoded.Name != "example" {
		t.Fatalf("name = %q, want %q", decoded.Name, "example")
	}
	if decoded.Version == "" {
		t.Fatal("version must default to non-empty")
	}
	if len(decoded.ReservedMetaCommands) != 1 || decoded.ReservedMetaCommands[0] != "__schema" {
		t.Fatalf("reservedMetaCommands = %v, want [__schema]", decoded.ReservedMetaCommands)
	}
	if len(decoded.Commands) != 1 || decoded.Commands[0].Name != "run" {
		t.Fatalf("commands = %+v, want 1 command 'run'", decoded.Commands)
	}
}

func TestWriteSchemaEmptyCommandsIsArray(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSchema(&buf, Schema{Name: "empty", Description: "Empty"}); err != nil {
		t.Fatalf("WriteSchema error: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	cmds, ok := m["commands"].([]any)
	if !ok {
		t.Fatalf("commands = %T (%v), want JSON array []", m["commands"], m["commands"])
	}
	if len(cmds) != 0 {
		t.Fatalf("len(commands) = %d, want 0", len(cmds))
	}
}

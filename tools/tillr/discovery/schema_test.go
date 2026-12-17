package discovery

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestWriteSchemaDefaultsAndValidJSON(t *testing.T) {
	var buf bytes.Buffer
	err := WriteSchema(&buf, Schema{
		Name:        "example",
		Description: "Example <CLI>",
		Commands:    []Command{{Name: "run", Group: "Core", Short: "Run", Usage: "example run <target>"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := buf.String()
	if strings.Contains(raw, "\x1b") {
		t.Fatalf("ANSI escape in output: %q", raw)
	}
	if strings.Contains(raw, "\\"+"u003c") {
		t.Fatalf("HTML-escaped output: %s", raw)
	}
	var d Schema
	if err := json.Unmarshal(buf.Bytes(), &d); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if d.SchemaVersion != 1 || d.Name != "example" || d.Description == "" || d.Version == "" {
		t.Fatalf("bad document: %+v", d)
	}
	if len(d.ReservedMetaCommands) != 1 || d.ReservedMetaCommands[0] != "__schema" {
		t.Fatalf("reservedMetaCommands = %v", d.ReservedMetaCommands)
	}
	if len(d.Commands) != 1 || d.Commands[0].Name != "run" {
		t.Fatalf("commands = %+v", d.Commands)
	}
}

func TestWriteSchemaEmptyCommandsIsArray(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteSchema(&buf, Schema{Name: "e", Description: "E"}); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if c, ok := m["commands"].([]any); !ok || len(c) != 0 {
		t.Fatalf("commands = %v, want []", m["commands"])
	}
}

func TestHandleSchemaExitAndOutput(t *testing.T) {
	var out, errb bytes.Buffer
	handled, code := HandleSchema([]string{"__schema"}, &out, &errb, Schema{Name: "x", Description: "X"})
	if !handled || code != 0 || errb.Len() != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("handled=%v code=%d stderr=%q", handled, code, errb.String())
	}
}

func TestHandleSchemaIgnoresOtherArgs(t *testing.T) {
	for _, args := range [][]string{nil, {"status"}, {"x", "__schema"}} {
		var out, errb bytes.Buffer
		handled, code := HandleSchema(args, &out, &errb, Schema{Name: "x"})
		if handled || code != 0 || out.Len() != 0 || errb.Len() != 0 {
			t.Fatalf("args %v: handled=%v code=%d", args, handled, code)
		}
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestHandleSchemaWriteErrorExitsOne(t *testing.T) {
	var errb bytes.Buffer
	handled, code := HandleSchema([]string{"__schema"}, failWriter{}, &errb, Schema{Name: "x"})
	if !handled || code != 1 || !strings.Contains(errb.String(), "error:") {
		t.Fatalf("handled=%v code=%d stderr=%q", handled, code, errb.String())
	}
}

func TestHandleSchemaHasNoFilesystemSideEffects(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	var out, errb bytes.Buffer
	HandleSchema([]string{"__schema"}, &out, &errb, Schema{Name: "x", Description: "X"})
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("side effects: %v %v", entries, err)
	}
}

func TestHandleMetaBuildsSchemaLazilyOnce(t *testing.T) {
	for _, args := range [][]string{nil, {"status"}, {"--help"}, {"status", "__schema"}} {
		calls := 0
		var out, errb bytes.Buffer
		handled, code := HandleMeta(args, &out, &errb, func() Schema {
			calls++
			return Schema{Name: "x", Description: "X"}
		})
		if handled || code != 0 || calls != 0 {
			t.Fatalf("args %v: handled=%v code=%d calls=%d, want false/0/0", args, handled, code, calls)
		}
	}

	for _, args := range [][]string{{"__schema"}, {"docs"}} {
		calls := 0
		var out, errb bytes.Buffer
		handled, code := HandleMeta(args, &out, &errb, func() Schema {
			calls++
			return Schema{Name: "x", Description: "X"}
		})
		if !handled || code != 0 || calls != 1 {
			t.Fatalf("args %v: handled=%v code=%d calls=%d, want true/0/1", args, handled, code, calls)
		}
	}
}

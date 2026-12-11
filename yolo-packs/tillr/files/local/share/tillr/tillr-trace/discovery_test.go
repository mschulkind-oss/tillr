package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/discovery"
)

func captureStdoutDiscovery(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()
	code := fn()
	_ = w.Close()
	os.Stdout = old
	out := <-done
	_ = r.Close()
	return code, out
}

func TestDiscoverySchemaAndDocs(t *testing.T) {
	code, out := captureStdoutDiscovery(t, func() int { return runCLI([]string{"__schema"}) })
	if code != 0 {
		t.Fatalf("__schema exit = %d, want 0", code)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("__schema emitted ANSI: %q", out)
	}
	var got discovery.Schema
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode __schema: %v\n%s", err, out)
	}
	if got.SchemaVersion != discovery.SchemaVersion || got.Name != "tillr-trace" {
		t.Fatalf("unexpected schema header: %+v", got)
	}
	if len(got.Commands) != len(tillrTraceSchema().Commands) || len(got.Commands) == 0 {
		t.Fatalf("unexpected commands count: %d", len(got.Commands))
	}

	code, out = captureStdoutDiscovery(t, func() int { return runCLI([]string{"docs"}) })
	if code != 0 || strings.Contains(out, "\x1b[") || !strings.Contains(out, "discrepancies") {
		t.Fatalf("docs exit=%d out=%q", code, out)
	}

	code, out = captureStdoutDiscovery(t, func() int { return runCLI([]string{"docs", "--reference"}) })
	if code != 0 || !strings.Contains(out, "Usage:") || !strings.Contains(out, "Examples:") {
		t.Fatalf("docs --reference exit=%d out=%q", code, out)
	}

	code, out = captureStdoutDiscovery(t, func() int { return runCLI([]string{"docs", "--output", "json"}) })
	if code != 0 {
		t.Fatalf("docs --output json exit=%d", code)
	}
	var idx struct {
		Commands []discovery.Command `json:"commands"`
	}
	if err := json.Unmarshal([]byte(out), &idx); err != nil {
		t.Fatalf("decode docs json: %v\n%s", err, out)
	}
	if len(idx.Commands) != len(tillrTraceSchema().Commands) {
		t.Fatalf("docs json commands = %d, want %d", len(idx.Commands), len(tillrTraceSchema().Commands))
	}
}

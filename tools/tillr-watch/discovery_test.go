package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/discovery"
)

func TestDiscoverySchemaAndDocs(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := run(context.Background(), []string{"__schema"}, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 {
		t.Fatalf("__schema code=%d err=%q", code, errBuf.String())
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("__schema emitted ANSI: %q", out.String())
	}
	var got discovery.Schema
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode __schema: %v\n%s", err, out.String())
	}
	if got.SchemaVersion != discovery.SchemaVersion || got.Name != "tillr-watch" {
		t.Fatalf("unexpected schema header: %+v", got)
	}
	if len(got.Commands) != len(tillrWatchSchema().Commands) || len(got.Commands) == 0 {
		t.Fatalf("unexpected commands count: %d", len(got.Commands))
	}

	out.Reset()
	errBuf.Reset()
	code = run(context.Background(), []string{"docs"}, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 || strings.Contains(out.String(), "\x1b[") || !strings.Contains(out.String(), "unsettled") {
		t.Fatalf("docs code=%d err=%q out=%q", code, errBuf.String(), out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run(context.Background(), []string{"docs", "--reference"}, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 || !strings.Contains(out.String(), "Usage:") || !strings.Contains(out.String(), "Examples:") {
		t.Fatalf("docs --reference code=%d err=%q out=%q", code, errBuf.String(), out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run(context.Background(), []string{"docs", "--output", "json"}, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 {
		t.Fatalf("docs --output json code=%d err=%q", code, errBuf.String())
	}
	var idx struct {
		Commands []discovery.Command `json:"commands"`
	}
	if err := json.Unmarshal(out.Bytes(), &idx); err != nil {
		t.Fatalf("decode docs json: %v\n%s", err, out.String())
	}
	if len(idx.Commands) != len(tillrWatchSchema().Commands) {
		t.Fatalf("docs json commands = %d, want %d", len(idx.Commands), len(tillrWatchSchema().Commands))
	}
}

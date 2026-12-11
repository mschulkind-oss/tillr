package loop

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/discovery"
)

func TestDiscoverySchemaAndDocs(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := Main([]string{"__schema"}, nil, &out, &errBuf)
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
	if got.SchemaVersion != discovery.SchemaVersion || got.Name != "tillr-loop" {
		t.Fatalf("unexpected schema header: %+v", got)
	}
	if len(got.Commands) != len(tillrLoopSchema().Commands) || len(got.Commands) == 0 {
		t.Fatalf("unexpected commands count: %d", len(got.Commands))
	}

	out.Reset()
	errBuf.Reset()
	code = Main([]string{"docs"}, nil, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 || strings.Contains(out.String(), "\x1b[") || !strings.Contains(out.String(), "verdict") {
		t.Fatalf("docs code=%d err=%q out=%q", code, errBuf.String(), out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = Main([]string{"docs", "--reference"}, nil, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 || !strings.Contains(out.String(), "Usage:") || !strings.Contains(out.String(), "Examples:") {
		t.Fatalf("docs --reference code=%d err=%q out=%q", code, errBuf.String(), out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = Main([]string{"docs", "--output", "json"}, nil, &out, &errBuf)
	if code != 0 || errBuf.Len() != 0 {
		t.Fatalf("docs --output json code=%d err=%q", code, errBuf.String())
	}
	var idx struct {
		Commands []discovery.Command `json:"commands"`
	}
	if err := json.Unmarshal(out.Bytes(), &idx); err != nil {
		t.Fatalf("decode docs json: %v\n%s", err, out.String())
	}
	if len(idx.Commands) != len(tillrLoopSchema().Commands) {
		t.Fatalf("docs json commands = %d, want %d", len(idx.Commands), len(tillrLoopSchema().Commands))
	}
}

func TestTopHelpHasUsageDailyCommandsAndExamples(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := Main([]string{"--help"}, nil, &out, &errBuf); code != ExitPass || errBuf.Len() != 0 {
		t.Fatalf("--help code=%d err=%q", code, errBuf.String())
	}
	s := out.String()
	if strings.Contains(s, "\x1b[") {
		t.Fatalf("--help emitted ANSI: %q", s)
	}
	for _, want := range []string{"Usage:", "Daily commands", "Examples:", "tillr-loop <step> --help", "tools/tillr-loop/README.md"} {
		if !strings.Contains(s, want) {
			t.Errorf("--help missing %q", want)
		}
	}
	if strings.Contains(s, "tillr-loop docs") {
		t.Errorf("--help must not point at a docs subcommand")
	}
}

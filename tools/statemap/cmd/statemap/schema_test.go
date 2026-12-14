package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/discovery"
)

func TestCLISchema(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"__schema"}, &out, &errOut); code != 0 {
		t.Fatalf("__schema exited %d: %s", code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("expected empty stderr, got %q", errOut.String())
	}
	if strings.Contains(out.String(), "\x1b") {
		t.Fatalf("__schema output contains ANSI escape sequence: %q", out.String())
	}

	var schema discovery.Schema
	if err := json.Unmarshal(out.Bytes(), &schema); err != nil {
		t.Fatalf("invalid JSON from __schema: %v\n%s", err, out.String())
	}
	if schema.SchemaVersion != discovery.SchemaVersion {
		t.Fatalf("schemaVersion = %d, want %d", schema.SchemaVersion, discovery.SchemaVersion)
	}
	if schema.Name != "statemap" {
		t.Fatalf("name = %q, want %q", schema.Name, "statemap")
	}
	if schema.Version == "" {
		t.Fatal("version must be non-empty")
	}
	if len(schema.ReservedMetaCommands) != 1 || schema.ReservedMetaCommands[0] != "__schema" {
		t.Fatalf("reservedMetaCommands = %v, want [__schema]", schema.ReservedMetaCommands)
	}

	gotCmds := make(map[string]bool, len(schema.Commands))
	for _, c := range schema.Commands {
		if c.Name == "" || c.Short == "" || c.Usage == "" {
			t.Fatalf("command missing required fields: %+v", c)
		}
		if (c.Name == "check" || c.Name == "verify") && !strings.Contains(c.Usage, "--liveness") {
			t.Errorf("%s usage omits --liveness: %s", c.Name, c.Usage)
		}
		gotCmds[c.Name] = true
	}
	for _, want := range []string{"check", "export", "gen", "verify"} {
		if !gotCmds[want] {
			t.Fatalf("missing command %q in schema: %+v", want, schema.Commands)
		}
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"__schema", "--help"}, &out, &errOut); code != 0 {
		t.Fatalf("__schema --help exited %d: %s", code, errOut.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"__schema", "extra"}, &out, &errOut); code != 2 {
		t.Fatalf("__schema extra exited %d, want 2", code)
	}
}

func TestCLISchemaBinaryNoSideEffectsAndNoANSI(t *testing.T) {
	bin := buildStatemapBinary(t)
	cwd := t.TempDir()
	home := t.TempDir()

	cmd := exec.Command(bin, "__schema")
	cmd.Dir = cwd
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"NO_COLOR=1",
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("statemap __schema failed: %v\nstderr: %s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected empty stderr, got %q", stderr.String())
	}
	if strings.Contains(stdout.String(), "\x1b") {
		t.Fatalf("piped __schema output contains ANSI escape sequence: %q", stdout.String())
	}

	var schema discovery.Schema
	if err := json.Unmarshal(stdout.Bytes(), &schema); err != nil {
		t.Fatalf("invalid JSON from piped __schema: %v\n%s", err, stdout.String())
	}
	if schema.SchemaVersion != 1 || schema.Name != "statemap" {
		t.Fatalf("unexpected schema header: %+v", schema)
	}

	cwdEntries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(cwdEntries) != 0 {
		t.Fatalf("cwd not clean after __schema: %v", cwdEntries)
	}
	homeEntries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(homeEntries) != 0 {
		t.Fatalf("HOME not clean after __schema: %v", homeEntries)
	}
}

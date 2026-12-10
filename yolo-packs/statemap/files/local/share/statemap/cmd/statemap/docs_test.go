package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tools/statemap/discovery"
)

func TestCLIDocs(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"index", []string{"docs"}, []string{"Verify:", "Generate:", "check", "export", "gen", "verify", "docs --reference"}},
		{"reference", []string{"docs", "--reference"}, []string{"usage: statemap check", "examples:", "== Generate =="}},
		{"json", []string{"docs", "--output", "json"}, nil},
		{"json-eq", []string{"docs", "--output=json"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := run(c.args, &out, &errOut); code != 0 {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			if errOut.Len() != 0 {
				t.Fatalf("stderr = %q", errOut.String())
			}
			if strings.Contains(out.String(), "\x1b") {
				t.Fatalf("ANSI in output: %q", out.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("missing %q in:\n%s", w, out.String())
				}
			}
			if strings.HasPrefix(c.name, "json") {
				var d discovery.DocsJSON
				if err := json.Unmarshal(out.Bytes(), &d); err != nil {
					t.Fatalf("invalid JSON: %v", err)
				}
				n := 0
				for _, g := range d.Groups {
					n += len(g.Commands)
				}
				if d.Name != "statemap" || len(d.Groups) != 2 || n != 4 {
					t.Fatalf("unexpected docs JSON: %+v", d)
				}
			}
		})
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("docs left side effects in %s: %v %v", filepath.Base(dir), entries, err)
	}
}

func TestCLIDocsBadArgs(t *testing.T) {
	for _, args := range [][]string{{"docs", "--bogus"}, {"docs", "--output"}, {"docs", "--output", "xml"}} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 2 {
			t.Fatalf("%v exit %d, want 2", args, code)
		}
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"docs", "--help"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "usage:") {
		t.Fatalf("help: %d %q", code, out.String())
	}
}

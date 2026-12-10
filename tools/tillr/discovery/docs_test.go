package discovery

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

var docsFixture = Schema{
	Name:        "demo",
	Description: "Demo <CLI>",
	Commands: []Command{
		{Name: "run", Group: "Core", Short: "Run it", Usage: "demo run <x>", Example: "demo run a\n  demo run b"},
		{Name: "list", Group: "Core", Short: "List", Usage: "demo list"},
		{Name: "docs", Group: "Learn", Short: "Index", Usage: "demo docs"},
	},
}

func runDocs(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	handled, code := HandleDocs(args, &out, &errb, docsFixture)
	if !handled {
		t.Fatalf("not handled: %v", args)
	}
	return out.String(), errb.String(), code
}

func TestDocsGroupedPlainText(t *testing.T) {
	out, errs, code := runDocs(t, "docs")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d stderr=%q", code, errs)
	}
	if strings.Contains(out, "\x1b") {
		t.Fatalf("ANSI in output: %q", out)
	}
	core, learn := strings.Index(out, "Core:"), strings.Index(out, "Learn:")
	if core < 0 || learn < core || !strings.Contains(out, "Run it") || strings.Contains(out, "Usage:") {
		t.Fatalf("bad grouped output:\n%s", out)
	}
}

func TestDocsJSONIsCommandIndex(t *testing.T) {
	out, errs, code := runDocs(t, "docs", "--output", "json")
	if code != 0 || errs != "" || strings.Contains(out, "\x1b") {
		t.Fatalf("code=%d stderr=%q out=%q", code, errs, out)
	}
	var d struct{ Commands []Command }
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Commands) != 3 || d.Commands[0].Name != "run" || d.Commands[0].Usage == "" {
		t.Fatalf("commands = %+v", d.Commands)
	}
	if strings.Contains(out, "\\u003c") {
		t.Fatalf("HTML-escaped: %s", out)
	}
	if o2, _, _ := runDocs(t, "docs", "--output=json"); o2 != out {
		t.Fatal("--output=json differs from --output json")
	}
}

func TestDocsReferenceExpands(t *testing.T) {
	out, _, code := runDocs(t, "docs", "--reference")
	if code != 0 || strings.Contains(out, "\x1b") {
		t.Fatalf("code=%d out=%q", code, out)
	}
	for _, want := range []string{"Usage: demo run <x>", "Examples:", "demo run b"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	plain, _, _ := runDocs(t, "docs")
	if len(out) <= len(plain) {
		t.Fatal("reference not longer than plain")
	}
}

func TestDocsInvalidFlags(t *testing.T) {
	for _, args := range [][]string{
		{"docs", "--bogus"}, {"docs", "--output"}, {"docs", "--output", "xml"}, {"docs", "extra"},
	} {
		out, errs, code := runDocs(t, args...)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "error: ") || !strings.Contains(errs, "usage: demo docs") {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errs)
		}
		if strings.Contains(errs, "\x1b") {
			t.Fatalf("ANSI in stderr: %q", errs)
		}
	}
}

func TestDocsNotHandledAndNoSideEffects(t *testing.T) {
	var out, errb bytes.Buffer
	for _, args := range [][]string{nil, {"run"}, {"__schema"}} {
		if h, c := HandleDocs(args, &out, &errb, docsFixture); h || c != 0 || out.Len() != 0 || errb.Len() != 0 {
			t.Fatalf("%v handled", args)
		}
	}
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range [][]string{{"docs"}, {"docs", "--reference"}, {"docs", "--output", "json"}, {"docs", "--bad"}} {
		runDocs(t, args...)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("docs created files: %v", es)
	}
}

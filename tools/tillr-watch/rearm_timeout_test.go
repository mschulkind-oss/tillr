package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// A one-off --timeout must never be echoed into the re-arm line: a bounded
// probe would otherwise be perpetuated across every re-arm.
func TestWaitRearmLineOmitsTimeout(t *testing.T) {
	s, rules := fixture(t, false)
	var out, stderr bytes.Buffer
	code := run(t.Context(), []string{"wait", "--store", s.Path(), "--rules", rules, "--no-shipped-rules", "--timeout", "30ms", "--no-notify"}, &out, &stderr)
	if code != record.ExitNegative || stderr.Len() != 0 {
		t.Fatalf("quiet wait: code=%d stderr=%q out=%q", code, &stderr, &out)
	}
	idx := strings.LastIndex(out.String(), "re-arm: ")
	if idx < 0 {
		t.Fatalf("quiet wait missing re-arm line:\n%s", out.String())
	}
	if line := out.String()[idx:]; strings.Contains(line, "--timeout") {
		t.Fatalf("re-arm line echoes --timeout: %q", line)
	}
}

// Help presents indefinite wait first and says that omitting --timeout blocks.
func TestWaitHelpPresentsIndefiniteWait(t *testing.T) {
	for _, flag := range []string{"--help", "-h"} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), []string{"wait", flag}, &stdout, &stderr); code != record.ExitOK || stderr.Len() != 0 {
			t.Fatalf("wait %s: code=%d stderr=%q", flag, code, stderr.String())
		}
		text := stdout.String()
		if strings.Contains(text, "Example:\n  tillr-watch wait --store .tillr/state.db --timeout") {
			t.Fatalf("wait help leads with --timeout:\n%s", text)
		}
		for _, want := range []string{"Omitting --timeout blocks indefinitely", "Use --timeout only for a bounded probe"} {
			if !strings.Contains(text, want) {
				t.Fatalf("wait help missing %q:\n%s", want, text)
			}
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--help"}, &stdout, &stderr); code != record.ExitOK {
		t.Fatalf("top help: code=%d stderr=%q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "wait --store .tillr/state.db --timeout") {
		t.Fatalf("top-level example still uses --timeout:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "Omitting --timeout blocks indefinitely") {
		t.Fatalf("top-level help omits indefinite-wait guidance:\n%s", stdout.String())
	}
}

// The README retires the --timeout 110m background-Bash recipe in favor of a
// persistent indefinite watcher started with the harness primitive. The retired
// recipe may be named only inside its retirement sentence. The operator recipe
// lives under yolo-packs/tillr/skills/, which this package cannot read under the
// gate sandbox; tillrdocs checks it.
func TestOperatorRecipeRetiresTimeoutBackgroundCall(t *testing.T) {
	for _, path := range []string{
		"README.md",
	} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "--timeout 110m") && !strings.Contains(line, "retired") && !strings.Contains(line, "Do not use") {
				t.Fatalf("%s teaches the retired --timeout 110m recipe: %q", path, line)
			}
		}
		if strings.Contains(text, "run_in_background:") {
			t.Fatalf("%s still configures a raw run_in_background call", path)
		}
		if !strings.Contains(text, "mcp__watchers__watcher_start") {
			t.Fatalf("%s does not name the persistent watcher primitive", path)
		}
	}
}

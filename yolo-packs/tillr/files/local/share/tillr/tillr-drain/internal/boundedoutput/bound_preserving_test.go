package boundedoutput

import (
	"path/filepath"
	"strings"
	"testing"
)

const testRef = "refs/tillr/preserved/run-latest"

func testEntry(summary string) string {
	return "Earlier work exists at " + testRef + " in /repo from run run-latest: " + summary + ". That run stopped: blocked. Inspect it before starting over."
}

func testCompact() string {
	return "Earlier work exists at " + testRef + " in /repo from run run-latest. Inspect it before starting over."
}

// spanText places entry at byte offset start of text built from prefix and tail.
func spanText(prefix, entry, tail string) (string, int, int) {
	text := prefix + entry + tail
	return text, len(prefix), len(prefix) + len(entry)
}

func assertBounded(t *testing.T, got, logPath string) {
	t.Helper()
	if len(got) > MaxBytes {
		t.Fatalf("bounded output is %d bytes, want <= %d", len(got), MaxBytes)
	}
	marker := "\n\n[truncated; full output: " + logPath + "]\n"
	if !strings.HasSuffix(got, marker) {
		t.Fatalf("missing full log pointer: %q", got[max(0, len(got)-120):])
	}
}

func TestBoundPreservingLeavesFittingTextUnchanged(t *testing.T) {
	entry := testEntry("short")
	text := "head\n" + entry + "\n"
	got, err := BoundPreserving(text, testRef, entry, testCompact(), 5, 5+len(entry), filepath.Join(t.TempDir(), "full.log"))
	if err != nil || got != text {
		t.Fatalf("fitting text changed: %q / %v", got, err)
	}
}

func TestBoundPreservingKeepsEntryInsideCutAndSaysSo(t *testing.T) {
	entry := testEntry("short")
	text, s, e := spanText(strings.Repeat("x\n", 1500), "\n"+entry, strings.Repeat("tail line\n", 400))
	logPath := filepath.Join(t.TempDir(), "full.log")
	got, err := BoundPreserving(text, testRef, entry, testCompact(), s+1, e, logPath)
	if err != nil {
		t.Fatal(err)
	}
	assertBounded(t, got, logPath)
	if !strings.Contains(got, entry) {
		t.Fatalf("protected entry lost from bounded output")
	}
}

func TestBoundPreservingRecoversEntryCutOffByPrefix(t *testing.T) {
	entry := testEntry("short")
	prefix := strings.Repeat("filler line\n", 400) // well past MaxBytes
	text, s, e := spanText(prefix, "\n"+entry+"\n", strings.Repeat("tail\n", 50))
	logPath := filepath.Join(t.TempDir(), "full.log")
	got, err := BoundPreserving(text, testRef, entry, testCompact(), s+1, e, logPath)
	if err != nil {
		t.Fatal(err)
	}
	assertBounded(t, got, logPath)
	if strings.Count(got, entry) != 1 || !strings.Contains(got, testRef) {
		t.Fatalf("recovery branch must carry exactly one full entry with its ref: %q", got)
	}
}

func TestBoundPreservingFallsBackToCompactForOversizedEntry(t *testing.T) {
	entry := testEntry(strings.Repeat("summary ", 800))
	prefix := strings.Repeat("filler line\n", 400)
	text, s, e := spanText(prefix, "\n"+entry+"\n", strings.Repeat("tail\n", 50))
	logPath := filepath.Join(t.TempDir(), "full.log")
	got, err := BoundPreserving(text, testRef, entry, testCompact(), s+1, e, logPath)
	if err != nil {
		t.Fatal(err)
	}
	assertBounded(t, got, logPath)
	if !strings.Contains(got, testCompact()) || strings.Contains(got, "summary summary summary summary") {
		t.Fatalf("oversized entry must fall back to the compact entry: %q", got[:min(len(got), 300)])
	}
	if strings.Count(got, testRef) != 1 {
		t.Fatalf("ref should appear exactly once, got %d", strings.Count(got, testRef))
	}
}

func TestBoundPreservingErrorsWhenCompactEntryCannotFit(t *testing.T) {
	entry := testEntry(strings.Repeat("summary ", 800))
	compact := strings.Repeat("c", MaxBytes)
	text, s, e := spanText(strings.Repeat("filler line\n", 400), "\n"+entry+"\n", "")
	_, err := BoundPreserving(text, testRef, entry, compact, s+1, e, filepath.Join(t.TempDir(), "full.log"))
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("want explicit overflow error, got %v", err)
	}
}

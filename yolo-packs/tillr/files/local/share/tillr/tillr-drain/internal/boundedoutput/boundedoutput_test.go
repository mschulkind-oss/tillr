package boundedoutput

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBoundOutputLeavesAtAndBelowLimitUnchanged(t *testing.T) {
	for _, text := range []string{"short", strings.Repeat("a", MaxBytes)} {
		logPath := filepath.Join(t.TempDir(), "full.log")
		got, err := Bound(text, logPath)
		if err != nil {
			t.Fatal(err)
		}
		if got != text {
			t.Fatalf("bound output changed %d-byte input", len(text))
		}
		if _, err := os.Stat(logPath); !os.IsNotExist(err) {
			t.Fatalf("unchanged output unexpectedly wrote a log: %v", err)
		}
	}
}

func TestBoundOutputTruncatesAtUTF8BoundaryAndWritesFullLog(t *testing.T) {
	text := strings.Repeat("a", MaxBytes-2) + "🙂" + "tail"
	logPath := filepath.Join(t.TempDir(), "full.log")
	got, err := Bound(text, logPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > MaxBytes {
		t.Fatalf("bounded output is %d bytes, want <= %d", len(got), MaxBytes)
	}
	marker := "\n\n[truncated; full output: " + logPath + "]\n"
	if !strings.HasSuffix(got, marker) {
		t.Fatalf("bounded output missing full log pointer: %q", got[len(got)-min(len(got), 200):])
	}
	prefix := strings.TrimSuffix(got, marker)
	if len(prefix) > MaxBytes || !utf8.ValidString(prefix) {
		t.Fatalf("bounded prefix = %d bytes, valid UTF-8 = %t", len(prefix), utf8.ValidString(prefix))
	}
	if prefix != strings.Repeat("a", len(prefix)) || !strings.Contains(text, prefix) {
		t.Fatalf("bounded prefix crossed the multibyte rune")
	}
	full, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(full) != text {
		t.Fatalf("full log did not preserve output")
	}
}

func TestBoundOutputReturnsLogWriteFailure(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Bound(strings.Repeat("x", MaxBytes+1), filepath.Join(parent, "full.log")); err == nil {
		t.Fatal("oversized output succeeded without a writable log path")
	}
}

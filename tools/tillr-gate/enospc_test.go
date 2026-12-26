package main

import (
	"bytes"
	"testing"
)

func TestEnospcIgnoresGoTestPassAndProgressLines(t *testing.T) {
	for _, line := range []string{
		"go-affected: pass github.com/mschulkind-oss/tillr-run/claude TestOfferCheckTransientFailurePassesThroughToDrain/enospc (0.24s)\n",
		"--- PASS: TestFoo/enospc (0.01s)\n",
		"    --- PASS: TestNested ENOSPC (0.01s)\n",
		"=== RUN   TestFoo/enospc\n",
		"=== RUN   TestReports no space left on device\n",
		"=== CONT  TestFoo/enospc\n",
		"=== PAUSE TestFoo/enospc\n",
		"subtest context: TestFoo/enospc\n",
	} {
		writer := newNoSpaceWriter(&bytes.Buffer{}, nil)
		_, _ = writer.Write([]byte(line))
		writer.Flush()
		if writer.Found() {
			t.Fatalf("passing/progress line falsely detected as ENOSPC: %q", line)
		}
	}
}

func TestEnospcIgnoresSplitGoTestProgressLine(t *testing.T) {
	writer := newNoSpaceWriter(&bytes.Buffer{}, nil)
	_, _ = writer.Write([]byte("go-affected: pass github.com/mschulkind-oss/tillr-run/claude TestOfferCheck"))
	_, _ = writer.Write([]byte("TransientFailurePassesThroughToDrain/enospc (0.24s)\n"))
	writer.Flush()
	if writer.Found() {
		t.Fatal("split passing line was falsely detected as ENOSPC")
	}
}

func TestEnospcDetectsRealDiagnostics(t *testing.T) {
	for _, line := range []string{
		"write failed: ENOSPC\n",
		"write failed: no space left on device\n",
	} {
		writer := newNoSpaceWriter(&bytes.Buffer{}, nil)
		_, _ = writer.Write([]byte(line))
		writer.Flush()
		if !writer.Found() {
			t.Fatalf("real storage diagnostic was not detected: %q", line)
		}
	}
}

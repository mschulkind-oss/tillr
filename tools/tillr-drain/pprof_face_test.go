package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
)

func TestPprofFaceReadsLiveSocket(t *testing.T) {
	// Keep the store root short; pprof.sock adds .tillr/loop to this path.
	root, err := os.MkdirTemp(os.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	server, err := pprofsock.Start(root)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	stacks := filepath.Join(t.TempDir(), "goroutine.txt")
	code, out := invoke(t, "pprof", "--root", root, "--kind", "goroutine", "--out", stacks)
	if code != 0 || !strings.Contains(string(out), "goroutine stacks written") {
		t.Fatalf("goroutine pprof exit=%d: %s", code, out)
	}
	if raw, err := os.ReadFile(stacks); err != nil || !strings.Contains(string(raw), "goroutine ") {
		t.Fatalf("goroutine output: %v\n%s", err, raw)
	}
	cpu := filepath.Join(t.TempDir(), "cpu.pprof")
	code, out = invoke(t, "pprof", "--root", root, "--kind", "cpu", "--seconds", "1", "--top", "2", "--out", cpu)
	if code != 0 {
		t.Fatalf("CPU pprof exit=%d: %s", code, out)
	}
	if info, err := os.Stat(cpu); err != nil || info.Size() == 0 {
		t.Fatalf("CPU profile: %v", err)
	}
}

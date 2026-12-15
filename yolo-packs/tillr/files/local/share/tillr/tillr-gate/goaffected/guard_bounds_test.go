package goaffected_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func setupLoopTestRepo(t *testing.T, testBody string) (repo string, tmpRoot string, item goaffected.SelectedPackage) {
	t.Helper()
	tmpPath := filepath.Join(scratchRoot(t), "ga-bounds-"+freshNonce(t))
	repo = filepath.Join(tmpPath, "repo")
	tmpRoot = filepath.Join(tmpPath, "tmp")
	for _, d := range []string{
		filepath.Join(repo, "tools", "tillr-looptest"),
		filepath.Join(repo, "tools", "gate"),
		tmpRoot,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpPath) })

	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "go-test-edges.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-looptest", "go.mod"), []byte("module github.com/mschulkind-oss/tillr-looptest\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "tillr-looptest", "loop_test.go"), []byte(testBody), 0o644); err != nil {
		t.Fatal(err)
	}

	gocache := sharedGocache(t)
	t.Setenv("GOCACHE", gocache)
	t.Setenv("TMPDIR", tmpRoot)
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

	item = goaffected.SelectedPackage{
		Module:     "tools/tillr-looptest",
		ImportPath: "github.com/mschulkind-oss/tillr-looptest",
		DirRel:     "tools/tillr-looptest",
		TestFiles:  []string{"tools/tillr-looptest/loop_test.go"},
		Reason:     "direct",
	}
	return repo, tmpRoot, item
}

func assertScratchSlotsEmpty(t *testing.T, tmpRoot string) {
	t.Helper()
	scratchBase := filepath.Join(tmpRoot, ".go-affected-scratch")
	slots, err := filepath.Glob(filepath.Join(scratchBase, "*", "slot-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) == 0 {
		t.Fatalf("expected at least one slot dir under %s", scratchBase)
	}
	for _, slot := range slots {
		info, err := os.Stat(slot)
		if err != nil || !info.IsDir() {
			continue
		}
		entries, err := os.ReadDir(slot)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", slot, err)
		}
		if len(entries) != 0 {
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("expected slot %s to be cleaned up, found: %v", slot, names)
		}
	}
}

func TestRunGuardedCommandWallTimeoutKillsRunaway(t *testing.T) {
	dir := t.TempDir()
	rc, out, err := goaffected.RunGuardedCommandBounded(
		[]string{"/bin/sh", "-c", "while :; do sleep 0.05; done"},
		dir,
		goaffected.BuildEnv(),
		nil,
		goaffected.GuardOptions{WallTimeout: 250 * time.Millisecond},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v\n%s", err, out)
	}
	if rc == 0 {
		t.Fatalf("expected non-zero exit code on wall-clock limit, got 0\n%s", out)
	}
	if !strings.Contains(out, "invocation wall-clock limit") {
		t.Fatalf("expected wall-clock limit message, got:\n%s", out)
	}
}

func TestRunSelectedTestsWallTimeoutTripsAndCleansScratch(t *testing.T) {
	testBody := `package looptest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInfiniteStatLoop(t *testing.T) {
	gotmp := os.Getenv("GOTMPDIR")
	if gotmp == "" {
		t.Fatal("GOTMPDIR not set")
	}
	_ = os.WriteFile(filepath.Join(gotmp, "marker.txt"), []byte("running"), 0o644)
	for {
		_, _ = os.Stat(".")
		time.Sleep(10 * time.Millisecond)
	}
}
`
	repo, tmpRoot, item := setupLoopTestRepo(t, testBody)
	rc, out, _, err := goaffected.RunSelectedTests(repo, &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{item},
	}, goaffected.RunOptions{
		DisableProgress:       true,
		InvocationWallTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v\n%s", err, out)
	}
	if rc == 0 {
		t.Fatalf("expected non-zero rc when test hits wall-clock bound, got 0\n%s", out)
	}
	if !strings.Contains(out, "invocation wall-clock limit") {
		t.Fatalf("expected wall-clock limit message in output, got:\n%s", out)
	}
	assertScratchSlotsEmpty(t, tmpRoot)
}

func TestRunSelectedTestsScratchSizeBoundTripsAndCleansGOTMPDIR(t *testing.T) {
	testBody := `package looptest

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunawayGOTMPDIRGrowth(t *testing.T) {
	gotmp := os.Getenv("GOTMPDIR")
	if gotmp == "" {
		t.Fatal("GOTMPDIR not set")
	}
	f, err := os.Create(filepath.Join(gotmp, "runaway.bin"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	chunk := make([]byte, 512*1024)
	for {
		_, _ = os.Stat(".")
		if _, err := f.Write(chunk); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
`
	repo, tmpRoot, item := setupLoopTestRepo(t, testBody)
	rc, out, _, err := goaffected.RunSelectedTests(repo, &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{item},
	}, goaffected.RunOptions{
		DisableProgress:           true,
		InvocationWallTimeout:     30 * time.Second,
		InvocationMaxScratchBytes: 8 * 1024 * 1024, // 8 MiB
		ScratchPollInterval:       50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("RunSelectedTests error: %v\n%s", err, out)
	}
	if rc == 0 {
		t.Fatalf("expected non-zero rc when test hits scratch size bound, got 0\n%s", out)
	}
	if !strings.Contains(out, "invocation scratch size limit") {
		t.Fatalf("expected scratch size limit message in output, got:\n%s", out)
	}
	assertScratchSlotsEmpty(t, tmpRoot)
}

func TestDefaultGuardOptionsScratchBound(t *testing.T) {
	opts := goaffected.DefaultGuardOptions("/tmp/example-scratch")
	want := int64(4 << 30)
	if opts.MaxScratchBytes != want {
		t.Fatalf("DefaultGuardOptions MaxScratchBytes = %d, want %d (4 GiB)", opts.MaxScratchBytes, want)
	}
	empty := goaffected.DefaultGuardOptions("")
	if empty.MaxScratchBytes != 0 {
		t.Fatalf("DefaultGuardOptions(\"\") MaxScratchBytes = %d, want 0", empty.MaxScratchBytes)
	}
}

func TestDefaultGuardOptionsWallTimeout(t *testing.T) {
	opts := goaffected.DefaultGuardOptions("/tmp/example-scratch")
	want := 30 * time.Minute
	if opts.WallTimeout != want {
		t.Fatalf("DefaultGuardOptions WallTimeout = %s, want %s", opts.WallTimeout, want)
	}
	empty := goaffected.DefaultGuardOptions("")
	if empty.WallTimeout != want {
		t.Fatalf("DefaultGuardOptions(\"\") WallTimeout = %s, want %s", empty.WallTimeout, want)
	}
}

package goaffected_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
)

func TestGoAffectedTier1PlacementAndTier2Spillover(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/tiercheck\n\ngo 1.23\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "pkg", "pkg_test.go"), []byte("package pkg\nimport \"testing\"\nfunc TestOne(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sel := &goaffected.Selection{
		Selected: []goaffected.SelectedPackage{{
			Module:     ".",
			ImportPath: "example.com/tiercheck/pkg",
			DirRel:     "pkg",
			TestFiles:  []string{"pkg_test.go"},
		}},
	}

	runAndCapture := func(t *testing.T) (seenTmp, seenBinCache string) {
		t.Helper()
		rc, out, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
			DisableProgress: true,
			RunCommand: func(_ []string, _ string, env []string, _ func(string)) (int, string, error) {
				for _, e := range env {
					if strings.HasPrefix(e, "TMPDIR=") {
						seenTmp = strings.TrimPrefix(e, "TMPDIR=")
					}
					if strings.HasPrefix(e, "TILLR_TEST_BIN_CACHE_DIR=") {
						seenBinCache = strings.TrimPrefix(e, "TILLR_TEST_BIN_CACHE_DIR=")
					}
				}
				return 0, "{\"Action\":\"pass\",\"Package\":\"example.com/tiercheck/pkg\"}\n", nil
			},
		})
		if err != nil || rc != 0 {
			t.Fatalf("RunSelectedTests: rc=%d err=%v\n%s", rc, err, out)
		}
		return seenTmp, seenBinCache
	}

	t.Run("routes scratch and bincache to Tier-1 TILLR_EPHEMERAL_DIR", func(t *testing.T) {
		tier1 := t.TempDir()
		tier2 := t.TempDir()
		durable := t.TempDir()
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", tier2)
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

		seenTmp, seenBinCache := runAndCapture(t)
		if !strings.HasPrefix(seenTmp, filepath.Join(tier1, ".go-affected-scratch")) {
			t.Fatalf("TMPDIR = %q, want under %q/.go-affected-scratch", seenTmp, tier1)
		}
		if seenBinCache != "" && !strings.HasPrefix(seenBinCache, tier1+string(filepath.Separator)) {
			t.Fatalf("TILLR_TEST_BIN_CACHE_DIR = %q, want under %q", seenBinCache, tier1)
		}
		if entries, err := os.ReadDir(tier2); err != nil || len(entries) != 0 {
			t.Fatalf("Tier-2 dir unexpectedly touched: entries=%v err=%v", entries, err)
		}
		if entries, err := os.ReadDir(durable); err != nil || len(entries) != 0 {
			t.Fatalf("YOLO_DURABLE_DIR unexpectedly touched: entries=%v err=%v", entries, err)
		}

		// AcquireInvocationScratch with empty durable also resolves to Tier 1.
		sdir, _, rel, err := goaffected.AcquireInvocationScratch("", "tier1-key")
		if err != nil {
			t.Fatalf("AcquireInvocationScratch: %v", err)
		}
		defer rel()
		if !strings.HasPrefix(sdir, tier1+string(filepath.Separator)) {
			t.Fatalf("AcquireInvocationScratch dir = %q, want under %q", sdir, tier1)
		}
	})

	t.Run("spills scratch and bincache to Tier-2 TILLR_SCRATCH_DIR when Tier-1 headroom is tight", func(t *testing.T) {
		tier1 := t.TempDir()
		tier2 := t.TempDir()
		durable := t.TempDir()
		t.Setenv("TILLR_EPHEMERAL_DIR", tier1)
		t.Setenv("TILLR_SCRATCH_DIR", tier2)
		t.Setenv("YOLO_DURABLE_DIR", durable)
		t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1152921504606846976") // 1 EiB
		t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

		seenTmp, seenBinCache := runAndCapture(t)
		if !strings.HasPrefix(seenTmp, filepath.Join(tier2, ".go-affected-scratch")) {
			t.Fatalf("TMPDIR = %q, want spilled under %q/.go-affected-scratch", seenTmp, tier2)
		}
		if seenBinCache != "" && !strings.HasPrefix(seenBinCache, tier2+string(filepath.Separator)) {
			t.Fatalf("TILLR_TEST_BIN_CACHE_DIR = %q, want spilled under %q", seenBinCache, tier2)
		}
		if entries, err := os.ReadDir(tier1); err != nil || len(entries) != 0 {
			t.Fatalf("Tier-1 dir unexpectedly touched on spillover: entries=%v err=%v", entries, err)
		}

		// AcquireInvocationScratch with empty durable also spills to Tier 2.
		sdir, _, rel, err := goaffected.AcquireInvocationScratch("", "tier2-spill-key")
		if err != nil {
			t.Fatalf("AcquireInvocationScratch: %v", err)
		}
		defer rel()
		if !strings.HasPrefix(sdir, tier2+string(filepath.Separator)) {
			t.Fatalf("AcquireInvocationScratch dir = %q, want spilled under %q", sdir, tier2)
		}
	})
}

// TestAcquireInvocationScratchUnderDurableTmpdirStaysOnTmpdir covers a runner whose
// TMPDIR sits inside YOLO_DURABLE_DIR: with Tier-1 headroom, scratch must land under
// TMPDIR and never under the durable root's .go-affected-scratch fallback.
func TestAcquireInvocationScratchUnderDurableTmpdirStaysOnTmpdir(t *testing.T) {
	durable := t.TempDir()
	tmpdir := filepath.Join(durable, "check-tmp")
	if err := os.MkdirAll(tmpdir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("YOLO_DURABLE_DIR", durable)
	t.Setenv("TMPDIR", tmpdir)
	t.Setenv("TILLR_EPHEMERAL_DIR", "")
	t.Setenv("TILLR_SCRATCH_DIR", "")
	t.Setenv("TILLR_TIER1_MIN_FREE_BYTES", "1")
	t.Setenv("TILLR_TIER1_MIN_FREE_PCT", "0")

	sdir, _, rel, err := goaffected.AcquireInvocationScratch("", "durable-tmpdir-key")
	if err != nil {
		t.Fatalf("AcquireInvocationScratch: %v", err)
	}
	defer rel()
	if !strings.HasPrefix(sdir, tmpdir+string(filepath.Separator)) {
		t.Fatalf("AcquireInvocationScratch dir = %q, want under TMPDIR %q", sdir, tmpdir)
	}
	if strings.HasPrefix(sdir, filepath.Join(durable, ".go-affected-scratch")) {
		t.Fatalf("AcquireInvocationScratch dir = %q, spilled to durable fallback", sdir)
	}
}

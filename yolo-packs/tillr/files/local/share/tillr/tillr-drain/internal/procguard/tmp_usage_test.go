package procguard

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
)

func TestTmpUsageRegistrationAndSampling(t *testing.T) {
	t.Parallel()
	if !slices.ContainsFunc(event.Kinds(), func(k event.Kind) bool {
		return k.Name == TmpUsageKind && k.Owner == drainmodel.Utility
	}) {
		t.Fatalf("%s is not registered under owner %q", TmpUsageKind, drainmodel.Utility)
	}

	tmpDir := t.TempDir()
	w1Dir := filepath.Join(tmpDir, "tc-100-1", "nested")
	if err := os.MkdirAll(w1Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w1Dir, "big.bin"), make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	w2Dir := filepath.Join(tmpDir, "th-200-2")
	if err := os.MkdirAll(w2Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w2Dir, "small.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink should not follow or fail the walk.
	if err := os.Symlink(filepath.Join(w1Dir, "big.bin"), filepath.Join(w2Dir, "link.bin")); err != nil {
		t.Fatal(err)
	}

	t.Run("btrfs_sets_fs_used_bytes_zero", func(t *testing.T) {
		btrfsStatfs := func(string) (TmpStatfs, error) {
			return tmpStatfsFromRaw(btrfsMagic, 4096, 1000000, 500000), nil
		}
		fact, ok := SampleTmpUsage("sess-1", time.Minute, tmpDir, btrfsStatfs)
		if !ok {
			t.Fatal("expected SampleTmpUsage to succeed")
		}
		if fact.FSType != "btrfs" {
			t.Fatalf("FSType = %q, want btrfs", fact.FSType)
		}
		if fact.FSUsedBytes != 0 {
			t.Fatalf("FSUsedBytes on btrfs = %d, want 0", fact.FSUsedBytes)
		}
		if fact.TmpUsedBytes != fact.TreeAllocBytes || fact.TreeBytes != 8197 {
			t.Fatalf("unexpected tree/tmp bytes: %+v", fact)
		}
		if fact.FileCount != 2 || fact.TopWriter != "tc-100-1" || len(fact.TopWriters) != 2 {
			t.Fatalf("unexpected writer summary: %+v", fact)
		}
	})

	t.Run("tmpfs_unlinked_open_file_uses_fs_used_bytes", func(t *testing.T) {
		const unlinkedBytes int64 = 128 * 1024 * 1024
		tmpfsStatfs := func(string) (TmpStatfs, error) {
			return tmpStatfsFromRaw(tmpfsMagic, 4096, 524288, 524288-uint64(unlinkedBytes/4096)), nil
		}
		fact, ok := SampleTmpUsage("sess-1", time.Minute, tmpDir, tmpfsStatfs)
		if !ok {
			t.Fatal("expected SampleTmpUsage to succeed")
		}
		if fact.FSType != "tmpfs" {
			t.Fatalf("FSType = %q, want tmpfs", fact.FSType)
		}
		if fact.FSUsedBytes != unlinkedBytes {
			t.Fatalf("FSUsedBytes = %d, want %d", fact.FSUsedBytes, unlinkedBytes)
		}
		if fact.FSUsedBytes <= fact.TreeAllocBytes {
			t.Fatalf("expected FSUsedBytes (%d) > TreeAllocBytes (%d)", fact.FSUsedBytes, fact.TreeAllocBytes)
		}
		if fact.TmpUsedBytes != unlinkedBytes {
			t.Fatalf("TmpUsedBytes = %d, want %d", fact.TmpUsedBytes, unlinkedBytes)
		}
	})
}

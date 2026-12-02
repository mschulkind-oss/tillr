package drain_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestReadFaceWhyWritesNothingToTheStore(t *testing.T) {
	t.Parallel()
	storePath := fixture(t, itemRecord("item_042", "in-queue"))
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "init")

	bin := filepath.Join(ensureDrainBinDir(t), "tillr-drain")
	before := describe(t, storePath)

	cmd := exec.Command(bin, "why", "--store", storePath, "--root", root, "--json")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tillr-drain why: %v\n%s", err, out)
	}

	after := describe(t, storePath)
	if before.EventHeadSeq != after.EventHeadSeq {
		t.Fatalf("why moved event head seq from %d to %d", before.EventHeadSeq, after.EventHeadSeq)
	}
	if len(before.TableCounts) != len(after.TableCounts) {
		t.Fatalf("table set changed: %v -> %v", before.TableCounts, after.TableCounts)
	}
	for table, count := range before.TableCounts {
		if after.TableCounts[table] != count {
			t.Fatalf("table %s changed from %d to %d rows", table, count, after.TableCounts[table])
		}
	}
}

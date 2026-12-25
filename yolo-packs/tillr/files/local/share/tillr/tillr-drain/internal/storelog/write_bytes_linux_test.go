//go:build linux

package storelog

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
)

const tmpfsMagic = 0x01021994

func diskBackedTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err == nil && st.Type != tmpfsMagic {
		return dir
	}
	fallback, err := os.MkdirTemp("/var/tmp", "storelog-disk-test-*")
	if err != nil {
		t.Skipf("no disk-backed temp directory available: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fallback) })
	if err := syscall.Statfs(fallback, &st); err != nil || st.Type == tmpfsMagic {
		t.Skip("neither TMPDIR nor /var/tmp is block-backed")
	}
	return fallback
}

func childWriteBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &ru); err != nil {
		return 0
	}
	return max(0, int64(ru.Oublock)*512)
}

func TestLoopPassChildWriterHelper(t *testing.T) {
	t.Parallel()
	path := os.Getenv("TILLR_STORELOG_CHILD_WRITE_PATH")
	if path == "" {
		return
	}
	size, err := strconv.Atoi(os.Getenv("TILLR_STORELOG_CHILD_WRITE_BYTES"))
	if err != nil || size <= 0 {
		t.Fatalf("invalid TILLR_STORELOG_CHILD_WRITE_BYTES: %v", err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	buf := bytes.Repeat([]byte("a"), size)
	if _, err := f.Write(buf); err != nil {
		t.Fatal(err)
	}
	if err := f.Sync(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// tillr:serial asserts zero deltas on the process-wide RUSAGE_SELF/RUSAGE_CHILDREN write
// counters, which parallel sibling tests in this process would inflate.
func TestLoopPassExcludesWaitedChildWrites(t *testing.T) {
	const childBytes = 8 << 20 // 8 MiB
	diskDir := diskBackedTempDir(t)
	childFile := filepath.Join(diskDir, "child.bin")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	childBefore := childWriteBytes()
	selfBefore := selfWriteBytes()
	pt := NewLoopPassTimer(nil)

	cmd := exec.Command(exe, "-test.run=^TestLoopPassChildWriterHelper$")
	cmd.Env = append(os.Environ(),
		"TILLR_STORELOG_CHILD_WRITE_PATH="+childFile,
		"TILLR_STORELOG_CHILD_WRITE_BYTES="+strconv.Itoa(childBytes),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child writer failed: %v\n%s", err, out)
	}

	childDelta := childWriteBytes() - childBefore
	if childDelta < childBytes {
		t.Fatalf("RUSAGE_CHILDREN delta = %d, want >= %d", childDelta, childBytes)
	}
	selfAfterChild := selfWriteBytes()
	if selfDelta := selfAfterChild - selfBefore; selfDelta != 0 {
		t.Fatalf("selfWriteBytes changed by %d across waited child write, want 0", selfDelta)
	}

	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	if _, ok := RecordLoopPass(ctx, LoopPassParams{
		StorePath: storePath,
		SessionID: "sess-child-excl",
		Timer:     pt,
	}); !ok {
		t.Fatal("RecordLoopPass returned false")
	}

	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	events, err := r.ReadByKind(ctx, LoopPassKind)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	var fact LoopPassFact
	if err := json.Unmarshal(events[0].Payload, &fact); err != nil {
		t.Fatal(err)
	}
	if fact.WriteBytes >= childBytes {
		t.Fatalf("drain.loop-pass write_bytes = %d, must exclude child write of %d bytes", fact.WriteBytes, childBytes)
	}
}

// tillr:serial measures the process-wide RUSAGE_SELF write counter, which parallel sibling
// tests in this process would inflate.
func TestSelfWriteBytesPreservesExitedLockOSThreadWrites(t *testing.T) {
	const threadBytes = 2 << 20 // 2 MiB
	diskDir := diskBackedTempDir(t)
	threadFile := filepath.Join(diskDir, "thread.bin")

	before := selfWriteBytes()
	done := make(chan error, 1)
	go func() {
		// Leave the thread locked when returning so the Go runtime terminates the OS thread.
		runtime.LockOSThread()
		f, err := os.Create(threadFile)
		if err != nil {
			done <- err
			return
		}
		if _, err := f.Write(bytes.Repeat([]byte("b"), threadBytes)); err != nil {
			_ = f.Close()
			done <- err
			return
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			done <- err
			return
		}
		done <- f.Close()
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The runtime folds the exited locked OS thread's oublock into the process counters
	// asynchronously, so wait on that condition instead of a fixed delay.
	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for selfWriteBytes()-before < threadBytes {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("selfWriteBytes delta after locked OS thread exit = %d, want >= %d", selfWriteBytes()-before, threadBytes)
		}
	}
}

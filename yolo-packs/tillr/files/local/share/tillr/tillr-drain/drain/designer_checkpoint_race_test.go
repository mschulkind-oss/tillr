package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A designer checkpoint advanced by a concurrent run before compaction starts
// must defer compaction without recording an item fault.
func TestConcurrentDesignerCheckpointChangeDefersCompactionWithoutFault(t *testing.T) {
	f, l, _ := commentFixture(t, "")
	number := 1
	server := stubReview(t, &number)
	defer server.Close()
	id := takeFixtureComment(t, f, server.URL)
	dir := t.TempDir()
	marker := filepath.Join(dir, "compacted")
	writeForkFile(t, filepath.Join(dir, "compact"), "#!/bin/sh\ntouch '"+marker+"'\n")
	os.Chmod(filepath.Join(dir, "compact"), 0755)

	const staleSession = "11111111-1111-4111-8111-111111111111"
	const currentSession = "22222222-2222-4222-8222-222222222222"
	// The checkpoint now names a different session: another run advanced it.
	putDesigner(t, f, lastDesigner{Document: "docs/design/example.md", SessionID: currentSession, RunID: "concurrent-run", Transcript: filepath.Join(dir, "session")})
	req := run.Request{RunID: "compacting-run", ItemID: id, LaneID: "desk-example", Command: []string{filepath.Join(dir, "adapter")}}
	if err := os.MkdirAll(RunDir(f.root, req.RunID), 0755); err != nil {
		t.Fatal(err)
	}
	decision := Decision{ItemID: id, LaneID: req.LaneID, DesignerSessionID: staleSession, DesignerReason: "resumed-compacted", RunRequest: &req}

	if err := l.compactDesignerForStage(context.Background(), &decision); err != nil {
		t.Fatalf("compaction on a concurrently advanced checkpoint must defer, got error: %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("compaction ran although the designer checkpoint changed")
	}
	st, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.ReadTx(context.Background(), func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		if fault, ok := faults[id]; ok {
			t.Fatalf("unexpected item fault recorded on %s: %+v", id, fault)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

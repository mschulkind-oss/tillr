package drain

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// TestFileCommentNeedsHelpPreloadsDesignLandingOutsideTx files a needs-help item for a
// design document that has no design item yet, so the design landing runs. The index stub
// waits for a competing control write to finish. The control write can only finish if the
// index command runs before the drain's write transaction opens; if the index command ran
// inside the transaction, the stub would time out and leave a marker.
func TestFileCommentNeedsHelpPreloadsDesignLandingOutsideTx(t *testing.T) {
	indexFile := filepath.Join(t.TempDir(), "index.json")
	writeStubIndex(t, indexFile, []map[string]any{{
		"path":      "docs/design/feat.md",
		"stage":     "DESIGN",
		"status":    "in-review",
		"questions": []map[string]any{{"id": "OQ-1", "state": "open"}},
	}})

	steps := &commentSettleSteps{}
	f, l := setupCommentSettleLoop(t, indexFile, steps)

	dir := t.TempDir()
	started := filepath.Join(dir, "index-started")
	controlDone := filepath.Join(dir, "control-done")
	timedOut := filepath.Join(dir, "index-timed-out")
	stub := filepath.Join(dir, "index-stub.sh")
	body := "#!/bin/sh\n" +
		"touch '" + started + "'\n" +
		"i=0\n" +
		"while [ ! -e '" + controlDone + "' ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done\n" +
		"[ -e '" + controlDone + "' ] || touch '" + timedOut + "'\n" +
		"cat '" + indexFile + "'\n"
	writeForkFile(t, stub, body)
	if err := os.Chmod(stub, 0o755); err != nil {
		t.Fatal(err)
	}
	l.cfg.QuestionsCmd = []string{stub}

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	controlErr := make(chan error, 1)
	go func() {
		for {
			if _, err := os.Stat(started); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				controlErr <- ctx.Err()
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
		s, err := store.Open(ctx, f.storePath, true)
		if err != nil {
			controlErr <- err
			return
		}
		defer s.Close()
		err = s.WriteTx(ctx, func(tx *store.Tx) error { return nil })
		if err == nil {
			writeForkFile(t, controlDone, "done\n")
		}
		controlErr <- err
	}()

	if err := l.fileCommentNeedsHelp(ctx, Candidate{ItemID: "item-comment-preload", RunID: "run-preload"}, "docs/design/feat.md", commentOutcome{
		Outcome: 1,
		Mover:   "drain",
		NeedsHelp: &needsHelpSpec{
			Kind:       "investigation",
			QuestionID: "OQ-1",
			Title:      "Preload check",
			Prompt:     "Confirm the index is read before the write lock",
		},
	}); err != nil {
		t.Fatalf("fileCommentNeedsHelp: %v", err)
	}
	if err := <-controlErr; err != nil {
		t.Fatalf("competing control write: %v", err)
	}
	if _, err := os.Stat(timedOut); err == nil {
		t.Fatal("design index command ran inside the drain write transaction; competing write waited out the stub")
	}
}

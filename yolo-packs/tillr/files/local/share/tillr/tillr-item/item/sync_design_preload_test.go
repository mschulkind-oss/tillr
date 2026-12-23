package item_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

const preloadTestIndex = `{
	"index": {
		"config": {"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}},
		"documents": [
			{"path": "docs/design/preloaded.md", "status": "in-review", "stage": "DESIGN", "questions": []}
		]
	}
}`

// TestSyncDesignLandingPreloadedDoesNoIOInTx proves that a preloaded input makes
// SyncDesignLanding read neither the design document, the companion plan, nor the design
// index inside the write transaction: the root is absent and the index command would leave
// a marker if it ran.
func TestSyncDesignLandingPreloadedDoesNoIOInTx(t *testing.T) {
	s := syncStore(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "absent-root")
	marker := filepath.Join(dir, "index-command-ran")
	cmd := writeStubCommand(t, dir, "index-stub.sh", "touch "+marker+"\ncat <<'EOF'\n"+preloadTestIndex+"\nEOF\n")
	idx := vantage.ParseIndex([]byte(preloadTestIndex), "preload-no-io")
	content := []byte("---\ntitle: \"Preloaded\"\nstage: DESIGN\n---\n# Preloaded\n")

	var rep item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		rep, err = item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			Root:         root,
			DocPath:      "docs/design/preloaded.md",
			DocContent:   content,
			Index:        &idx,
			QuestionsCmd: []string{cmd},
			Preloaded:    true,
		})
		return err
	}); err != nil {
		t.Fatalf("preloaded SyncDesignLanding: %v", err)
	}
	if len(rep.Created) != 1 || rep.Created[0] != "item-design-design-preloaded" {
		t.Fatalf("preloaded SyncDesignLanding created = %v", rep.Created)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("preloaded SyncDesignLanding ran the index command inside the write transaction")
	}
}

// TestSyncDesignLandingPreloadedRequiresIndex refuses a preloaded input without its index
// rather than reading one under the write lock.
func TestSyncDesignLandingPreloadedRequiresIndex(t *testing.T) {
	s := syncStore(t)
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:    "docs/design/preloaded.md",
			DocContent: []byte("# Preloaded\n"),
			Preloaded:  true,
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "requires its design index") {
		t.Fatalf("preloaded input without index: err = %v", err)
	}
}

// TestPreloadDesignLandingFeedsCompetingWriterPromptly preloads a design landing, then runs
// its write transaction while a competing control write opens its own handle. The index
// command blocks until the control write has finished, so the test fails if the sync
// performed index I/O under the write lock.
func TestPreloadDesignLandingFeedsCompetingWriterPromptly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(root, "docs", "design"), 0o700); err != nil {
		t.Fatal(err)
	}
	doc := "---\ntitle: \"Preloaded\"\nstage: DESIGN\n---\n# Preloaded\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "design", "preloaded.md"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := writeStubCommand(t, dir, "index-stub.sh", "cat <<'EOF'\n"+preloadTestIndex+"\nEOF\n")

	in, skip, err := item.PreloadDesignLanding(ctx, root, "docs/design/preloaded.md", "item-origin", []string{cmd})
	if err != nil || skip {
		t.Fatalf("PreloadDesignLanding: skip=%v err=%v", skip, err)
	}
	if !in.Preloaded || in.Index == nil || len(in.DocContent) == 0 {
		t.Fatalf("PreloadDesignLanding input not preloaded: %+v", in)
	}

	s := syncStore(t)
	syncDone := make(chan error, 1)
	go func() {
		syncDone <- s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SyncDesignLanding(ctx, tx, in)
			return err
		})
	}()
	control, err := store.Open(ctx, s.Path(), true)
	if err != nil {
		t.Fatalf("open control store: %v", err)
	}
	defer control.Close()
	controlDone := make(chan error, 1)
	go func() {
		controlDone <- control.WriteTx(ctx, func(tx *store.Tx) error { return nil })
	}()
	select {
	case err := <-controlDone:
		if err != nil {
			t.Fatalf("control write: %v", err)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("control write blocked behind design landing sync")
	}
	select {
	case err := <-syncDone:
		if err != nil {
			t.Fatalf("design landing sync: %v", err)
		}
	case <-time.After(5 * time.Minute):
		t.Fatal("design landing sync did not finish")
	}
}

// TestPreloadDesignLandingSkipsIneligibleTargets answers skip without reading anything for
// plans, roadmaps and non-Markdown paths.
func TestPreloadDesignLandingSkipsIneligibleTargets(t *testing.T) {
	for _, p := range []string{"docs/design/x-plan.md", "docs/roadmap.md", "docs/design/x.txt"} {
		_, skip, err := item.PreloadDesignLanding(context.Background(), filepath.Join(t.TempDir(), "absent"), p, "item-origin", nil)
		if err != nil || !skip {
			t.Fatalf("PreloadDesignLanding(%s): skip=%v err=%v, want skip", p, skip, err)
		}
	}
}

func writeStubCommand(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

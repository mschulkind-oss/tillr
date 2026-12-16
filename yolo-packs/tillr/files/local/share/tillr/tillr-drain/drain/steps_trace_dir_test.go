package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestProcessStepsRunSetsTraceDirForLandingRuns(t *testing.T) {
	t.Run("defaults to runOutputDir when ChildEnv omits TILLR_TRACE_DIR", func(t *testing.T) {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "repo")
		laneRoot := filepath.Join(tmp, "lanes")
		storePath := filepath.Join(tmp, "state.db")
		for _, d := range []string{root, laneRoot} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if db, err := store.InitFixture(context.Background(), storePath); err != nil {
			t.Fatal(err)
		} else {
			db.Close()
		}
		traceCapture := filepath.Join(tmp, "captured-trace-dir.txt")
		fakeRunBin := filepath.Join(tmp, "fake-tillr-run")
		script := "#!/bin/sh\nprintf '%s' \"${TILLR_TRACE_DIR:-}\" > '" + traceCapture + "'\n"
		if err := os.WriteFile(fakeRunBin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TILLR_TRACE_DIR", "/stale/inherited/trace")

		s := &ProcessSteps{
			Root:     root,
			Store:    storePath,
			LaneRoot: laneRoot,
			RunBin:   fakeRunBin,
			Now:      func() time.Time { return time.Date(2026, 12, 16, 19, 0, 0, 0, time.UTC) },
		}
		req := run.Request{
			RunID:      "run-landing-trace-test",
			ItemID:     "item-1",
			LaneID:     "lane-1",
			Backend:    "agy",
			Command:    []string{"/bin/true"},
			WorkingDir: root,
		}
		_, _, _ = s.Run(context.Background(), req)
		gotBytes, err := os.ReadFile(traceCapture)
		if err != nil {
			t.Fatalf("read captured trace dir: %v", err)
		}
		want, err := filepath.Abs(s.runOutputDir(req.RunID))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(gotBytes)); got != want {
			t.Fatalf("TILLR_TRACE_DIR = %q, want %q", got, want)
		}
		if info, err := os.Stat(want); err != nil || !info.IsDir() {
			t.Fatalf("expected trace dir %q to exist: %v", want, err)
		}
	})

	t.Run("preserves explicit TILLR_TRACE_DIR from ChildEnv", func(t *testing.T) {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "repo")
		laneRoot := filepath.Join(tmp, "lanes")
		storePath := filepath.Join(tmp, "state.db")
		explicit := filepath.Join(tmp, "explicit-trace")
		for _, d := range []string{root, laneRoot, explicit} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if db, err := store.InitFixture(context.Background(), storePath); err != nil {
			t.Fatal(err)
		} else {
			db.Close()
		}
		traceCapture := filepath.Join(tmp, "captured-trace-dir.txt")
		fakeRunBin := filepath.Join(tmp, "fake-tillr-run")
		script := "#!/bin/sh\nprintf '%s' \"${TILLR_TRACE_DIR:-}\" > '" + traceCapture + "'\n"
		if err := os.WriteFile(fakeRunBin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		s := &ProcessSteps{
			Root:     root,
			Store:    storePath,
			LaneRoot: laneRoot,
			RunBin:   fakeRunBin,
			ChildEnv: []string{"TILLR_TRACE_DIR=" + explicit},
			Now:      func() time.Time { return time.Date(2026, 12, 16, 19, 0, 0, 0, time.UTC) },
		}
		req := run.Request{
			RunID:      "run-landing-explicit-trace",
			ItemID:     "item-1",
			LaneID:     "lane-1",
			Backend:    "agy",
			Command:    []string{"/bin/true"},
			WorkingDir: root,
		}
		_, _, _ = s.Run(context.Background(), req)
		gotBytes, err := os.ReadFile(traceCapture)
		if err != nil {
			t.Fatalf("read captured trace dir: %v", err)
		}
		if got := strings.TrimSpace(string(gotBytes)); got != explicit {
			t.Fatalf("TILLR_TRACE_DIR = %q, want %q", got, explicit)
		}
	})
}

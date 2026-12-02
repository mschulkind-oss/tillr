package drain_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/store"
)

func setupPlainBoundaryWorkflow(t *testing.T, f *loopFixture, wfName, wfJSON, adapterScript string) {
	t.Helper()
	f.policy.Seats = map[string]string{"build": "fixture"}
	f.policy.SeatLists = map[string][]string{"build": {"fixture"}}
	backend := f.policy.Backends["fixture"]
	backend.Adapter = stub(t, "plain-adapter", adapterScript)
	f.policy.Backends["fixture"] = backend
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.root, "config/tillr/workflows/"+wfName+".json"), wfJSON)
	s, err := store.Open(context.Background(), f.store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow=? WHERE item_id='finding'`, wfName)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPlainBoundaryHostMutationAndAllowedWrites(t *testing.T) {
	t.Run("allowed-writes-pass-and-persist-brackets", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"evidence checked","resolves_via":"doc:evidence.md"}'`, true)
		// Create an idle sibling lane to verify it is watched without false positives.
		idleLane := filepath.Join(f.laneRoot, "lane-2")
		if err := os.MkdirAll(idleLane, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(idleLane, "keep.txt"), "untouched")
		script := `set -eu
laneDir="$(dirname "$PWD")"
mkdir -p "$laneDir/scratch/$TILLR_RUN_ID" "$laneDir/durable/$TILLR_RUN_ID"
printf 'ok\n' > "$laneDir/scratch/$TILLR_RUN_ID/note.txt"
printf 'ok\n' > "$laneDir/durable/$TILLR_RUN_ID/legacy.txt"
printf 'work\n' > "$PWD/output.txt"
printf 'RESULT: done\n'`
		setupPlainBoundaryWorkflow(t, &f, "plain@v1", `{"name":"plain","version":1,"stages":[{"id":"build","kind":"agent","seat":"build","access":"write"}],"edges":[]}`, script)

		result, err := f.newLoopWith(t, 1, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		if result.Stop != drain.StopQueueDrained {
			t.Fatalf("stop = %q, want %q (detail=%s)", result.Stop, drain.StopQueueDrained, result.Detail)
		}
		assertHookReceipt(t, f)

		loopDir := filepath.Join(f.root, ".tillr", "loop")
		entries, err := os.ReadDir(loopDir)
		if err != nil {
			t.Fatal(err)
		}
		foundBefore, foundAfter := false, false
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), "run-") {
				continue
			}
			if _, err := os.Stat(filepath.Join(loopDir, e.Name(), "boundary.before.json")); err == nil {
				foundBefore = true
			}
			if _, err := os.Stat(filepath.Join(loopDir, e.Name(), "boundary.after.json")); err == nil {
				foundAfter = true
			}
		}
		if !foundBefore || !foundAfter {
			t.Fatalf("expected boundary.before.json and boundary.after.json under %s", loopDir)
		}
	})

	t.Run("root-definition-mutation-stops-with-host-boundary-violation", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"ok","resolves_via":"doc:e.md"}'`, true)
		defPath := filepath.Join(f.root, "definition.json")
		writeFile(t, defPath, `{"name":"orig"}`)
		script := fmt.Sprintf(`set -eu
printf '{"name":"tampered"}\n' > %q
printf 'RESULT: done\n'`, defPath)
		setupPlainBoundaryWorkflow(t, &f, "plain@v1", `{"name":"plain","version":1,"stages":[{"id":"build","kind":"agent","seat":"build","access":"write"}],"edges":[]}`, script)

		result, err := f.newLoopWith(t, 1, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		if result.Stop != drain.StopQueueDrained {
			t.Fatalf("stop = %q, want %q", result.Stop, drain.StopQueueDrained)
		}
		fault := faultOf(t, f.store, "finding")
		if fault.Reason != drain.StopHostBoundaryViolation || !strings.Contains(fault.Detail, "definition.json") {
			t.Fatalf("fault = %+v, want %s naming definition.json", fault, drain.StopHostBoundaryViolation)
		}
	})

	t.Run("idle-sibling-lane-mutation-stops-with-host-boundary-violation", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"ok","resolves_via":"doc:e.md"}'`, true)
		idleLane := filepath.Join(f.laneRoot, "lane-2")
		if err := os.MkdirAll(idleLane, 0o755); err != nil {
			t.Fatal(err)
		}
		idleFile := filepath.Join(idleLane, "state.txt")
		writeFile(t, idleFile, "clean")
		script := fmt.Sprintf(`set -eu
printf 'dirty\n' > %q
printf 'RESULT: done\n'`, idleFile)
		setupPlainBoundaryWorkflow(t, &f, "plain@v1", `{"name":"plain","version":1,"stages":[{"id":"build","kind":"agent","seat":"build","access":"write"}],"edges":[]}`, script)

		result, err := f.newLoopWith(t, 2, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		if result.Stop != drain.StopQueueDrained {
			t.Fatalf("stop = %q, want %q", result.Stop, drain.StopQueueDrained)
		}
		fault := faultOf(t, f.store, "finding")
		if fault.Reason != drain.StopHostBoundaryViolation || !strings.Contains(fault.Detail, "state.txt") {
			t.Fatalf("fault = %+v, want %s naming state.txt", fault, drain.StopHostBoundaryViolation)
		}
	})
}

func TestPlainBoundaryReadOnlySingleAndParallelRestoration(t *testing.T) {
	t.Run("single-read-only-node-refused-and-restored", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"ok","resolves_via":"doc:e.md"}'`, true)
		workDir := filepath.Join(f.laneRoot, "lane-1", drain.PlainDir)
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		keepFile := filepath.Join(workDir, "keep.txt")
		writeFile(t, keepFile, "original-content")

		script := `set -eu
printf 'corrupted\n' > "$PWD/keep.txt"
printf 'extra\n' > "$PWD/extra.txt"
printf 'RESULT: done\n'`
		setupPlainBoundaryWorkflow(t, &f, "ro@v1", `{"name":"ro","version":1,"stages":[{"id":"inspect","kind":"agent","seat":"build","access":"read_only"}],"edges":[]}`, script)

		_, err := f.newLoopWith(t, 1, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		got, err := os.ReadFile(keepFile)
		if err != nil || string(got) != "original-content" {
			t.Fatalf("keep.txt not restored: got=%q err=%v", string(got), err)
		}
		if _, err := os.Stat(filepath.Join(workDir, "extra.txt")); !os.IsNotExist(err) {
			t.Fatalf("extra.txt was not removed on restore: err=%v", err)
		}
		refusals := refusalsOf(t, eventsOf(t, f.store))
		if len(refusals) == 0 || refusals[0].step != drain.RefusalFence {
			t.Fatalf("expected RefusalFence refusal, got %+v", refusals)
		}
		if detail := refusalDetailOf(t, f.store); !strings.Contains(detail, drain.ScopeEscape) || !strings.Contains(detail, "read_only") {
			t.Fatalf("expected %s detail, got %q", drain.ScopeEscape, detail)
		}
	})

	t.Run("parallel-read-only-group-refused-and-restored", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"ok","resolves_via":"doc:e.md"}'`, true)
		workDir := filepath.Join(f.laneRoot, "lane-1", drain.PlainDir)
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		keepFile := filepath.Join(workDir, "keep.txt")
		writeFile(t, keepFile, "parallel-original")

		script := `set -eu
if [ "${TILLR_NODE_ID-}" = "second" ]; then
  printf 'mutated\n' > "$PWD/keep.txt"
fi
printf 'RESULT: done\n'`
		setupPlainBoundaryWorkflow(t, &f, "ro-par@v1", `{"name":"ro-par","version":1,"stages":[{"id":"first","kind":"agent","seat":"build","access":"read_only"},{"id":"second","kind":"agent","seat":"build","access":"read_only"}],"edges":[]}`, script)

		_, err := f.newLoopWith(t, 1, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		got, err := os.ReadFile(keepFile)
		if err != nil || string(got) != "parallel-original" {
			t.Fatalf("keep.txt not restored: got=%q err=%v", string(got), err)
		}
		refusals := refusalsOf(t, eventsOf(t, f.store))
		if len(refusals) == 0 || refusals[0].step != drain.RefusalFence {
			t.Fatalf("expected RefusalFence refusal, got %+v", refusals)
		}
		if detail := refusalDetailOf(t, f.store); !strings.Contains(detail, drain.ScopeEscape) || !strings.Contains(detail, "read_only") {
			t.Fatalf("expected %s detail, got %q", drain.ScopeEscape, detail)
		}
	})
}

func TestPlainBoundaryWriteScopeAndSymlinkEscapeRefusal(t *testing.T) {
	t.Run("write-scope-escape-refused", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"ok","resolves_via":"doc:e.md"}'`, true)
		script := `set -eu
mkdir -p "$PWD/docs"
printf 'ok\n' > "$PWD/docs/a.md"
printf 'escape\n' > "$PWD/outside.txt"
printf 'RESULT: done\n'`
		setupPlainBoundaryWorkflow(t, &f, "ws@v1", `{"name":"ws","version":1,"stages":[{"id":"build","kind":"agent","seat":"build","access":"write","write_scope":["docs"]}],"edges":[]}`, script)

		_, err := f.newLoopWith(t, 1, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		refusals := refusalsOf(t, eventsOf(t, f.store))
		if len(refusals) == 0 || refusals[0].step != drain.RefusalFence {
			t.Fatalf("expected RefusalFence refusal, got %+v", refusals)
		}
		fault := faultOf(t, f.store, "finding")
		_ = fault
		if detail := refusalDetailOf(t, f.store); !strings.Contains(detail, drain.ScopeEscape) || !strings.Contains(detail, "outside write_scope") {
			t.Fatalf("expected %s detail for write_scope, got %q", drain.ScopeEscape, detail)
		}
	})

	t.Run("symlink-escape-refused", func(t *testing.T) {
		f, steps, stager := hookFixture(t, `echo '{"state":"confirmed","reason":"ok","resolves_via":"doc:e.md"}'`, true)
		script := `set -eu
mkdir -p "$PWD/docs"
ln -s /etc/passwd "$PWD/docs/leak"
printf 'RESULT: done\n'`
		setupPlainBoundaryWorkflow(t, &f, "sym@v1", `{"name":"sym","version":1,"stages":[{"id":"build","kind":"agent","seat":"build","access":"write","write_scope":["docs"]}],"edges":[]}`, script)

		_, err := f.newLoopWith(t, 1, steps, stager, os.Stderr).Run(context.Background())
		if err != nil {
			t.Fatalf("loop failed: %v", err)
		}
		refusals := refusalsOf(t, eventsOf(t, f.store))
		if len(refusals) == 0 || refusals[0].step != drain.RefusalFence {
			t.Fatalf("expected RefusalFence refusal, got %+v", refusals)
		}
		if detail := refusalDetailOf(t, f.store); !strings.Contains(detail, drain.ScopeEscape) || !strings.Contains(detail, "escapes") {
			t.Fatalf("expected %s detail for symlink escape, got %q", drain.ScopeEscape, detail)
		}
	})
}

func refusalDetailOf(t *testing.T, dbPath string) string {
	t.Helper()
	for _, e := range eventsOf(t, dbPath) {
		if e.Kind != drain.RefusalKind {
			continue
		}
		if detail, _ := eventPayload(t, e)["detail"].(string); detail != "" {
			return detail
		}
	}
	return ""
}

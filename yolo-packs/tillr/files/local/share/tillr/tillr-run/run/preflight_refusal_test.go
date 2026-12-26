package run_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// sideDutyFailures returns the side-duty ids with an active failure event for the run
// fixture: a failed event with no later cleared event for the same duty.
func sideDutyFailures(t *testing.T, s *store.Store) []string {
	t.Helper()
	var ids []string
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT object_id FROM events WHERE kind = 'run.side-duty-failed' AND seq > COALESCE((SELECT MAX(c.seq) FROM events c WHERE c.kind = 'run.side-duty-cleared' AND c.object_id = events.object_id), 0) ORDER BY object_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// writePreflightLane stages a pi lane whose brief carries a saved-words byte count that does
// not match its suffix, so run-pi refuses it in preflight_brief before any provider session.
func writePreflightLane(t *testing.T, laneDir string, brief string) {
	t.Helper()
	files := map[string]string{
		"brief.md":          brief,
		"brace-literals":    "0\n",
		"base_sha":          strings.Repeat("0", 40) + "\n",
		"ending-capability": "footer\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// preflightAdapter names one adapter whose brief preflight refuses a brief: its run script,
// the backend value staging supplies, and the harness binary a provider session would start.
type preflightAdapter struct {
	name    string
	script  string
	harness string
}

// TestPreflightRefusalRecordsNoExtractionAlarms stages a brief that its adapter refuses in
// preflight_brief, for pi and for claude. The refusal must stay visible, the run must end as a
// plain exit 2 with no usage, and no extraction alarm may be recorded, because no provider
// session ever started.
func TestPreflightRefusalRecordsNoExtractionAlarms(t *testing.T) {
	adapters := []preflightAdapter{
		{name: "pi", script: "pi/run-pi", harness: "pi"},
		{name: "claude", script: "claude/run-claude", harness: "claude"},
	}
	for _, a := range adapters {
		t.Run(a.name, func(t *testing.T) {
			ensureTestRunBin(t)
			s, root := leaseFixture(t)
			laneRoot := filepath.Join(root, "lanes")
			laneDir := filepath.Join(laneRoot, "lane-1")
			workDir := filepath.Join(laneDir, "worktree")
			binDir := filepath.Join(root, "bin")
			for _, d := range []string{workDir, binDir} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// The saved-words heading claims 999 bytes; the suffix is far shorter, so the brief is
			// refused before the harness is resolved or launched.
			brief := minimalPiBrief + "\n## Saved request words (verbatim; 999 bytes)\nwords\n"
			writePreflightLane(t, laneDir, brief)
			// A fake harness that would produce a provider stream: it must never run.
			fakeHarness := "#!/bin/sh\nprintf '%s\\n' 'provider must not start' >&2\nexit 0\n"
			if err := os.WriteFile(filepath.Join(binDir, a.harness), []byte(fakeHarness), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())

			backendsDir, err := filepath.Abs("../backends")
			if err != nil {
				t.Fatal(err)
			}
			runID := "run-" + a.name + "-preflight"
			env, err := run.Exec(context.Background(), s, run.Request{
				RunID:      runID,
				ItemID:     "item-1",
				LaneID:     "lane-1",
				Backend:    a.name,
				WorkingDir: "worktree",
				Command:    []string{filepath.Join(backendsDir, a.script), "--backend", a.name, "--model", "fixture/model", "--effort", "low"},
			}, run.ExecOptions{
				LaneRoot:    laneRoot,
				BackendsDir: backendsDir,
				Now:         time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			var rec run.Record
			if err := json.Unmarshal(env.Payload, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.ExitCode == nil || *rec.ExitCode != 2 {
				t.Fatalf("preflight refusal exit = %v, want 2", rec.ExitCode)
			}
			// The refusal stays visible in the run log, and the marker keeps its message.
			rawLog, err := os.ReadFile(filepath.Join(laneDir, runID+".log"))
			if err != nil || !strings.Contains(string(rawLog), "refused: the brief") {
				t.Fatalf("refusal missing from run log: %v %q", err, rawLog)
			}
			marker, err := os.ReadFile(filepath.Join(run.ScratchDir(laneDir, runID), "side-duties", run.PreflightRefusedFile))
			if err != nil || !strings.Contains(string(marker), "saved words byte count") {
				t.Fatalf("preflight marker missing or wrong: %v %q", err, marker)
			}
			if rec.Usage != nil {
				t.Fatalf("refused run carries usage %+v, want none", rec.Usage)
			}
			if active := sideDutyFailures(t, s); len(active) != 0 {
				t.Fatalf("preflight refusal recorded extraction alarms: %v", active)
			}
		})
	}
}

func TestPiExitTwoAfterProviderActivityStillRecordsAlarms(t *testing.T) {
	ensureTestRunBin(t)
	s, root := leaseFixture(t)
	laneRoot := filepath.Join(root, "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	workDir := filepath.Join(laneDir, "worktree")
	binDir := filepath.Join(root, "bin")
	for _, d := range []string{workDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writePreflightLane(t, laneDir, minimalPiBrief)
	// A brief that passes preflight, then a provider session that exits 2 with no usage: an
	// exit code alone must not exempt it from extraction reporting.
	fakePi := "#!/bin/sh\nprintf '%s\\n' '{\"type\":\"turn_start\"}' '{\"type\":\"request_start\",\"timestamp\":1795365026487}'\nexit 2\n"
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte(fakePi), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())

	backendsDir, err := filepath.Abs("../backends")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Exec(context.Background(), s, run.Request{
		RunID:      "run-pi-provider-exit2",
		ItemID:     "item-1",
		LaneID:     "lane-1",
		Backend:    "pi",
		WorkingDir: "worktree",
		Command:    []string{filepath.Join(backendsDir, "pi", "run-pi"), "--backend", "pi", "--model", "fixture/model", "--effort", "low"},
	}, run.ExecOptions{
		LaneRoot:    laneRoot,
		BackendsDir: backendsDir,
		Now:         time.Date(2026, 12, 23, 12, 1, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if active := sideDutyFailures(t, s); len(active) == 0 {
		t.Fatal("exit 2 after provider activity recorded no extraction alarm")
	}
}

func TestAgyPreTurnRefusalRecordsNoExtractionAlarms(t *testing.T) {
	ensureTestRunBin(t)
	s, root := leaseFixture(t)
	laneRoot := filepath.Join(root, "lanes")
	laneDir := filepath.Join(laneRoot, "lane-1")
	workDir := filepath.Join(laneDir, "worktree")
	binDir := filepath.Join(root, "bin")
	for _, d := range []string{workDir, binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writePreflightLane(t, laneDir, minimalPiBrief)
	// Fake agy that must never start because mktemp fails before the first turn.
	fakeAgy := "#!/bin/sh\nprintf '%s\\n' 'provider must not start' >&2\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "agy"), []byte(fakeAgy), 0o755); err != nil {
		t.Fatal(err)
	}
	// Fake mktemp that fails with EROFS before agy is ever launched.
	fakeMktemp := "#!/bin/sh\nprintf '%s\\n' 'mktemp: Read-only file system' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "mktemp"), []byte(fakeMktemp), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TILLR_TRACE_DIR", filepath.Join(root, "trace"))

	backendsDir, err := filepath.Abs("../backends")
	if err != nil {
		t.Fatal(err)
	}
	runID := "run-agy-mktemp-refusal"
	env, err := run.Exec(context.Background(), s, run.Request{
		RunID:          runID,
		ItemID:         "item-1",
		LaneID:         "lane-1",
		Backend:        "agy",
		WorkingDir:     "worktree",
		EndingContract: `{"kind":"finish_node","required_tools":["finish_node"]}`,
		Command:        []string{filepath.Join(backendsDir, "agy", "run-agy"), "--backend", "agy", "--model", "fixture/model"},
	}, run.ExecOptions{
		LaneRoot:    laneRoot,
		BackendsDir: backendsDir,
		Now:         time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var rec run.Record
	if err := json.Unmarshal(env.Payload, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.ExitCode == nil || *rec.ExitCode != 2 {
		got := -1
		if rec.ExitCode != nil {
			got = *rec.ExitCode
		}
		rawLog, _ := os.ReadFile(filepath.Join(laneDir, runID+".log"))
		t.Fatalf("pre-turn refusal exit = %d, want 2 (log=%q)", got, string(rawLog))
	}
	marker, err := os.ReadFile(filepath.Join(run.ScratchDir(laneDir, runID), "side-duties", run.PreflightRefusedFile))
	if err != nil || !strings.Contains(string(marker), "cannot create scratch file") {
		t.Fatalf("preflight marker missing or wrong: %v %q", err, marker)
	}
	if active := sideDutyFailures(t, s); len(active) != 0 {
		t.Fatalf("pre-turn agy refusal recorded extraction alarms: %v", active)
	}
}

package rewritehistory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
)

func pendingEv(kind, runID, payload string) event.Event {
	id := runID
	return event.Event{Kind: kind, ObjectID: &id, Payload: json.RawMessage(payload)}
}

const pendingDispatch = `{"base_sha":"B1","decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":"run-1","worktree":"wt"}}}`

func candidateWrap(body string) string { return `{"candidate":` + body + `}` }

// Each candidate-bearing hold, lane, and advance event binds its embedded candidate.
func TestFoldBindsEmbeddedCandidatePerKind(t *testing.T) {
	t.Parallel()
	cand := `{"base_sha":"B2","head_sha":"H2","worker_head_sha":"W2","retirement_tree_sha":"T2"}`
	for _, kind := range []string{"drain.red-cap", "drain.gate-stall", "drain.candidate-lane", "drain.candidate-release-started", "drain.candidate-assigned", "drain.trunk-path-dirty"} {
		t.Run(kind, func(t *testing.T) {
			got := foldPendingCandidates([]event.Event{
				pendingEv("drain.node-advanced", "run-1", pendingDispatch),
				pendingEv(kind, "run-1", candidateWrap(cand)),
			})["run-1"]
			if got == nil || !got.HasCandidate || got.HeadSHA != "H2" || got.WorkerHeadSHA != "W2" || got.CandidateRaw["retirement_tree_sha"] != "T2" {
				t.Fatalf("%s did not bind candidate: %+v", kind, got)
			}
			if got.ItemID != "item-1" || got.RunID != "run-1" {
				t.Errorf("dispatch identity lost: %+v", got)
			}
		})
	}
}

// A flat retirement payload binds the candidate directly.
func TestFoldBindsFlatRetirement(t *testing.T) {
	t.Parallel()
	got := foldPendingCandidates([]event.Event{
		pendingEv("drain.node-advanced", "run-1", pendingDispatch),
		pendingEv("drain.retirement", "run-1", `{"head_sha":"H3","worker_head_sha":"W3"}`),
	})["run-1"]
	if got == nil || got.HeadSHA != "H3" || got.WorkerHeadSHA != "W3" {
		t.Fatalf("retirement did not bind: %+v", got)
	}
}

// An advance that restates no candidate keeps the carried one rather than reverting it.
func TestFoldAdvanceWithoutCandidateKeepsCarried(t *testing.T) {
	t.Parallel()
	got := foldPendingCandidates([]event.Event{
		pendingEv("drain.node-advanced", "run-1", pendingDispatch),
		pendingEv("drain.red-cap", "run-1", candidateWrap(`{"base_sha":"B2","head_sha":"H2"}`)),
		pendingEv("drain.graph-changed", "run-1", pendingDispatch),
	})["run-1"]
	if got == nil || got.HeadSHA != "H2" || !got.HasCandidate {
		t.Fatalf("advance reverted the candidate: %+v", got)
	}
}

// A trunk-path-dirty hold after candidate-discarded is ignored; one before it still binds.
func TestFoldDirtyHoldRespectsDiscard(t *testing.T) {
	t.Parallel()
	got := foldPendingCandidates([]event.Event{
		pendingEv("drain.node-advanced", "run-1", pendingDispatch),
		pendingEv("drain.trunk-path-dirty", "run-1", candidateWrap(`{"head_sha":"H-before"}`)),
		pendingEv("drain.candidate-discarded", "run-1", `{}`),
		pendingEv("drain.trunk-path-dirty", "run-1", candidateWrap(`{"head_sha":"H-after"}`)),
	})["run-1"]
	if got == nil || got.HeadSHA != "H-before" || !got.Done {
		t.Fatalf("dirty hold after discard applied or discard not honoured: %+v", got)
	}
}

// The merge keeps keys a later partial candidate does not restate.
func TestApplyCandidateMapMergesNonDestructively(t *testing.T) {
	t.Parallel()
	info := &pendingCandidateInfo{}
	applyCandidateMap(info, map[string]any{"base_sha": "B", "retirement_tree_sha": "T"})
	applyCandidateMap(info, map[string]any{"head_sha": "H"})
	if info.CandidateRaw["retirement_tree_sha"] != "T" || info.CandidateRaw["base_sha"] != "B" || info.HeadSHA != "H" {
		t.Fatalf("merge dropped keys: %+v raw=%v", info, info.CandidateRaw)
	}
}

// Archive moves the gate plan and verdict aside, removes stale detached files, and is
// tolerant of absent files.
func TestArchiveStaleGateRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"gate.verdict.json", "gate.plan.json", "gate.face.json", "gate.done.json", "gate.detached.json", "gate.spec.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := archiveStaleGateRecords(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gate.verdict.pre-rewrite.json", "gate.plan.pre-rewrite.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s not archived: %v", name, err)
		}
	}
	for _, name := range []string{"gate.verdict.json", "gate.plan.json", "gate.face.json", "gate.done.json", "gate.detached.json", "gate.spec.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s still present: %v", name, err)
		}
	}
	if err := archiveStaleGateRecords(dir); err != nil {
		t.Fatalf("second run over absent files: %v", err)
	}
}

// Rewrite planning selects one operative run per item, so an old attempt cannot replay a
// candidate or snapshot a worktree after a newer attempt has superseded it.
func TestLatestPendingRunsByItemSkipsSupersededAttempts(t *testing.T) {
	t.Parallel()
	events := []event.Event{
		pendingEv("drain.node-advanced", "run-old", `{"base_sha":"B1","decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":"run-old","worktree":"item-1/worktree"}},"candidate":{"head_sha":"OLD-HEAD"}}`),
		pendingEv("drain.node-advanced", "run-new", `{"base_sha":"B2","decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":"run-new","worktree":"item-1/worktree"}}}`),
		pendingEv("drain.node-advanced", "run-other", `{"base_sha":"B3","decision":{"item_id":"item-2","lane_id":"lane-2","run_request":{"run_id":"run-other","worktree":"item-2/worktree"}}}`),
	}
	events[0].Seq = 10
	events[1].Seq = 20
	events[2].Seq = 15

	got := latestPendingRunsByItem(foldPendingCandidates(events))
	if len(got) != 2 {
		t.Fatalf("latest pending runs = %d, want 2: %+v", len(got), got)
	}
	byItem := map[string]*pendingCandidateInfo{}
	for _, info := range got {
		byItem[info.ItemID] = info
	}
	if byItem["item-1"] == nil || byItem["item-1"].RunID != "run-new" || byItem["item-1"].HasCandidate {
		t.Fatalf("item-1 did not select clean newer run: %+v", byItem["item-1"])
	}
	if byItem["item-2"] == nil || byItem["item-2"].RunID != "run-other" {
		t.Fatalf("independent item was dropped: %+v", byItem["item-2"])
	}
}

// A completed latest attempt suppresses an older dirty attempt at the same item worktree.
func TestLatestPendingRunsByItemHonorsLatestCompletion(t *testing.T) {
	t.Parallel()
	events := []event.Event{
		pendingEv("drain.node-advanced", "run-old", pendingDispatch),
		pendingEv("drain.node-advanced", "run-new", `{"base_sha":"B2","decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":"run-new","worktree":"wt"}}}`),
		pendingEv("drain.examined", "run-new", `{}`),
	}
	events[0].Seq = 1
	events[1].Seq = 2
	events[2].Seq = 3

	got := latestPendingRunsByItem(foldPendingCandidates(events))
	if len(got) != 1 || got[0].RunID != "run-new" || !got[0].Done {
		t.Fatalf("latest completed run was not retained: %+v", got)
	}
}

// A non-ErrNotExist failure is surfaced, not swallowed: a regular file cannot hold run records.
func TestArchiveStaleGateRecordsSurfacesErrors(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := archiveStaleGateRecords(file); err == nil {
		t.Fatal("archive over a non-directory returned nil")
	}
}

// A node or graph advance that carries an embedded candidate binds it; one that omits it keeps
// the carried candidate, and a later advance with a candidate replaces the bindings it restates.
func TestFoldAdvanceBindsEmbeddedCandidate(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"drain.node-advanced", "drain.graph-changed"} {
		t.Run(kind, func(t *testing.T) {
			got := foldPendingCandidates([]event.Event{
				pendingEv("drain.node-advanced", "run-1", pendingDispatch),
				pendingEv(kind, "run-1", `{"base_sha":"B2","decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":"run-1","worktree":"wt"}},"candidate":{"base_sha":"B2","head_sha":"H2","worker_head_sha":"W2"}}`),
			})["run-1"]
			if got == nil || !got.HasCandidate || got.HeadSHA != "H2" || got.WorkerHeadSHA != "W2" || got.BaseSHA != "B2" {
				t.Fatalf("%s did not bind embedded candidate: %+v", kind, got)
			}
			if got.ItemID != "item-1" || got.RunID != "run-1" {
				t.Errorf("dispatch identity lost: %+v", got)
			}
		})
	}
	replaced := foldPendingCandidates([]event.Event{
		pendingEv("drain.node-advanced", "run-1", pendingDispatch),
		pendingEv("drain.red-cap", "run-1", candidateWrap(`{"base_sha":"B2","head_sha":"H2"}`)),
		pendingEv("drain.graph-changed", "run-1", `{"decision":{"item_id":"item-1","lane_id":"lane-1","run_request":{"run_id":"run-1","worktree":"wt"}},"candidate":{"head_sha":"H3"}}`),
		pendingEv("drain.graph-changed", "run-1", pendingDispatch),
	})["run-1"]
	if replaced == nil || replaced.HeadSHA != "H3" || !replaced.HasCandidate {
		t.Fatalf("embedded candidate not applied before a bare advance: %+v", replaced)
	}
}

package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestResolveBlockedOnTargetChainAndExternalRootDrain(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-ext")
	installQuestionGatedDefinition(t, f)
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/a.md"), "---\nstage: DESIGN\n---\n# A\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/b.md"), "---\nstage: DESIGN\n---\n# B\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/ext.md"), "---\nstage: DESIGN\n---\n# Ext\n")
	runGit(t, f.root, "add", "docs")
	runGit(t, f.root, "commit", "-qm", "add design docs")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, "docs/design/a.md", "item-a"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, "docs/design/ext.md", "item-ext")
		return err
	})

	tick := Pass{Root: f.root, StorePath: f.storePath, Now: "2026-12-03T00:00:00Z", ItemWorktrees: true}

	raw := `{
		"index": {
			"documents": [
				{
					"path": "docs/design/a.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-1",
						"state": "open",
						"title": "Question A1",
						"blockedOn": [{"kind": "target", "target": "docs/design/b.md", "fragment": "OQ-2"}]
					}]
				},
				{
					"path": "docs/design/b.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-2",
						"state": "open",
						"title": "Question B2",
						"blockedOn": [{"kind": "external", "name": "owner-ready-to-run-a-round"}]
					}]
				},
				{
					"path": "docs/design/ext.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-3",
						"state": "open",
						"title": "Question Ext",
						"blockedOn": [{"kind": "external", "name": "owner-taking-out-of-icebox"}]
					}]
				}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(raw), "test-index")
	if err := idx.Err(); err != nil {
		t.Fatal(err)
	}
	decs := planDecisions(t, f.storePath, tick, l.cfg.Policy, vantage.Preloaded(f.root, idx))
	if got := decs["item-a"]; got.Action != ActionHold || got.Reason != ReasonQuestionBlocked || !strings.Contains(got.DeferredBy, "docs/design/b.md#OQ-2") || !strings.Contains(got.DeferredBy, "owner-ready-to-run-a-round") {
		t.Fatalf("item-a = %+v, want hold %q naming b.md#OQ-2 and external root", got, ReasonQuestionBlocked)
	}
	if got := decs["item-ext"]; got.Action != ActionHold || got.Reason != ReasonQuestionBlockedExternal || !strings.Contains(got.DeferredBy, "owner-taking-out-of-icebox") {
		t.Fatalf("item-ext = %+v, want hold %q naming external", got, ReasonQuestionBlockedExternal)
	}

	// OQ-DDQ2 Option A: answering b.md#OQ-2 moves item-a from question-blocked to question-open.
	rawAnsweredB := strings.Replace(raw, `"state": "open",`+"\n\t\t\t\t\t\t"+`"title": "Question B2"`, `"state": "answered",`+"\n\t\t\t\t\t\t"+`"title": "Question B2"`, 1)
	idx2 := vantage.ParseIndex([]byte(rawAnsweredB), "test-index")
	decs2 := planDecisions(t, f.storePath, tick, l.cfg.Policy, vantage.Preloaded(f.root, idx2))
	if got := decs2["item-a"]; got.Action != ActionHold || got.Reason != ReasonQuestionOpen || got.QuestionID != "OQ-1" {
		t.Fatalf("after B#OQ-2 answered, item-a = %+v, want hold %q on OQ-1", got, ReasonQuestionOpen)
	}
}

func TestDetectQuestionDependencyCycleWithoutLoopingDrain(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	installQuestionGatedDefinition(t, f)
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/a.md"), "---\nstage: DESIGN\n---\n# A\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/b.md"), "---\nstage: DESIGN\n---\n# B\n")
	runGit(t, f.root, "add", "docs")
	runGit(t, f.root, "commit", "-qm", "add cycle docs")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, "docs/design/a.md", "item-a"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, "docs/design/b.md", "item-b")
		return err
	})

	raw := `{
		"index": {
			"documents": [
				{
					"path": "docs/design/a.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-1",
						"state": "open",
						"title": "Q1",
						"blockedOn": [{"kind": "target", "target": "docs/design/b.md", "fragment": "OQ-2"}]
					}]
				},
				{
					"path": "docs/design/b.md",
					"stage": "DESIGN",
					"questions": [{
						"id": "OQ-2",
						"state": "open",
						"title": "Q2",
						"blockedOn": [{"kind": "target", "target": "docs/design/a.md", "fragment": "OQ-1"}]
					}]
				}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(raw), "test-index")
	tick := Pass{Root: f.root, StorePath: f.storePath, Now: "2026-12-03T00:00:00Z", ItemWorktrees: true}
	decs := planDecisions(t, f.storePath, tick, l.cfg.Policy, vantage.Preloaded(f.root, idx))
	for _, id := range []string{"item-a", "item-b"} {
		got := decs[id]
		if got.Action != ActionHold || got.Reason != ReasonDependencyCycle || !strings.Contains(got.DeferredBy, "->") {
			t.Fatalf("%s = %+v, want hold %q with cycle path", id, got, ReasonDependencyCycle)
		}
	}
}

func TestMissingTargetAndMissingFragmentHoldWithDiagnosticDrain(t *testing.T) {
	f, l := passFixture(t, "item-design-broken", "item-build-broken")
	installQuestionGatedDefinition(t, f)
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/design/broken.md"), "---\nstage: DESIGN\ndepends-on:\n  - missing.md#OQ-1\n---\n# Broken\n")
	runGit(t, f.root, "add", "docs")
	runGit(t, f.root, "commit", "-qm", "add broken doc")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET kind = 'design', seat = 'design', design_doc = ? WHERE item_id = ?`, "docs/design/broken.md", "item-design-broken"); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET seat = 'build', design_doc = ? WHERE item_id = ?`, "docs/design/broken.md", "item-build-broken")
		return err
	})

	raw := `{
		"index": {
			"documents": [
				{
					"path": "docs/design/broken.md",
					"stage": "DESIGN",
					"dependsOn": [{"raw": "./missing.md#OQ-1", "target": "docs/design/missing.md", "fragment": "OQ-1"}],
					"questions": []
				}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(raw), "test-index")
	lanes := []string{"lane-1", "lane-2"}
	tick := Pass{Root: f.root, StorePath: f.storePath, Now: "2026-12-03T00:00:00Z", AvailableLanes: &lanes, ItemWorktrees: true}

	policy := *l.cfg.Policy
	backend := policy.FirstBackend("", "build")
	if backend == "" {
		backend = "fixture"
	}
	policy.Seats = map[string]string{"build": backend, "design": backend}
	policy.SeatLists = map[string][]string{"build": {backend}, "design": {backend}}
	policy.SeatShares = map[string][]float64{"build": {1}, "design": {1}}
	// Turn 1: OQ-DDQ4 Option A routes one design-seat repair turn for item-design-broken,
	// while item-build-broken holds immediately with ReasonDependencyTargetMissing.
	decs1 := planDecisions(t, f.storePath, tick, &policy, vantage.Preloaded(f.root, idx))
	if got := decs1["item-design-broken"]; got.Action != ActionDispatch || got.Seat != "design" || got.Reason != ReasonDependencyTargetMissing {
		t.Fatalf("turn 1 item-design-broken = %+v, want dispatch on design seat for %q", got, ReasonDependencyTargetMissing)
	}
	if got := decs1["item-build-broken"]; got.Action != ActionHold || got.Reason != ReasonDependencyTargetMissing {
		t.Fatalf("turn 1 item-build-broken = %+v, want hold %q", got, ReasonDependencyTargetMissing)
	}

	// Record the design-seat repair run finishing without resolving the missing target.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		runID := "run-item-design-broken-1"
		at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
		dec := decs1["item-design-broken"]
		dec.RunRequest = &run.Request{RunID: runID, ItemID: "item-design-broken", LaneID: "lane-1", Backend: "codex"}
		startPayload, _ := json.Marshal(pendingWork{
			Decision:     dec,
			Done:         true,
			LaneReleased: true,
		})
		if _, err := tx.Append(event.Event{
			Kind: dispatchStartedKind, ObjectType: "run", ObjectID: &runID, At: at, Payload: startPayload,
		}); err != nil {
			return err
		}
		allocPayload, _ := json.Marshal(map[string]string{
			"run_id": runID, "item_id": "item-design-broken", "lane_id": "lane-1", "backend": "codex", "started_at": at.Format(time.RFC3339),
		})
		if _, err := tx.Append(event.Event{
			Kind: run.AllocateKind, ObjectType: "run", ObjectID: &runID, At: at, Payload: allocPayload,
		}); err != nil {
			return err
		}
		code := 0
		finPayload, _ := json.Marshal(run.Record{
			RunID: runID, ItemID: "item-design-broken", LaneID: "lane-1", Backend: "codex", State: run.StateExited, ExitCode: &code,
			StartedAt: at.Format(time.RFC3339), FinishedAt: at.Add(10 * time.Second).Format(time.RFC3339),
		})
		finSeq, err := tx.Append(event.Event{
			Kind: run.FinishKind, ObjectType: "run", ObjectID: &runID, At: at.Add(10 * time.Second), Payload: finPayload,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO backend_outcomes(terminal_seq, class, closes) VALUES (?, 'answered', 0)`, finSeq); err != nil {
			return err
		}
		relPayload, _ := json.Marshal(map[string]string{
			"run_id": runID, "item_id": "item-design-broken", "lane_id": "lane-1",
		})
		if _, err := tx.Append(event.Event{
			Kind: run.ReleaseKind, ObjectType: "run", ObjectID: &runID, At: at.Add(11 * time.Second), Payload: relPayload,
		}); err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind: examinationDoneKind, ObjectType: "run", ObjectID: &runID, At: at.Add(12 * time.Second), Payload: []byte(`{}`),
		})
		return err
	})

	// Turn 2: after the one design-seat repair turn, item-design-broken escalates to hold.
	decs2 := planDecisions(t, f.storePath, tick, &policy, vantage.Preloaded(f.root, idx))
	if got := decs2["item-design-broken"]; got.Action != ActionHold || got.Reason != ReasonDependencyTargetMissing || !strings.Contains(got.DeferredBy, "docs/design/missing.md#OQ-1") {
		t.Fatalf("turn 2 item-design-broken = %+v, want hold %q naming missing target", got, ReasonDependencyTargetMissing)
	}
}

func TestDerivedFromDoesNotGateDrainScheduling(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"item-parent", "item-child", "item-blocker"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at) VALUES (?, ?, 'in-queue', 1)`, id, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES
			('item-child', 'item-parent', 'derived_from'),
			('item-child', 'item-blocker', ?)`,
			item.EdgeKindBlockedBy)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		all, err := readEdges(r)
		if err != nil {
			return err
		}
		if len(all["item-child"]) != 1 || all["item-child"][0].Target != "item-blocker" {
			t.Fatalf("readEdges(item-child) = %+v, want only item-blocker", all["item-child"])
		}
		byItem, err := readEdgesForItems(r, []string{"item-child"})
		if err != nil {
			return err
		}
		if len(byItem["item-child"]) != 1 || byItem["item-child"][0].Target != "item-blocker" {
			t.Fatalf("readEdgesForItems(item-child) = %+v, want only item-blocker", byItem["item-child"])
		}
		one, err := readItemEdges(r, "item-child")
		if err != nil {
			return err
		}
		if len(one) != 1 || one[0].Target != "item-blocker" {
			t.Fatalf("readItemEdges(item-child) = %+v, want only item-blocker", one)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Remove the blocked_by edge, leaving only derived_from to an open item-parent.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM item_edges WHERE item_id = 'item-child' AND kind = ?`, item.EdgeKindBlockedBy)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		blocked, err := itemDependencyBlocked(r, "item-child")
		if err != nil {
			return err
		}
		if blocked {
			t.Fatal("itemDependencyBlocked returned true for derived_from edge")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

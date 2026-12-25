package item_test

import (
	"context"
	"encoding/json"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func syncWithIndex(t *testing.T, s *store.Store, idx *vantage.VantageIndex, at time.Time, docs ...item.SyncDocument) item.SyncReport {
	t.Helper()
	return syncWithInput(t, s, item.SyncInput{
		Documents: docs,
		Index:     idx,
		At:        at,
	})
}

func syncWithInput(t *testing.T, s *store.Store, in item.SyncInput) item.SyncReport {
	t.Helper()
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	return report
}

func TestSyncMirrorsRoadmapDesignsSlice1AndIdempotentSecondSync(t *testing.T) {
	s := syncStore(t)
	// Seed stale design_without_item row to prove mirrored sync clears it.
	exec(t, s, `INSERT INTO design_without_item (document, roadmap, roadmap_line, first_seen) VALUES ('docs/design/accepted.md', 'docs/roadmap.md', 2, ?)`, syncAt.UnixMilli())

	rawIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "docs/design/accepted.md", "status": "accepted", "stage": "DECIDED", "questions": []},
				{"path": "docs/design/upstream.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-UP1", "state": "open", "title": "Upstream open"}]},
				{"path": "docs/design/has-oq.md", "status": "in-review", "stage": "DECIDED", "dependsOn": [{"raw": "./upstream.md#OQ-UP1", "target": "docs/design/upstream.md", "fragment": "OQ-UP1", "line": 4}], "questions": [{"id": "OQ-H1", "state": "open", "title": "Own open"}]},
				{"path": "docs/design/parked.md", "status": "draft", "stage": "SKETCH", "questions": []}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "slice1-fixture")

	roadmap := strings.Join([]string{
		"# Roadmap",
		"1. [Accepted](design/accepted.md)",
		"2. [Has OQ](design/has-oq.md)",
		"3. [Paired plan should be skipped](design/accepted-plan.md)",
		"## Icebox",
		"- [Parked](design/parked.md)",
		"- Documentless icebox bullet",
	}, "\n")

	docs := []item.SyncDocument{
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/accepted.md", "---\ntitle: \"Accepted Design\"\nstage: DECIDED\n---\n# Accepted\n"),
		doc("docs/design/accepted-plan.md", "---\nstage: SKETCH\n---\n# Plan\n"),
		doc("docs/design/has-oq.md", "---\ntitle: \"Open Question Design\"\nstage: DECIDED\n---\n# Has OQ\n"),
		doc("docs/design/upstream.md", "---\nstage: DESIGN\n---\n# Upstream\n"),
		doc("docs/design/parked.md", "---\ntitle: \"Parked Design\"\nstage: SKETCH\n---\n# Parked\n"),
	}

	report := syncWithIndex(t, s, &idx, syncAt, docs...)
	if len(report.Warnings) != 0 {
		t.Fatalf("expected zero design-without-item warnings, got %+v", report.Warnings)
	}
	if n := count(t, s, `SELECT count(*) FROM design_without_item`); n != 0 {
		t.Fatalf("expected zero design_without_item rows, got %d", n)
	}
	if report.IceboxWithoutDoc != 1 {
		t.Fatalf("icebox_without_doc = %d, want 1", report.IceboxWithoutDoc)
	}
	if got := item.SyncText(report, syncAt); !strings.Contains(got, "icebox_without_doc: 1") {
		t.Fatalf("SyncText missing icebox_without_doc: %s", got)
	}
	if len(report.Created) != 3 {
		t.Fatalf("created = %v, want 3 design items (and no paired plan)", report.Created)
	}

	type row struct {
		id, state, seat, rank, waiting string
	}
	readRow := func(id string) row {
		t.Helper()
		var r row
		r.id = id
		if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT state, seat, rank, waiting_on FROM items WHERE item_id=?`, id).Scan(&r.state, &r.seat, &r.rank, &r.waiting)
		}); err != nil {
			t.Fatalf("reading %s: %v", id, err)
		}
		return r
	}

	acc := readRow("item-design-design-accepted")
	if acc.state != "in-queue" || acc.seat != "plan" || acc.rank == "" || acc.waiting != "" {
		t.Fatalf("accepted row = %+v", acc)
	}
	oq := readRow("item-design-design-has-oq")
	if oq.state != "in-queue" || oq.seat != "design" || oq.rank == "" || oq.waiting != "" {
		t.Fatalf("has-oq row = %+v", oq)
	}
	if !(acc.rank < oq.rank) {
		t.Fatalf("roadmap order not preserved: accepted rank %q >= has-oq rank %q", acc.rank, oq.rank)
	}
	parked := readRow("item-design-design-parked")
	if parked.state != "blocked" || parked.seat != "design" || parked.rank != "" {
		t.Fatalf("parked row = %+v", parked)
	}
	var w item.WaitingOn
	if err := json.Unmarshal([]byte(parked.waiting), &w); err != nil || w.Waiter != "owner" || w.Reason != "icebox" {
		t.Fatalf("parked waiting_on = %q (%v)", parked.waiting, err)
	}

	// Second sync with no document change creates, changes, and closes nothing.
	seqBefore := column(t, s, `SELECT COALESCE(MAX(seq), 0) FROM events`)
	second := syncWithIndex(t, s, &idx, syncAt.Add(time.Minute), docs...)
	if len(second.Created) != 0 || len(second.Updated) != 0 || len(second.Parked) != 0 || len(second.Unparked) != 0 || len(second.Unchanged) != 3 {
		t.Fatalf("second sync not idempotent: %+v", second)
	}
	seqAfter := column(t, s, `SELECT COALESCE(MAX(seq), 0) FROM events`)
	if seqBefore != seqAfter {
		t.Fatalf("second sync wrote events: %s -> %s", seqBefore, seqAfter)
	}
}

func TestSyncMirrorsRespectsExistingCoverageAndTransitions(t *testing.T) {
	s := syncStore(t)
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [With block](design/with-block.md)\n- [With manual](design/with-manual.md)\n- [Target](design/target.md)\n- [Both](design/both.md)\n## Icebox\n- [Both](design/both.md)\n"),
		doc("docs/design/with-block.md", "---\nstage: DECIDED\n---\n"+goodBlock),
		doc("docs/design/with-manual.md", "---\nstage: DECIDED\n---\n# Manual\n"),
		doc("docs/design/target.md", "---\nstage: DESIGN\n---\n# Target\n"),
		doc("docs/design/both.md", "---\nstage: DECIDED\n---\n# Both\n"),
	}
	// Create an existing unfinished item naming docs/design/with-manual.md.
	runSync(t, s, "", doc("docs/other.md", strings.ReplaceAll(goodBlock, "item-build-thing", "item-manual-1")))
	exec(t, s, `UPDATE items SET design_doc='docs/design/with-manual.md' WHERE item_id='item-manual-1'`)

	idx1 := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"},
		map[string]string{
			"docs/design/with-block.md":  "DECIDED",
			"docs/design/with-manual.md": "DECIDED",
			"docs/design/target.md":      "DESIGN",
			"docs/design/both.md":        "DECIDED",
		},
	)
	r1 := syncWithIndex(t, s, idx1, syncAt, docs...)
	// Only target and both should get item-design-* rows; with-block and with-manual get none.
	if n := count(t, s, `SELECT count(*) FROM items WHERE item_id IN ('item-design-design-with-block','item-design-design-with-manual')`); n != 0 {
		t.Fatalf("existing coverage got second item (%d)", n)
	}
	if len(r1.Created) != 3 { // item-build-thing (from goodBlock), item-design-design-target, item-design-design-both
		t.Fatalf("created = %v", r1.Created)
	}
	// A design linked on both spine and Icebox stays unparked (in-queue).
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-both'`); st != "in-queue" {
		t.Fatalf("both state = %q, want in-queue", st)
	}

	// Seat update: target becomes DECIDED -> seat moves from design to plan.
	idx2 := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"},
		map[string]string{
			"docs/design/target.md": "DECIDED",
			"docs/design/both.md":   "DECIDED",
		},
	)
	syncWithIndex(t, s, idx2, syncAt.Add(time.Minute), docs...)
	if seat := column(t, s, `SELECT seat FROM items WHERE item_id='item-design-design-target'`); seat != "plan" {
		t.Fatalf("seat after DECIDED = %q, want plan", seat)
	}

	// Park target by moving it to Icebox; unroute both.
	docs[0] = doc("docs/roadmap.md", "# Roadmap\n- [With block](design/with-block.md)\n- [With manual](design/with-manual.md)\n## Icebox\n- [Target](design/target.md)\n")
	r3 := syncWithIndex(t, s, idx2, syncAt.Add(2*time.Minute), docs...)
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-target'`); st != "blocked" {
		t.Fatalf("parked target state = %q, want blocked", st)
	}
	if len(r3.Parked) != 1 || r3.Parked[0] != "item-design-design-target" {
		t.Fatalf("parked = %v", r3.Parked)
	}
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-both'`); st != "closed" {
		t.Fatalf("unrouted both state = %q, want closed", st)
	}

	// Unpark target back to spine, then mark it BUILT -> resolved-elsewhere.
	docs[0] = doc("docs/roadmap.md", "# Roadmap\n- [With block](design/with-block.md)\n- [With manual](design/with-manual.md)\n- [Target](design/target.md)\n")
	r4 := syncWithIndex(t, s, idx2, syncAt.Add(3*time.Minute), docs...)
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-target'`); st != "in-queue" {
		t.Fatalf("unparked target state = %q, want in-queue", st)
	}
	if len(r4.Unparked) != 1 || r4.Unparked[0] != "item-design-design-target" {
		t.Fatalf("unparked = %v", r4.Unparked)
	}

	idxBuilt := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"},
		map[string]string{"docs/design/target.md": "BUILT"},
	)
	syncWithIndex(t, s, idxBuilt, syncAt.Add(4*time.Minute), docs...)
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-target'`); st != "resolved-elsewhere" {
		t.Fatalf("built target state = %q, want resolved-elsewhere", st)
	}
	if via := column(t, s, `SELECT resolves_via FROM items WHERE item_id='item-design-design-target'`); via != "doc:docs/design/target.md" {
		t.Fatalf("resolves_via = %q, want doc:docs/design/target.md", via)
	}
}

func TestSyncMirrorsFailClosedOnRefusedIndexAndCheckDocumentSharingExemptsDesignItems(t *testing.T) {
	s := syncStore(t)
	refused := vantage.ParseIndex([]byte(`{"index":{"refused":true,"documents":[]}}`), "refused-fixture")
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Index: &refused,
			Documents: []item.SyncDocument{
				doc("docs/roadmap.md", "[D](design/d.md)"),
				doc("docs/design/d.md", "---\nstage: DESIGN\n---\n# D\n"),
			},
			At: syncAt,
		})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "index-unreadable") {
		t.Fatalf("refused index did not fail closed: %v", err)
	}
	if n := count(t, s, `SELECT count(*) FROM items`); n != 0 {
		t.Fatalf("refused index wrote %d items", n)
	}

	// Now create a real item-design-* row and verify CheckDocumentSharing never reports it unshared_open.
	valid := indexForStages(map[string]string{"DESIGN": "open"}, map[string]string{"docs/design/d.md": "DESIGN"})
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "[D](design/d.md)"),
		doc("docs/design/d.md", "---\nstage: DESIGN\n---\n# D\n"),
	}
	syncWithIndex(t, s, valid, syncAt, docs...)
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		state, err := item.ReadSyncStoreState(r)
		if err != nil {
			return err
		}
		_, unshared, _, err := item.CheckDocumentSharing(state, "", docs)
		if err != nil {
			return err
		}
		if len(unshared) != 0 {
			t.Fatalf("item-design-* reported as unshared_open: %v", unshared)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNeedsDesignIndexFromStateMatchesNeedsDesignIndex(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "roadmap.md"), []byte("[D](design/d.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "design", "d.md"), []byte("---\nstage: DESIGN\n---\n# D\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "[D](design/d.md)"),
		doc("docs/design/d.md", "---\nstage: DESIGN\n---\n# D\n"),
	}
	in := item.SyncInput{Root: root, Documents: docs}

	var want bool
	var state item.SyncStoreState
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		want, err = item.NeedsDesignIndex(r, in)
		if err != nil {
			return err
		}
		state, err = item.ReadSyncStoreState(r)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got, err := item.NeedsDesignIndexFromState(state, in)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("NeedsDesignIndexFromState = %v, want %v", got, want)
	}
	if !got {
		t.Fatalf("expected NeedsDesignIndexFromState to be true for uncovered DESIGN doc")
	}
}

func TestReopenFinishedDesignItemsAndWithdrawVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setupState string
		parked     bool
		stage      string
		wantState  string
		wantSeat   string
	}{
		{name: "landed-to-plan", setupState: "landed", stage: "DECIDED", wantState: "in-queue", wantSeat: "plan"},
		{name: "closed-to-design", setupState: "closed", stage: "DESIGN", wantState: "in-queue", wantSeat: "design"},
		{name: "resolved-elsewhere-parked", setupState: "resolved-elsewhere", parked: true, stage: "DECIDED", wantState: "blocked", wantSeat: "plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := syncStore(t)
			roadmap := "# Roadmap\n- [Topic](design/topic.md)\n"
			if tc.parked {
				roadmap = "# Roadmap\n## Icebox\n- [Topic](design/topic.md)\n"
			}
			docs := []item.SyncDocument{
				doc("docs/roadmap.md", roadmap),
				doc("docs/design/topic.md", "---\ntitle: Topic\nstage: DESIGN\n---\n# Topic\n"),
			}
			idxOpen := indexForStages(
				map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
				map[string]string{"docs/design/topic.md": "DESIGN"},
			)
			syncWithIndex(t, s, idxOpen, syncAt, docs...)

			id := "item-design-design-topic"
			// Record a c1 verdict and move item into its finished state.
			if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				body, _ := json.Marshal(map[string]any{
					"item_id":        id,
					"criterion_id":   "c1",
					"criterion_hash": item.CriterionHash("Advance or settle docs/design/topic.md per its design stage"),
					"verdict":        "done",
					"claim_class":    item.ClaimVerification,
					"reason":         "landed",
					"evidence":       []string{"gate-verdict-1"},
					"actor_kind":     "mechanical",
				})
				if _, err := item.RecordVerdict(context.Background(), tx, record.Envelope{Kind: item.VerdictRecordKind, CreatedAt: syncAt.Add(time.Minute), Payload: body}); err != nil {
					return err
				}
				switch tc.setupState {
				case "landed":
					_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, id)
					return err
				case "closed":
					_, err := item.Close(context.Background(), tx, id, "design no longer routed by mirrored roadmap", "tillr-item/sync", syncAt.Add(2*time.Minute))
					return err
				case "resolved-elsewhere":
					_, err := item.SetStateWithReceipt(context.Background(), tx, id, "resolved-elsewhere", syncAt.Add(2*time.Minute), item.MoveReceipt{
						By:          "tillr-item/sync",
						Reason:      "built",
						ResolvesVia: "doc:docs/design/topic.md",
					})
					return err
				}
				return nil
			}); err != nil {
				t.Fatalf("setup finished state %s: %v", tc.setupState, err)
			}

			// Re-sync while docs/design/topic.md still has an outstanding stage.
			docs[1] = doc("docs/design/topic.md", "---\ntitle: Topic\nstage: "+tc.stage+"\n---\n# Topic\n")
			idxNext := indexForStages(
				map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
				map[string]string{"docs/design/topic.md": tc.stage},
			)
			report := syncWithIndex(t, s, idxNext, syncAt.Add(3*time.Minute), docs...)
			if len(report.Updated) != 1 || report.Updated[0] != id {
				t.Fatalf("updated = %v, want [%s]", report.Updated, id)
			}
			if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != tc.wantState {
				t.Fatalf("state = %q, want %q", got, tc.wantState)
			}
			if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, id); got != tc.wantSeat {
				t.Fatalf("seat = %q, want %q", got, tc.wantSeat)
			}
			if tc.parked {
				var w item.WaitingOn
				raw := column(t, s, `SELECT waiting_on FROM items WHERE item_id=?`, id)
				if err := json.Unmarshal([]byte(raw), &w); err != nil || w.Waiter != "owner" || w.Reason != "icebox" {
					t.Fatalf("waiting_on = %q (%v), want owner/icebox", raw, err)
				}
			}
			if got := column(t, s, `SELECT state FROM item_criteria WHERE item_id=? AND criterion_id='c1'`, id); got != "" {
				t.Fatalf("c1 verdict not withdrawn: state=%q", got)
			}
			if n := count(t, s, `SELECT count(*) FROM events WHERE kind=? AND object_id=?`, item.VerdictsWithdrawnKind, id); n != 1 {
				t.Fatalf("verdicts-withdrawn events = %d, want 1", n)
			}
			if actor := column(t, s, `SELECT json_extract(payload, '$.lifecycle_by') FROM events WHERE kind=? AND object_id=? AND json_extract(payload, '$.lifecycle_action')='state' ORDER BY seq DESC LIMIT 1`, item.UpdateKind, id); actor != "tillr-item/sync" {
				t.Fatalf("reopen lifecycle actor = %q, want tillr-item/sync", actor)
			}
		})
	}
}

func TestStandaloneDesignLandingAndCompanionPlanSync(t *testing.T) {
	s := syncStore(t)
	// Seed an originating request item in the queue.
	runSync(t, s, "", doc("docs/seed.md", strings.ReplaceAll(goodBlock, "item-build-thing", "item-origin-req")))
	// Also seed a second item after it to verify queue rank placement right after origin.
	runSync(t, s, "", doc("docs/after.md", strings.ReplaceAll(goodBlock, "item-build-thing", "item-later")))

	idxOpen := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/standalone.md": "DESIGN"},
	)
	designContent := "---\ntitle: Standalone Design\nstage: DESIGN\n---\n# Standalone\n"
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		report, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:      "docs/design/standalone.md",
			DocContent:   []byte(designContent),
			OriginItemID: "item-origin-req",
			At:           syncAt,
			Index:        idxOpen,
		})
		if err != nil {
			return err
		}
		if len(report.Created) != 1 || report.Created[0] != "item-design-design-standalone" {
			t.Fatalf("SyncDesignLanding created = %v", report.Created)
		}
		if len(report.Placed) != 1 || report.Placed[0].From != "item-origin-req" {
			t.Fatalf("SyncDesignLanding placed = %+v, want from=item-origin-req", report.Placed)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	designID := "item-design-design-standalone"
	if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, designID); got != "design" {
		t.Fatalf("initial standalone seat = %q, want design", got)
	}
	originRank := column(t, s, `SELECT rank FROM items WHERE item_id='item-origin-req'`)
	designRank := column(t, s, `SELECT rank FROM items WHERE item_id=?`, designID)
	laterRank := column(t, s, `SELECT rank FROM items WHERE item_id='item-later'`)
	if !(originRank < designRank && designRank < laterRank) {
		t.Fatalf("ranks out of order: origin=%q design=%q later=%q", originRank, designRank, laterRank)
	}

	// Refresh to DECIDED -> seat transitions to plan, and companion plan tasks import on Sync.
	idxDecided := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{
			"docs/design/standalone.md":      "DECIDED",
			"docs/design/standalone-plan.md": "DECIDED",
		},
	)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		report, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:      "docs/design/standalone.md",
			DocContent:   []byte("---\ntitle: Standalone Design\nstage: DECIDED\n---\n# Standalone\n"),
			OriginItemID: "item-origin-req",
			At:           syncAt.Add(time.Minute),
			Index:        idxDecided,
		})
		if err != nil {
			return err
		}
		if len(report.Updated) != 1 || report.Updated[0] != designID {
			t.Fatalf("SyncDesignLanding updated = %v, want [%s]", report.Updated, designID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, designID); got != "plan" {
		t.Fatalf("refreshed standalone seat = %q, want plan", got)
	}

	planDoc := `---
title: Standalone Plan
stage: DECIDED
planning-actions: none
depends-on:
  - standalone.md
---
## Tasks

### Task s1: First slice
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Slice builds.
`
	report := syncWithIndex(t, s, idxDecided, syncAt.Add(2*time.Minute),
		doc("docs/roadmap.md", "# Roadmap\n"),
		doc("docs/design/standalone.md", "---\ntitle: Standalone Design\nstage: DECIDED\n---\n# Standalone\n"),
		doc("docs/design/standalone-plan.md", planDoc),
	)
	if st := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); st != "in-queue" {
		t.Fatalf("standalone design item closed by unrouted sync: state=%q", st)
	}
	taskID := "item-standalone-s1"
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, taskID); got != "in-queue" {
		t.Fatalf("companion task %s state = %q, want in-queue (created=%v)", taskID, got, report.Created)
	}
}

func TestGraduationCriterionRoadmapTarget(t *testing.T) {
	const rawIndex = `{
		"index": {
			"config": {
				"stages": {"BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "docs/design/built.md", "status": "accepted", "stage": "BUILT", "questions": []}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "graduation-roadmap-fixture")
	built := doc("docs/design/built.md", "---\ntitle: Built Design\nstage: BUILT\n---\n# Built\n")
	rootRoadmap := doc("roadmap.md", "# Roadmap\n- [Built](docs/design/built.md)\n")
	docsRoadmap := doc("docs/tillr/roadmap.md", "# Roadmap\n- [Built](../design/built.md)\n")

	tests := []struct {
		name          string
		roadmaps      []string
		configRoadmap []string
		documents     []item.SyncDocument
		wantSuffix    string
	}{
		{
			name:       "explicit custom single roadmap",
			roadmaps:   []string{"roadmap.md"},
			documents:  []item.SyncDocument{rootRoadmap, built},
			wantSuffix: "and update roadmap.md.",
		},
		{
			name:          "configured custom single roadmap",
			configRoadmap: []string{"roadmap.md"},
			documents:     []item.SyncDocument{rootRoadmap, built},
			wantSuffix:    "and update roadmap.md.",
		},
		{
			name:       "explicit tillr roadmap",
			roadmaps:   []string{"docs/tillr/roadmap.md"},
			documents:  []item.SyncDocument{docsRoadmap, built},
			wantSuffix: "and update docs/tillr/roadmap.md.",
		},
		{
			name:       "duplicate normalized roadmap",
			roadmaps:   []string{"roadmap.md", " ./roadmap.md ", "roadmap.md"},
			documents:  []item.SyncDocument{rootRoadmap, built},
			wantSuffix: "and update roadmap.md.",
		},
		{
			name:     "multiple roadmaps use generic label",
			roadmaps: []string{"roadmap.md", "other-roadmap.md"},
			documents: []item.SyncDocument{
				rootRoadmap,
				doc("other-roadmap.md", "# Other roadmap\n"),
				built,
			},
			wantSuffix: "and update the repository roadmap.",
		},
		{
			name:       "unspecified roadmap uses generic label",
			documents:  []item.SyncDocument{rootRoadmap, built},
			wantSuffix: "and update the repository roadmap.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := syncStore(t)
			root := ""
			if tt.configRoadmap != nil {
				root = t.TempDir()
				quoted := make([]string, len(tt.configRoadmap))
				for i, roadmap := range tt.configRoadmap {
					quoted[i] = `"` + roadmap + `"`
				}
				config := "[sync]\nroadmaps = [" + strings.Join(quoted, ", ") + "]\n"
				if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(config), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			report := syncWithInput(t, s, item.SyncInput{
				Root:      root,
				Roadmaps:  tt.roadmaps,
				Documents: tt.documents,
				Index:     &idx,
				At:        syncAt,
			})
			if len(report.Created) != 1 || report.Created[0] != "item-graduate-design-built" {
				t.Fatalf("created = %v, want graduation item", report.Created)
			}
			criterion := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-graduate-design-built' AND criterion_id='c1'`)
			if !strings.HasSuffix(criterion, tt.wantSuffix) {
				t.Fatalf("c1 = %q, want suffix %q", criterion, tt.wantSuffix)
			}
		})
	}
}

func TestSyncMirrorsBuiltDesignToGraduationAndIsIdempotent(t *testing.T) {
	s := syncStore(t)
	rawIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done", "GRADUATED": "done"}
			},
			"documents": [
				{"path": "docs/design/routed-built.md", "status": "accepted", "stage": "BUILT", "questions": []},
				{"path": "docs/design/routed-built-plan.md", "status": "accepted", "stage": "BUILT", "questions": []},
				{"path": "docs/design/unrouted-built.md", "status": "accepted", "stage": "BUILT", "questions": []},
				{"path": "docs/design/already-graduated.md", "status": "accepted", "stage": "GRADUATED", "questions": []},
				{"path": "docs/reference/existing-ref.md", "status": "accepted", "stage": "CURRENT", "questions": []}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "built-grad-fixture")
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Routed Built](design/routed-built.md)\n- [Graduated](design/already-graduated.md)\n"),
		doc("docs/design/routed-built.md", "---\ntitle: \"Routed Built\"\nstage: BUILT\n---\n# Routed Built\n"),
		doc("docs/design/routed-built-plan.md", "---\nstage: BUILT\nplanning-actions: none\n---\n# Plan\n"),
		doc("docs/design/unrouted-built.md", "---\ntitle: \"Unrouted Built\"\nstage: BUILT\n---\n# Unrouted Built\n"),
		doc("docs/design/already-graduated.md", "---\ntitle: \"Already Graduated\"\nstage: GRADUATED\n---\n# Already Graduated\n"),
		doc("docs/reference/existing-ref.md", "---\ntitle: \"Existing Ref\"\nstage: CURRENT\n---\n# Existing Ref\n"),
	}

	r1 := syncWithIndex(t, s, &idx, syncAt, docs...)
	if len(r1.Created) != 2 {
		t.Fatalf("created = %v, want 2 graduation items", r1.Created)
	}
	for _, want := range []struct {
		id, target, title string
	}{
		{"item-graduate-design-routed-built", "docs/design/routed-built.md", "Graduate Routed Built"},
		{"item-graduate-design-unrouted-built", "docs/design/unrouted-built.md", "Graduate Unrouted Built"},
	} {
		var state, seat, rank, designDoc, bodyRef, title string
		if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
			return rd.QueryRow(`SELECT state, seat, rank, design_doc, body_ref, title FROM items WHERE item_id=?`, want.id).
				Scan(&state, &seat, &rank, &designDoc, &bodyRef, &title)
		}); err != nil {
			t.Fatalf("reading %s: %v", want.id, err)
		}
		if state != "in-queue" || seat != "design" || rank == "" || designDoc != want.target || bodyRef != want.target || title != want.title {
			t.Fatalf("%s row = state=%q seat=%q rank=%q design_doc=%q body_ref=%q title=%q", want.id, state, seat, rank, designDoc, bodyRef, title)
		}
		crit := column(t, s, `SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c1'`, want.id)
		if !strings.Contains(crit, "docs/reference/") || !strings.HasSuffix(crit, "and update the repository roadmap.") {
			t.Fatalf("%s c1 = %q, want graduation rules", want.id, crit)
		}
	}
	if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-graduate-%plan%' OR item_id='item-graduate-design-already-graduated'`); n != 0 {
		t.Fatalf("unexpected graduation items created for paired plan or GRADUATED doc: %d", n)
	}

	// CheckDocumentSharing must not report item-graduate-* as unshared_open.
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		state, err := item.ReadSyncStoreState(rd)
		if err != nil {
			return err
		}
		_, unshared, _, err := item.CheckDocumentSharing(state, "", docs)
		if err != nil {
			return err
		}
		if len(unshared) != 0 {
			t.Fatalf("item-graduate-* reported as unshared_open: %v", unshared)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Second sync is idempotent: creates nothing, writes zero events.
	seqBefore := column(t, s, `SELECT COALESCE(MAX(seq), 0) FROM events`)
	r2 := syncWithIndex(t, s, &idx, syncAt.Add(time.Minute), docs...)
	if len(r2.Created) != 0 || len(r2.Updated) != 0 || len(r2.Unchanged) != 2 {
		t.Fatalf("second sync not idempotent: %+v", r2)
	}
	if seqAfter := column(t, s, `SELECT COALESCE(MAX(seq), 0) FROM events`); seqBefore != seqAfter {
		t.Fatalf("second sync wrote events: %s -> %s", seqBefore, seqAfter)
	}

	// Once a graduation item lands, re-running sync keeps it landed and creates no duplicate.
	exec(t, s, `UPDATE items SET state='landed' WHERE item_id='item-graduate-design-routed-built'`)
	seqBeforeLanded := column(t, s, `SELECT COALESCE(MAX(seq), 0) FROM events`)
	r3 := syncWithIndex(t, s, &idx, syncAt.Add(2*time.Minute), docs...)
	if len(r3.Created) != 0 || len(r3.Updated) != 0 {
		t.Fatalf("sync after landed graduation item modified queue: %+v", r3)
	}
	if seqAfterLanded := column(t, s, `SELECT COALESCE(MAX(seq), 0) FROM events`); seqBeforeLanded != seqAfterLanded {
		t.Fatalf("sync after landed graduation item wrote events: %s -> %s", seqBeforeLanded, seqAfterLanded)
	}

	// If the remaining open graduation doc becomes GRADUATED, its open item resolves-elsewhere.
	rawDone := strings.Replace(rawIndex, `"path": "docs/design/unrouted-built.md", "status": "accepted", "stage": "BUILT"`, `"path": "docs/design/unrouted-built.md", "status": "accepted", "stage": "GRADUATED"`, 1)
	idxDone := vantage.ParseIndex([]byte(rawDone), "graduated-fixture")
	r4 := syncWithIndex(t, s, &idxDone, syncAt.Add(3*time.Minute), docs...)
	if len(r4.Updated) != 1 || r4.Updated[0] != "item-graduate-design-unrouted-built" {
		t.Fatalf("graduated doc did not resolve open graduation item: %+v", r4)
	}
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-graduate-design-unrouted-built'`); st != "resolved-elsewhere" {
		t.Fatalf("state after doc GRADUATED = %q, want resolved-elsewhere", st)
	}
}

func TestSyncSkipsBlockedAndInFlightBuiltDesignsForGraduation(t *testing.T) {
	s := syncStore(t)
	rawIndex := `{
		"index": {
			"config": {
				"stages": {"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "docs/design/open-q.md", "status": "accepted", "stage": "BUILT", "questions": [{"id": "OQ-1", "state": "open", "title": "Open"}]},
				{"path": "docs/design/upstream.md", "status": "in-review", "stage": "DESIGN", "questions": [{"id": "OQ-UP", "state": "open", "title": "Upstream"}]},
				{"path": "docs/design/dep-q.md", "status": "accepted", "stage": "BUILT", "dependsOn": [{"raw": "./upstream.md#OQ-UP", "target": "docs/design/upstream.md", "fragment": "OQ-UP", "line": 3}], "questions": []},
				{"path": "docs/design/status-blocked.md", "status": "blocked", "stage": "BUILT", "questions": []},
				{"path": "docs/design/icebox-built.md", "status": "accepted", "stage": "BUILT", "questions": []},
				{"path": "docs/design/in-flight.md", "status": "accepted", "stage": "BUILT", "questions": []}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "blocked-built-fixture")
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [OpenQ](design/open-q.md)\n- [DepQ](design/dep-q.md)\n- [StatusBlocked](design/status-blocked.md)\n- [InFlight](design/in-flight.md)\n## Icebox\n- [IceboxBuilt](design/icebox-built.md)\n"),
		doc("docs/design/open-q.md", "---\nstage: BUILT\n---\n# Open Q\n"),
		doc("docs/design/upstream.md", "---\nstage: DESIGN\n---\n# Upstream\n"),
		doc("docs/design/dep-q.md", "---\nstage: BUILT\n---\n# Dep Q\n"),
		doc("docs/design/status-blocked.md", "---\nstage: BUILT\nstatus: blocked\n---\n# Status Blocked\n"),
		doc("docs/design/icebox-built.md", "---\nstage: BUILT\n---\n# Icebox Built\n"),
		doc("docs/design/in-flight.md", "---\nstage: BUILT\n---\n# In Flight\n"),
	}

	// Seed an in-flight build item for docs/design/in-flight.md.
	runSync(t, s, "", doc("docs/other.md", strings.ReplaceAll(goodBlock, "item-build-thing", "item-in-flight-piece")))
	exec(t, s, `UPDATE items SET design_doc='docs/design/in-flight.md' WHERE item_id='item-in-flight-piece'`)

	r1 := syncWithIndex(t, s, &idx, syncAt, docs...)
	if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-graduate-%'`); n != 0 {
		t.Fatalf("created %d graduation items for blocked/in-flight designs, want 0 (created=%v)", n, r1.Created)
	}

	// Once the in-flight build item lands, re-running sync creates only item-graduate-design-in-flight.
	exec(t, s, `UPDATE items SET state='landed' WHERE item_id='item-in-flight-piece'`)
	r2 := syncWithIndex(t, s, &idx, syncAt.Add(time.Minute), docs...)
	if len(r2.Created) != 1 || r2.Created[0] != "item-graduate-design-in-flight" {
		t.Fatalf("after in-flight piece landed: created = %v, want [item-graduate-design-in-flight]", r2.Created)
	}
}

func TestDecidedDesignNoChangeClosureIsNotReopenedUntilDocChanges(t *testing.T) {
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := osexec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	content := "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n"
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/design/topic.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "doc")
	head := run("rev-parse", "HEAD")

	s := syncStore(t)
	idx := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/topic.md": "DECIDED"},
	)
	sync := func(body string, at time.Time) item.SyncReport {
		t.Helper()
		var report item.SyncReport
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			var err error
			report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
				Root:      root,
				Documents: []item.SyncDocument{doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n"), doc("docs/design/topic.md", body)},
				Index:     idx,
				At:        at,
			})
			return err
		}); err != nil {
			t.Fatalf("sync failed: %v", err)
		}
		return report
	}

	sync(content, syncAt)
	id := "item-design-design-topic"
	if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, id); got != "plan" {
		t.Fatalf("seat = %q, want plan", got)
	}
	if got := column(t, s, `SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='c1'`, id); !strings.Contains(got, "Author the companion docs/design/topic-plan.md") {
		t.Fatalf("plan-seat criterion = %q, want it to ask for the companion plan", got)
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if err := item.RecordFinding(context.Background(), tx, id, item.Finding{Cause: "c", Evidence: "e", WhyNoChange: "w", EvaluatedHead: head, WorkerRun: "run-1"}); err != nil {
			return err
		}
		_, err := item.Close(context.Background(), tx, id, "no_change", "operator", syncAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("close: %v", err)
	}

	for i := 2; i <= 3; i++ {
		report := sync(content, syncAt.Add(time.Duration(i)*time.Minute))
		if len(report.Updated) != 0 {
			t.Fatalf("sync %d updated %v, want the no_change-closed item left closed", i, report.Updated)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "closed" {
			t.Fatalf("sync %d state = %q, want closed", i, got)
		}
	}

	report := sync(content+"\nNew decision.\n", syncAt.Add(10*time.Minute))
	if len(report.Updated) != 1 || report.Updated[0] != id {
		t.Fatalf("changed doc: updated = %v, want [%s]", report.Updated, id)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
		t.Fatalf("changed doc state = %q, want in-queue", got)
	}
}

func TestOperatorClosedSyncDesignStaysClosedUntilDocChangesOrReopened(t *testing.T) {
	s := syncStore(t)
	roadmap := "# Roadmap\n- [Topic](design/topic.md)\n"
	designBody := "---\ntitle: Topic\nstage: DESIGN\n---\n# Topic\n"
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/topic.md", designBody),
	}
	idxDesign := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/topic.md": "DESIGN"},
	)

	syncWithIndex(t, s, idxDesign, syncAt, docs...)
	id := "item-design-design-topic"
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
		t.Fatalf("initial state = %q, want in-queue", got)
	}

	// Operator closes the sync-design item.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, id, "not pursuing this design", "owner", syncAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("operator close: %v", err)
	}

	// Repeated sync passes with unchanged doc must keep the item closed.
	for i := 2; i <= 3; i++ {
		report := syncWithIndex(t, s, idxDesign, syncAt.Add(time.Duration(i)*time.Minute), docs...)
		if len(report.Updated) != 0 {
			t.Fatalf("sync %d updated = %v, want operator-closed item left closed", i, report.Updated)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "closed" {
			t.Fatalf("sync %d state = %q, want closed", i, got)
		}
	}

	// Simulate an upgraded store that has no item_design_sync_state baseline row yet:
	// sync must still keep the operator-closed item closed and record the baseline.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM item_design_sync_state WHERE item_id = ?`, id)
		return err
	}); err != nil {
		t.Fatalf("delete baseline hash: %v", err)
	}
	report := syncWithIndex(t, s, idxDesign, syncAt.Add(4*time.Minute), docs...)
	if len(report.Updated) != 0 {
		t.Fatalf("legacy-baseline sync updated = %v, want empty", report.Updated)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "closed" {
		t.Fatalf("legacy-baseline sync state = %q, want closed", got)
	}
	if got := column(t, s, `SELECT doc_sha256 FROM item_design_sync_state WHERE item_id=?`, id); got == "" {
		t.Fatalf("legacy-baseline sync did not record doc_sha256")
	}

	// Explicitly reopening restores the item to in-queue and sync keeps it open.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Reopen(context.Background(), tx, id, "decided to pursue", "owner", syncAt.Add(5*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
		t.Fatalf("reopened state = %q, want in-queue", got)
	}
	syncWithIndex(t, s, idxDesign, syncAt.Add(6*time.Minute), docs...)
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
		t.Fatalf("state after reopen+sync = %q, want in-queue", got)
	}

	// Close again as operator; then materially change the design document content/stage.
	// Sync should now reopen the item.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Close(context.Background(), tx, id, "parked again", "owner", syncAt.Add(7*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("second operator close: %v", err)
	}
	docs[1] = doc("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n\nNew decision.\n")
	idxDecided := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/topic.md": "DECIDED"},
	)
	report = syncWithIndex(t, s, idxDecided, syncAt.Add(8*time.Minute), docs...)
	if len(report.Updated) != 1 || report.Updated[0] != id {
		t.Fatalf("changed doc sync updated = %v, want [%s]", report.Updated, id)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
		t.Fatalf("changed doc state = %q, want in-queue", got)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, id); got != "plan" {
		t.Fatalf("changed doc seat = %q, want plan", got)
	}
}

func TestSyncSkipsRoadmapLinkedReferenceAndCurrentDocsForGraduation(t *testing.T) {
	s := syncStore(t)
	rawIndex := `{
		"index": {
			"config": {
				"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done", "GRADUATED": "done"}
			},
			"documents": [
				{"path": "docs/reference/jail-keeper.md", "status": "accepted", "stage": "CURRENT", "questions": []},
				{"path": "docs/reference/built-ref.md", "status": "accepted", "stage": "BUILT", "questions": []},
				{"path": "docs/design/current-design.md", "status": "accepted", "stage": "CURRENT", "questions": []}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "ref-current-grad-fixture")
	docs := []item.SyncDocument{
		doc("docs/plans/roadmap.md", "# Roadmap\n- [Jail Keeper](../reference/jail-keeper.md)\n- [Built Ref](../reference/built-ref.md)\n- [Current Design](../design/current-design.md)\n"),
		doc("docs/reference/jail-keeper.md", "---\ntitle: \"Jail Keeper\"\nstatus: accepted\nstage: CURRENT\n---\n# Jail Keeper\n"),
		doc("docs/reference/built-ref.md", "---\ntitle: \"Built Ref\"\nstatus: accepted\nstage: BUILT\n---\n# Built Ref\n"),
		doc("docs/design/current-design.md", "---\ntitle: \"Current Design\"\nstatus: accepted\nstage: CURRENT\n---\n# Current Design\n"),
	}

	r1 := syncWithIndex(t, s, &idx, syncAt, docs...)
	if len(r1.Created) != 0 {
		t.Fatalf("created = %v, want zero items for roadmap-linked reference/CURRENT docs", r1.Created)
	}
	if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-graduate-%'`); n != 0 {
		t.Fatalf("created %d graduation items, want 0", n)
	}

	// Verify an existing open graduation item still resolves-elsewhere when its doc reaches stage: CURRENT.
	rawBuilt := `{
		"index": {
			"config": {
				"stages": {"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
			},
			"documents": [
				{"path": "docs/design/was-built.md", "status": "accepted", "stage": "BUILT", "questions": []}
			]
		}
	}`
	idxBuilt := vantage.ParseIndex([]byte(rawBuilt), "was-built-fixture")
	docsBuilt := []item.SyncDocument{
		doc("docs/plans/roadmap.md", "# Roadmap\n- [Was Built](../design/was-built.md)\n"),
		doc("docs/design/was-built.md", "---\ntitle: \"Was Built\"\nstatus: accepted\nstage: BUILT\n---\n# Was Built\n"),
	}
	rBuilt := syncWithIndex(t, s, &idxBuilt, syncAt.Add(time.Minute), docsBuilt...)
	if len(rBuilt.Created) != 1 || rBuilt.Created[0] != "item-graduate-design-was-built" {
		t.Fatalf("created = %v, want [item-graduate-design-was-built]", rBuilt.Created)
	}

	rawCurrent := strings.Replace(rawBuilt, `"stage": "BUILT"`, `"stage": "CURRENT"`, 1)
	idxCurrent := vantage.ParseIndex([]byte(rawCurrent), "now-current-fixture")
	docsCurrent := []item.SyncDocument{
		doc("docs/plans/roadmap.md", "# Roadmap\n- [Was Built](../design/was-built.md)\n"),
		doc("docs/design/was-built.md", "---\ntitle: \"Was Built\"\nstatus: accepted\nstage: CURRENT\n---\n# Was Built\n"),
	}
	rCurrent := syncWithIndex(t, s, &idxCurrent, syncAt.Add(2*time.Minute), docsCurrent...)
	if len(rCurrent.Updated) != 1 || rCurrent.Updated[0] != "item-graduate-design-was-built" {
		t.Fatalf("updated = %v, want [item-graduate-design-was-built] resolved-elsewhere", rCurrent.Updated)
	}
	if st := column(t, s, `SELECT state FROM items WHERE item_id='item-graduate-design-was-built'`); st != "resolved-elsewhere" {
		t.Fatalf("state after doc CURRENT = %q, want resolved-elsewhere", st)
	}
}

func TestSyncBuiltDesignReconcilesFinalLandingReceipt(t *testing.T) {
	s := syncStore(t)
	const target = "docs/design/target.md"
	const id = "item-design-design-target"
	stages := map[string]string{"DESIGN": "open", "BUILT": "built"}
	idx := indexForStages(stages, map[string]string{target: "DESIGN"})
	roadmap := doc("docs/roadmap.md", "# Roadmap\n- [Target](design/target.md)\n")
	syncWithIndex(t, s, idx, syncAt, roadmap, doc(target, "---\nstage: DESIGN\n---\n# Target\n"))
	if st := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); st != "in-queue" {
		t.Fatalf("fixture state = %q, want in-queue", st)
	}
	if err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		return land.SeedLandings(tx, land.SeedLanding{
			LandingID: "landing-target_2", ItemID: id, RunID: "run-2", Result: land.ResultLanded,
			TrunkAfter: "abc123", EventSeq: 42, Kind: land.KindFinal,
		})
	}); err != nil {
		t.Fatal(err)
	}
	idx = indexForStages(stages, map[string]string{target: "BUILT"})
	built := doc(target, "---\nstage: BUILT\n---\n# Target\n")
	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), roadmap, built)
	if !slices.Contains(report.Updated, id) || column(t, s, `SELECT state FROM items WHERE item_id=?`, id) != "landed" {
		t.Fatalf("BUILT sync did not reconcile %s to landed: %+v", id, report)
	}
	if n := count(t, s, `SELECT count(*) FROM landings WHERE item_id=?`, id); n != 1 {
		t.Fatalf("landing receipt count = %d, want 1", n)
	}
	if got := column(t, s, `SELECT landing_id || '|' || kind || '|' || result || '|' || trunk_after || '|' || event_seq FROM landings WHERE item_id=?`, id); got != "landing-target_2|final|landed|abc123|42" {
		t.Fatalf("landing receipt changed: %q", got)
	}
	before := count(t, s, `SELECT count(*) FROM events`)
	err := s.WriteTx(t.Context(), func(tx *store.Tx) error {
		_, err := item.SetState(t.Context(), tx, id, "in-queue", syncAt.Add(2*time.Minute))
		return err
	})
	if rejection, ok := item.RejectionOf(err); !ok || rejection.Rule != "transition-reason-missing" {
		t.Fatalf("unreceipted reopen error = %v, want transition-reason-missing", err)
	}
	report = syncWithIndex(t, s, idx, syncAt.Add(3*time.Minute), roadmap, built)
	if after := count(t, s, `SELECT count(*) FROM events`); after != before || len(report.Created)+len(report.Updated) != 0 {
		t.Fatalf("repeated sync added %d events: %+v", after-before, report)
	}
}

func TestReopeningLandedDesignItemDemotesFinalLandingReceipt(t *testing.T) {
	setupLandingsTable := func(t *testing.T, s *store.Store) {
		t.Helper()
	}

	markLandedWithFinalReceipt := func(t *testing.T, s *store.Store, id, docPath string, at time.Time) {
		t.Helper()
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			body, _ := json.Marshal(map[string]any{
				"item_id":        id,
				"criterion_id":   "c1",
				"criterion_hash": item.CriterionHash("Advance or settle " + docPath + " per its design stage"),
				"verdict":        "done",
				"claim_class":    item.ClaimVerification,
				"reason":         "landed",
				"evidence":       []string{"gate-verdict-1"},
				"actor_kind":     "mechanical",
			})
			if _, err := item.RecordVerdict(context.Background(), tx, record.Envelope{Kind: item.VerdictRecordKind, CreatedAt: at, Payload: body}); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, id); err != nil {
				return err
			}
			return land.SeedLandings(tx, land.SeedLanding{
				LandingID:  "land-1",
				ItemID:     id,
				RunID:      "run-1",
				VerdictID:  "v-1",
				Result:     land.ResultLanded,
				TrunkAfter: "sha-1",
				EventSeq:   1,
				Kind:       land.KindFinal,
			})
		}); err != nil {
			t.Fatalf("mark landed with final receipt: %v", err)
		}
	}

	assertDemoted := func(t *testing.T, s *store.Store, id string) {
		t.Helper()
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
			t.Fatalf("state = %q, want in-queue", got)
		}
		if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, id); got != "plan" {
			t.Fatalf("seat = %q, want plan", got)
		}
		if got := column(t, s, `SELECT kind FROM landings WHERE landing_id='land-1'`); got != "early" {
			t.Fatalf("landings.kind = %q, want early (no lingering final receipt on open item)", got)
		}
		if n := count(t, s, `SELECT count(*) FROM landings WHERE item_id=? AND result='landed' AND COALESCE(kind, 'final')='final'`, id); n != 0 {
			t.Fatalf("final landed receipts remaining = %d, want 0", n)
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			cur, err := item.CurrentLanding(r, id)
			if err != nil {
				return err
			}
			if cur != nil {
				t.Fatalf("CurrentLanding = %+v, want nil after demotion to early", cur)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("sync-plan-design-mirror", func(t *testing.T) {
		s := syncStore(t)
		setupLandingsTable(t, s)

		docs := []item.SyncDocument{
			doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n"),
			doc("docs/design/topic.md", "---\ntitle: Topic\nstage: DESIGN\n---\n# Topic\n"),
		}
		idxOpen := indexForStages(
			map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
			map[string]string{"docs/design/topic.md": "DESIGN"},
		)
		syncWithIndex(t, s, idxOpen, syncAt, docs...)

		id := "item-design-design-topic"
		markLandedWithFinalReceipt(t, s, id, "docs/design/topic.md", syncAt.Add(time.Minute))

		docs[1] = doc("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n")
		idxNext := indexForStages(
			map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
			map[string]string{"docs/design/topic.md": "DECIDED"},
		)
		report := syncWithIndex(t, s, idxNext, syncAt.Add(2*time.Minute), docs...)
		if len(report.Updated) != 1 || report.Updated[0] != id {
			t.Fatalf("updated = %v, want [%s]", report.Updated, id)
		}
		assertDemoted(t, s, id)
	})

	t.Run("sync-design-landing", func(t *testing.T) {
		s := syncStore(t)
		setupLandingsTable(t, s)

		idxOpen := indexForStages(
			map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
			map[string]string{"docs/design/standalone.md": "DESIGN"},
		)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
				DocPath:    "docs/design/standalone.md",
				DocContent: []byte("---\ntitle: Standalone\nstage: DESIGN\n---\n# Standalone\n"),
				At:         syncAt,
				Index:      idxOpen,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}

		id := "item-design-design-standalone"
		markLandedWithFinalReceipt(t, s, id, "docs/design/standalone.md", syncAt.Add(time.Minute))

		idxNext := indexForStages(
			map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
			map[string]string{"docs/design/standalone.md": "DECIDED"},
		)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			report, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
				DocPath:    "docs/design/standalone.md",
				DocContent: []byte("---\ntitle: Standalone\nstage: DECIDED\n---\n# Standalone\n"),
				At:         syncAt.Add(2 * time.Minute),
				Index:      idxNext,
			})
			if err != nil {
				return err
			}
			if len(report.Updated) != 1 || report.Updated[0] != id {
				t.Fatalf("updated = %v, want [%s]", report.Updated, id)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		assertDemoted(t, s, id)
	})
}

func TestSyncStrictNonDesignFolderRouting(t *testing.T) {
	syncWithRoot := func(t *testing.T, s *store.Store, root string, idx *vantage.VantageIndex, designDirs []string, docs ...item.SyncDocument) item.SyncReport {
		t.Helper()
		var report item.SyncReport
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			var err error
			report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
				Root:       root,
				Documents:  docs,
				Index:      idx,
				DesignDirs: designDirs,
				At:         syncAt,
			})
			return err
		}); err != nil {
			t.Fatalf("sync failed: %v", err)
		}
		return report
	}

	t.Run("default-design-dirs-and-exclusions", func(t *testing.T) {
		s := syncStore(t)
		idx := indexForStages(
			map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"},
			map[string]string{
				"docs/design/unstaged.md":         "DESIGN",
				"docs/research/opted-in.md":       "DESIGN",
				"docs/design/title-double.md":     "DESIGN",
				"docs/design/title-single.md":     "DESIGN",
				"docs/design/in-reference.md":     "DESIGN",
				"docs/design/in-references.md":    "DESIGN",
				"docs/design/no-actions.md":       "DESIGN",
				"docs/design/no-actions-built.md": "BUILT",
			},
		)
		roadmap := strings.Join([]string{
			"# Roadmap",
			"- [Research note](research/note.md)",
			"- [Example](examples/demo.md)",
			"- [Plan](plans/plan.md)",
			"- [Reference doc](reference/ref.md)",
			"- [Unstaged design](design/unstaged.md)",
			"- [Opted-in research](research/opted-in.md)",
			`- [Double title ref](design/title-double.md "reference")`,
			`- [Single title ref](design/title-single.md 'reference')`,
			"- [No actions design](design/no-actions.md)",
			"- [No actions built](design/no-actions-built.md)",
			"## Reference",
			"- [In Reference](design/in-reference.md)",
			"## References",
			"- [In References](design/in-references.md)",
		}, "\n")
		docs := []item.SyncDocument{
			doc("docs/roadmap.md", roadmap),
			doc("docs/research/note.md", "# Research Note\n"),
			doc("docs/examples/demo.md", "# Example\n"),
			doc("docs/plans/plan.md", "# Plan\n"),
			doc("docs/reference/ref.md", "# Reference\n"),
			doc("docs/design/unstaged.md", "# Unstaged Design\n"),
			doc("docs/research/opted-in.md", "---\nstage: DESIGN\n---\n# Opted-In Research\n"),
			doc("docs/design/title-double.md", "---\nstage: DESIGN\n---\n# Title Double\n"),
			doc("docs/design/title-single.md", "---\nstage: DESIGN\n---\n# Title Single\n"),
			doc("docs/design/in-reference.md", "---\nstage: DESIGN\n---\n# In Reference\n"),
			doc("docs/design/in-references.md", "---\nstage: DESIGN\n---\n# In References\n"),
			doc("docs/design/no-actions.md", "---\nstage: DESIGN\nplanning-actions: none\n---\n# No Actions\n"),
			doc("docs/design/no-actions-built.md", "---\nstage: BUILT\nplanning-actions: none\n---\n# No Actions Built\n"),
		}

		report := syncWithRoot(t, s, "", idx, nil, docs...)
		wantCreated := map[string]bool{
			"item-design-design-unstaged":   true,
			"item-design-research-opted-in": true,
		}
		if len(report.Created) != len(wantCreated) {
			t.Fatalf("created = %v, want exactly %v", report.Created, wantCreated)
		}
		for _, id := range report.Created {
			if !wantCreated[id] {
				t.Fatalf("unexpected created item %q (created=%v)", id, report.Created)
			}
		}
		if n := count(t, s, `SELECT count(*) FROM items WHERE item_id LIKE 'item-graduate-%'`); n != 0 {
			t.Fatalf("expected 0 graduation items for planning-actions: none, got %d", n)
		}
	})

	t.Run("configured-design-dirs-via-settings", func(t *testing.T) {
		s := syncStore(t)
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[sync]\ndesign_dirs = [\"docs/rfcs/\", \"docs/architecture\"]\n"), 0644); err != nil {
			t.Fatal(err)
		}
		idx := indexForStages(
			map[string]string{"DESIGN": "open"},
			map[string]string{
				"docs/rfcs/rfc1.md":         "DESIGN",
				"docs/architecture/arch.md": "DESIGN",
				"docs/design/unstaged.md":   "DESIGN",
				"docs/research/note.md":     "DESIGN",
			},
		)
		docs := []item.SyncDocument{
			doc("docs/roadmap.md", "# Roadmap\n- [RFC](rfcs/rfc1.md)\n- [Arch](architecture/arch.md)\n- [Unstaged](design/unstaged.md)\n- [Research](research/note.md)\n"),
			doc("docs/rfcs/rfc1.md", "# RFC 1\n"),
			doc("docs/architecture/arch.md", "# Architecture\n"),
			doc("docs/design/unstaged.md", "# Unstaged Design\n"),
			doc("docs/research/note.md", "# Research\n"),
		}

		report := syncWithRoot(t, s, root, idx, nil, docs...)
		wantCreated := map[string]bool{
			"item-design-rfcs-rfc1":         true,
			"item-design-architecture-arch": true,
		}
		if len(report.Created) != len(wantCreated) {
			t.Fatalf("created = %v, want %v", report.Created, wantCreated)
		}
		for _, id := range report.Created {
			if !wantCreated[id] {
				t.Fatalf("unexpected created item %q", id)
			}
		}
	})

	t.Run("explicit-empty-design-dirs-staged-only-and-closes-unrouted", func(t *testing.T) {
		s := syncStore(t)
		root := t.TempDir()
		idx := indexForStages(
			map[string]string{"DESIGN": "open"},
			map[string]string{
				"docs/design/unstaged.md":   "DESIGN",
				"docs/research/opted-in.md": "DESIGN",
			},
		)
		docs := []item.SyncDocument{
			doc("docs/roadmap.md", "# Roadmap\n- [Unstaged](design/unstaged.md)\n- [Opted-in](research/opted-in.md)\n- [Legacy](research/legacy.md)\n"),
			doc("docs/design/unstaged.md", "# Unstaged Design\n"),
			doc("docs/research/opted-in.md", "---\nstage: DESIGN\n---\n# Opted-In\n"),
			doc("docs/research/legacy.md", "# Legacy\n"),
		}

		// Initial sync with default design_dirs creates item-design-design-unstaged and item-design-research-opted-in.
		syncWithRoot(t, s, root, idx, nil, docs...)
		if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-unstaged'`); st != "in-queue" {
			t.Fatalf("initial unstaged design state = %q, want in-queue", st)
		}

		// Seed a previously created unrouted item-design-* row (e.g. from before strict routing).
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.Apply(context.Background(), tx, record.Envelope{
				Kind:      item.RecordKind,
				CreatedAt: syncAt,
				Payload:   []byte(`{"item_id":"item-design-research-legacy","title":"Legacy","body_ref":"docs/research/legacy.md","design_doc":"docs/research/legacy.md","seat":"design","state":"in-queue","criteria":[{"criterion_id":"c1","text":"legacy","claim_class":"verification-only"}]}`),
			})
			return err
		}); err != nil {
			t.Fatalf("seeding legacy unrouted row: %v", err)
		}

		// Reconfigure to explicit empty design_dirs = [] (staged-only).
		if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[sync]\ndesign_dirs = []\n"), 0644); err != nil {
			t.Fatal(err)
		}
		syncWithRoot(t, s, root, idx, nil, docs...)

		if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-research-opted-in'`); st != "in-queue" {
			t.Fatalf("staged opt-in state = %q, want in-queue", st)
		}
		if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-unstaged'`); st != "closed" {
			t.Fatalf("unstaged design after design_dirs=[] state = %q, want closed", st)
		}
		if st := column(t, s, `SELECT state FROM items WHERE item_id='item-design-research-legacy'`); st != "closed" {
			t.Fatalf("previously created unrouted row state = %q, want closed", st)
		}
	})
}

func TestSyncDesignExistingCompanionPlanDoesNotRequestAuthoring(t *testing.T) {
	stages := map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}
	designDoc := "---\ntitle: \"Topic\"\nstatus: accepted\nstage: DECIDED\n---\n# Topic\n"
	roadmapDoc := doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n")
	planWithTask := func(stage string) string {
		return "---\ntitle: \"Topic Plan\"\nstatus: accepted\nstage: " + stage + "\nplanning-actions: none\ndepends-on:\n  - topic.md\n---\n# Topic Plan\n\n## Tasks\n\n### Task t1: Build topic\n- **After:** none\n- **Seat:** build\n- **Criteria:**\n  - **c1:** Build topic.\n"
	}

	t.Run("sketch-companion-plan-exists", func(t *testing.T) {
		s := syncStore(t)
		idx := indexForStages(stages, map[string]string{
			"docs/design/topic.md":      "DECIDED",
			"docs/design/topic-plan.md": "SKETCH",
		})
		syncWithIndex(t, s, idx, syncAt,
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
			doc("docs/design/topic-plan.md", planWithTask("SKETCH")),
		)
		got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-design-design-topic' AND criterion_id='c1'`)
		if strings.Contains(got, "Author the companion") {
			t.Fatalf("c1 = %q, must not request authoring an existing companion plan", got)
		}
	})

	t.Run("decided-companion-plan-with-unfinished-task", func(t *testing.T) {
		s := syncStore(t)
		idx := indexForStages(stages, map[string]string{
			"docs/design/topic.md":      "DECIDED",
			"docs/design/topic-plan.md": "DECIDED",
		})
		syncWithIndex(t, s, idx, syncAt,
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
			doc("docs/design/topic-plan.md", planWithTask("DECIDED")),
		)
		if got := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-design-design-topic'`); got != 0 {
			t.Fatalf("sync-design rows = %d, want none once companion task is imported", got)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id='item-topic-t1'`); got != "in-queue" {
			t.Fatalf("companion task state = %q, want in-queue", got)
		}
	})

	t.Run("decided-companion-plan-all-tasks-finished", func(t *testing.T) {
		s := syncStore(t)
		idx := indexForStages(stages, map[string]string{
			"docs/design/topic.md":      "DECIDED",
			"docs/design/topic-plan.md": "DECIDED",
		})
		syncWithIndex(t, s, idx, syncAt,
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
			doc("docs/design/topic-plan.md", planWithTask("DECIDED")),
		)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id='item-topic-t1'`)
			return err
		}); err != nil {
			t.Fatalf("mark companion task landed: %v", err)
		}
		syncWithIndex(t, s, idx, syncAt.Add(time.Minute),
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
			doc("docs/design/topic-plan.md", planWithTask("DECIDED")),
		)
		if got := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-design-design-topic'`); got != 0 {
			t.Fatalf("sync-design rows = %d, want none once companion tasks are imported", got)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id='item-topic-t1'`); got != "landed" {
			t.Fatalf("companion task state = %q, want landed", got)
		}
	})

	t.Run("built-companion-plan-exists", func(t *testing.T) {
		s := syncStore(t)
		idx := indexForStages(stages, map[string]string{
			"docs/design/topic.md":      "DECIDED",
			"docs/design/topic-plan.md": "BUILT",
		})
		syncWithIndex(t, s, idx, syncAt,
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
			doc("docs/design/topic-plan.md", planWithTask("BUILT")),
		)
		got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-design-design-topic' AND criterion_id='c1'`)
		if strings.Contains(got, "Author the companion") {
			t.Fatalf("c1 = %q, must not request authoring an existing BUILT companion plan", got)
		}
		if got != "Verify docs/design/topic.md against HEAD and advance its stage to BUILT" {
			t.Fatalf("c1 = %q, want completion verification wording", got)
		}
	})

	t.Run("stale-authoring-criterion-heals-when-companion-plan-lands", func(t *testing.T) {
		s := syncStore(t)
		idxNoPlan := indexForStages(stages, map[string]string{"docs/design/topic.md": "DECIDED"})
		syncWithIndex(t, s, idxNoPlan, syncAt,
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
		)
		if got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-design-design-topic' AND criterion_id='c1'`); !strings.Contains(got, "Author the companion docs/design/topic-plan.md") {
			t.Fatalf("initial c1 = %q, want authoring wording when plan is absent", got)
		}

		idxWithPlan := indexForStages(stages, map[string]string{
			"docs/design/topic.md":      "DECIDED",
			"docs/design/topic-plan.md": "DECIDED",
		})
		syncWithIndex(t, s, idxWithPlan, syncAt.Add(time.Minute),
			roadmapDoc,
			doc("docs/design/topic.md", designDoc),
			doc("docs/design/topic-plan.md", planWithTask("DECIDED")),
		)
		if got := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-topic'`); got != "resolved-elsewhere" {
			t.Fatalf("settled design state = %q, want resolved-elsewhere", got)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id='item-topic-t1'`); got != "in-queue" {
			t.Fatalf("companion task state = %q, want in-queue", got)
		}
	})

	t.Run("sync-design-landing-with-existing-companion-plan", func(t *testing.T) {
		s := syncStore(t)
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "docs/design/topic.md"), []byte(designDoc), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "docs/design/topic-plan.md"), []byte(planWithTask("DECIDED")), 0o644); err != nil {
			t.Fatal(err)
		}
		idx := indexForStages(stages, map[string]string{
			"docs/design/topic.md":      "DECIDED",
			"docs/design/topic-plan.md": "DECIDED",
		})
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
				Root:       root,
				DocPath:    "docs/design/topic.md",
				DocContent: []byte(designDoc),
				At:         syncAt,
				Index:      idx,
			})
			return err
		}); err != nil {
			t.Fatalf("SyncDesignLanding: %v", err)
		}
		got := column(t, s, `SELECT text FROM item_criteria WHERE item_id='item-design-design-topic' AND criterion_id='c1'`)
		if strings.Contains(got, "Author the companion") {
			t.Fatalf("SyncDesignLanding c1 = %q, must not request authoring an existing companion plan", got)
		}
	})
}

func TestAcceptedDecidedDesignSettlesWhenCompanionTasksSync(t *testing.T) {
	stages := map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"}
	design := "---\ntitle: Topic\nstatus: accepted\nstage: DECIDED\n---\n# Topic\n"
	roadmap := doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n")
	plan := doc("docs/design/topic-plan.md", `---
title: Topic Plan
status: accepted
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
# Topic Plan

## Tasks

### Task s1: First slice
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Slice builds.
`)
	idx := indexForStages(stages, map[string]string{
		"docs/design/topic.md":      "DECIDED",
		"docs/design/topic-plan.md": "DECIDED",
	})

	t.Run("does not create redundant design item", func(t *testing.T) {
		s := syncStore(t)
		report := syncWithIndex(t, s, idx, syncAt,
			roadmap,
			doc("docs/design/topic.md", design),
			plan,
		)
		if slices.Contains(report.Created, "item-design-design-topic") {
			t.Fatalf("created = %v, must not create an open plan-seat design item after companion task sync", report.Created)
		}
		if got := count(t, s, `SELECT count(*) FROM items WHERE item_id='item-design-design-topic'`); got != 0 {
			t.Fatalf("sync-design rows = %d, want 0", got)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id='item-topic-s1'`); got != "in-queue" {
			t.Fatalf("companion task state = %q, want in-queue", got)
		}
	})

	t.Run("resolves existing open design item and does not reopen it", func(t *testing.T) {
		s := syncStore(t)
		withoutPlan := indexForStages(stages, map[string]string{"docs/design/topic.md": "DECIDED"})
		syncWithIndex(t, s, withoutPlan, syncAt, roadmap, doc("docs/design/topic.md", design))
		designID := "item-design-design-topic"
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "in-queue" {
			t.Fatalf("initial design state = %q, want in-queue", got)
		}

		report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), roadmap, doc("docs/design/topic.md", design), plan)
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "resolved-elsewhere" {
			t.Fatalf("after companion sync design state = %q, want resolved-elsewhere", got)
		}
		if !slices.Contains(report.Updated, designID) {
			t.Fatalf("updated = %v, want settled design %s", report.Updated, designID)
		}

		report = syncWithIndex(t, s, idx, syncAt.Add(2*time.Minute), roadmap, doc("docs/design/topic.md", design), plan)
		if slices.Contains(report.Updated, designID) {
			t.Fatalf("repeated sync updated settled design: %v", report.Updated)
		}
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "resolved-elsewhere" {
			t.Fatalf("repeated sync design state = %q, want resolved-elsewhere", got)
		}
	})
}

func TestLandedDecidedDesignWhoseCompanionTasksAllLandedIsNotReopened(t *testing.T) {
	s := syncStore(t)
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n"),
		doc("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n"),
		doc("docs/design/topic-plan.md", `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task s1: First slice
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Slice builds.
`),
	}
	idx := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/topic.md": "DECIDED", "docs/design/topic-plan.md": "DECIDED"},
	)
	syncWithIndex(t, s, idx, syncAt, docs...)

	designID := "item-design-design-topic"
	taskID := "item-topic-s1"
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, taskID); got != "in-queue" {
		t.Fatalf("companion task %s state = %q, want in-queue", taskID, got)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id IN (?, ?)`, designID, taskID)
		return err
	}); err != nil {
		t.Fatalf("land design and task: %v", err)
	}

	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...)
	if len(report.Updated) != 0 {
		t.Fatalf("updated = %v, want none: DECIDED design with all companion tasks landed must stay landed", report.Updated)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "landed" {
		t.Fatalf("design state = %q, want landed", got)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind=? AND object_id=?`, item.VerdictsWithdrawnKind, designID); n != 0 {
		t.Fatalf("verdicts-withdrawn events = %d, want 0", n)
	}
}

func TestLandedDecidedDesignWhoseCompanionTasksAreQueuedIsNotReopened(t *testing.T) {
	s := syncStore(t)
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", "# Roadmap\n- [Topic](design/topic.md)\n"),
		doc("docs/design/topic.md", "---\ntitle: Topic\nstage: DECIDED\n---\n# Topic\n"),
		doc("docs/design/topic-plan.md", `---
title: Topic Plan
stage: DECIDED
planning-actions: none
depends-on:
  - topic.md
---
## Tasks

### Task s1: First slice
- **After:** none
- **Seat:** build
- **Criteria:**
  - **c1:** Slice builds.
`),
	}
	idx := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{"docs/design/topic.md": "DECIDED", "docs/design/topic-plan.md": "DECIDED"},
	)
	syncWithIndex(t, s, idx, syncAt, docs...)

	designID := "item-design-design-topic"
	taskID := "item-topic-s1"
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, taskID); got != "in-queue" {
		t.Fatalf("companion task %s state = %q, want in-queue", taskID, got)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, designID)
		return err
	}); err != nil {
		t.Fatalf("land design: %v", err)
	}

	report := syncWithIndex(t, s, idx, syncAt.Add(time.Minute), docs...)
	if len(report.Updated) != 0 {
		t.Fatalf("updated = %v, want none: DECIDED design with queued companion tasks and no design work must stay landed", report.Updated)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "landed" {
		t.Fatalf("design state = %q, want landed", got)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind=? AND object_id=?`, item.VerdictsWithdrawnKind, designID); n != 0 {
		t.Fatalf("verdicts-withdrawn events = %d, want 0", n)
	}
}

// TILLR-235: a design item held by an owner conflict whose obstacle is "definition" must
// leave that hold when sync-design sees its document DECIDED with no open questions,
// or the stale hold keeps the item blocked and the settled-decision alert open.
func TestSyncDesignDecidedReleasesStaleDefinitionConflictHold(t *testing.T) {
	s := syncStore(t)
	designID := "item-design-design-tillr-235"
	docPath := "docs/design/tillr-235.md"
	idxOpen := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{docPath: "DESIGN"},
	)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:    docPath,
			DocContent: []byte("---\ntitle: TILLR-235\nstage: DESIGN\n---\n# TILLR-235\n"),
			At:         syncAt,
			Index:      idxOpen,
		})
		if err != nil {
			return err
		}
		// The worker reported OBSTACLE: definition, and the owner conflict holds the item.
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:   "conflict-run-" + designID + "-a1-n1",
			ItemID:       designID,
			RunID:        "run-" + designID + "-a1-n1",
			Text:         "definition is ambiguous",
			WaitingOn:    "owner",
			Status:       "owner",
			ObstacleKind: "definition",
		}, syncAt.Add(time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "blocked" {
		t.Fatalf("conflict-held state = %q, want blocked", got)
	}

	idxDecided := indexForStages(
		map[string]string{"DESIGN": "open", "DECIDED": "ready", "BUILT": "built"},
		map[string]string{docPath: "DECIDED"},
	)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		report, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			DocPath:    docPath,
			DocContent: []byte("---\ntitle: TILLR-235\nstage: DECIDED\n---\n# TILLR-235\n"),
			At:         syncAt.Add(2 * time.Minute),
			Index:      idxDecided,
		})
		if err != nil {
			return err
		}
		if len(report.Updated) != 1 || report.Updated[0] != designID {
			t.Fatalf("SyncDesignLanding updated = %v, want [%s]", report.Updated, designID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT seat FROM items WHERE item_id=?`, designID); got != "plan" {
		t.Fatalf("decided seat = %q, want plan", got)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, designID); got != "in-queue" {
		t.Fatalf("decided state = %q, want in-queue", got)
	}
	if got := column(t, s, `SELECT COALESCE(waiting_on, '') FROM items WHERE item_id=?`, designID); got != "" {
		t.Fatalf("decided waiting_on = %q, want the stale hold cleared", got)
	}
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error {
		conflicts, err := item.ReadConflicts(rd)
		if err != nil {
			return err
		}
		if c := conflicts[designID]; c.Status == "owner" {
			t.Fatalf("conflict status = %q after DECIDED sync, want it resolved", c.Status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSyncLandingOneRoadmapDesignDoesNotCloseSiblings(t *testing.T) {
	s := syncStore(t)
	idx := indexForStages(
		map[string]string{"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"},
		map[string]string{
			"docs/design/status-bar.md":        "DECIDED",
			"docs/design/ui-storybook.md":      "DECIDED",
			"docs/design/cached-compaction.md": "DECIDED",
		},
	)
	roadmap := strings.Join([]string{
		"# Roadmap",
		"1. [Status Bar](docs/design/status-bar.md)",
		"2. [UI Storybook](docs/design/ui-storybook.md)",
		"3. [Cached Compaction](docs/design/cached-compaction.md)",
	}, "\n")
	designDocs := []item.SyncDocument{
		doc("docs/design/status-bar.md", "---\ntitle: \"Status Bar\"\nstage: DECIDED\n---\n# Status Bar\n"),
		doc("docs/design/ui-storybook.md", "---\ntitle: \"UI Storybook\"\nstage: DECIDED\n---\n# UI Storybook\n"),
		doc("docs/design/cached-compaction.md", "---\ntitle: \"Cached Compaction\"\nstage: DECIDED\n---\n# Cached Compaction\n"),
	}
	allDocs := append([]item.SyncDocument{doc("roadmap.md", roadmap)}, designDocs...)

	r1 := syncWithInput(t, s, item.SyncInput{
		Documents: allDocs,
		Roadmaps:  []string{"roadmap.md"},
		Partial:   true,
		Index:     idx,
		At:        syncAt,
	})
	if len(r1.Created) != 3 {
		t.Fatalf("created = %v, want 3 design items", r1.Created)
	}
	for _, id := range []string{
		"item-design-design-status-bar",
		"item-design-design-ui-storybook",
		"item-design-design-cached-compaction",
	} {
		if got := column(t, s, `SELECT roadmap_file FROM items WHERE item_id=?`, id); got != "roadmap.md" {
			t.Fatalf("%s roadmap_file = %q, want roadmap.md", id, got)
		}
	}

	// Land item-design-design-status-bar.
	exec(t, s, `UPDATE items SET state = 'landed' WHERE item_id = 'item-design-design-status-bar'`)

	// 1. An unscoped sync (without root roadmap.md in Documents) must not close
	// still-routed sibling items whose governing roadmap was not mirrored.
	syncWithInput(t, s, item.SyncInput{
		Documents: designDocs,
		Index:     idx,
		At:        syncAt.Add(time.Minute),
	})
	for _, id := range []string{"item-design-design-ui-storybook", "item-design-design-cached-compaction"} {
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
			t.Fatalf("after unscoped sync 1, sibling %s state = %q, want in-queue", id, got)
		}
	}
	// 2. A second unscoped sync must also leave them open (roadmap_file preserved).
	syncWithInput(t, s, item.SyncInput{
		Documents: designDocs,
		Index:     idx,
		At:        syncAt.Add(2 * time.Minute),
	})
	for _, id := range []string{"item-design-design-ui-storybook", "item-design-design-cached-compaction"} {
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
			t.Fatalf("after unscoped sync 2, sibling %s state = %q, want in-queue", id, got)
		}
	}
	// 3. A scoped sync on a different roadmap must also leave them open.
	syncWithInput(t, s, item.SyncInput{
		Documents: append([]item.SyncDocument{doc("docs/other/roadmap.md", "# Other\n")}, designDocs...),
		Roadmaps:  []string{"docs/other/roadmap.md"},
		Partial:   true,
		Index:     idx,
		At:        syncAt.Add(3 * time.Minute),
	})
	for _, id := range []string{"item-design-design-ui-storybook", "item-design-design-cached-compaction"} {
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
			t.Fatalf("after other-roadmap sync, sibling %s state = %q, want in-queue", id, got)
		}
	}
	// 4. Re-syncing with --roadmap roadmap.md keeps both siblings in-queue.
	syncWithInput(t, s, item.SyncInput{
		Documents: allDocs,
		Roadmaps:  []string{"roadmap.md"},
		Partial:   true,
		Index:     idx,
		At:        syncAt.Add(4 * time.Minute),
	})

	for _, id := range []string{"item-design-design-ui-storybook", "item-design-design-cached-compaction"} {
		if got := column(t, s, `SELECT state FROM items WHERE item_id=?`, id); got != "in-queue" {
			t.Fatalf("sibling %s state = %q, want in-queue", id, got)
		}
	}

	// 5. Explicitly unrouting a sibling on its mirrored roadmap still closes it.
	unroutedRoadmap := strings.Join([]string{
		"# Roadmap",
		"1. [Status Bar](docs/design/status-bar.md)",
		"2. [UI Storybook](docs/design/ui-storybook.md)",
	}, "\n")
	syncWithInput(t, s, item.SyncInput{
		Documents: append([]item.SyncDocument{doc("roadmap.md", unroutedRoadmap)}, designDocs...),
		Roadmaps:  []string{"roadmap.md"},
		Partial:   true,
		Index:     idx,
		At:        syncAt.Add(5 * time.Minute),
	})
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-ui-storybook'`); got != "in-queue" {
		t.Fatalf("still-routed sibling state = %q, want in-queue", got)
	}
	if got := column(t, s, `SELECT state FROM items WHERE item_id='item-design-design-cached-compaction'`); got != "closed" {
		t.Fatalf("unrouted sibling state = %q, want closed", got)
	}
	if got := column(t, s, `SELECT close_reason FROM items WHERE item_id='item-design-design-cached-compaction'`); got != "design no longer routed by mirrored roadmap" {
		t.Fatalf("unrouted sibling close_reason = %q", got)
	}
}

// The post-landing sync of a landed graduation names its deleted source document: there
// is nothing to mirror, so it returns no error. A non-graduation origin still fails.
func TestPostLandingSyncSkipsAMissingSourceOfALandedGraduation(t *testing.T) {
	s := syncStore(t)
	root := t.TempDir()
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		report, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			Root:         root,
			DocPath:      "docs/design/gone.md",
			OriginItemID: "item-graduate-design-gone",
			At:           syncAt,
		})
		if err != nil {
			return err
		}
		if len(report.Created) != 0 || len(report.Updated) != 0 {
			t.Fatalf("graduation sync changed items: %+v", report)
		}
		return nil
	}); err != nil {
		t.Fatalf("graduation sync of a deleted source failed: %v", err)
	}
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SyncDesignLanding(context.Background(), tx, item.SyncDesignLandingInput{
			Root:         root,
			DocPath:      "docs/design/gone.md",
			OriginItemID: "item-origin-req",
			At:           syncAt,
		})
		return err
	})
	if err == nil {
		t.Fatal("a missing design document from a non-graduation origin must still fail")
	}
}

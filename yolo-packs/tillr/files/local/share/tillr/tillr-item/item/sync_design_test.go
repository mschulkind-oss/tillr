package item_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func syncWithIndex(t *testing.T, s *store.Store, idx *vantage.VantageIndex, at time.Time, docs ...item.SyncDocument) item.SyncReport {
	t.Helper()
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Documents: docs,
			Index:     idx,
			At:        at,
		})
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
					_, err := item.Close(context.Background(), tx, id, "superseded", "operator", syncAt.Add(2*time.Minute))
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

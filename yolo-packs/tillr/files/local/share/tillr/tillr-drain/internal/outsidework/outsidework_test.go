package outsidework

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func setupOutsideWorkStore(t *testing.T, itemIDs ...string) (string, time.Time) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range itemIDs {
			payload, err := json.Marshal(map[string]any{
				"item_id":       id,
				"title":         "Title for " + id,
				"state":         "in-queue",
				"seat":          "build",
				"workflow":      item.SingleWorkerWorkflow,
				"allowed_paths": []string{},
				"blocked_by":    []string{},
				"criteria":      []map[string]string{{"criterion_id": "c1", "text": "Criterion one"}},
			})
			if err != nil {
				return err
			}
			if _, err := item.Apply(ctx, tx, record.Envelope{
				Kind:      item.RecordKind,
				ID:        id,
				CreatedAt: now,
				Payload:   payload,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed items: %v", err)
	}
	return dbPath, now
}

func TestOutsideWorkSettingsForStoreAndRuntimeOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, _ := setupOutsideWorkStore(t, "item-a")

	base := settings.OutsideWorkSettings{
		MaxBlockChainDepth:    3,
		MaxBlockChainDepthSet: true,
	}
	got, err := SettingsForStore(ctx, dbPath, base)
	if err != nil {
		t.Fatalf("SettingsForStore(no table): %v", err)
	}
	if got.MaxBlockChainDepth != 3 {
		t.Fatalf("got = %+v, want base settings", got)
	}

	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at INTEGER NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES('outside_work', '{"max_block_chain_depth":4}', 'operator', 1000, 'owner')`)
		return err
	}); err != nil {
		t.Fatalf("insert drain_runtime_config: %v", err)
	}

	got, err = SettingsForStore(ctx, dbPath, base)
	if err != nil {
		t.Fatalf("SettingsForStore(with override): %v", err)
	}
	if got.MaxBlockChainDepth != 4 {
		t.Fatalf("got = %+v, want overridden (7, 12, 4)", got)
	}
}

func TestOutsideWorkConcurrentSettleContinueAndSavedRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-a", "item-b")
	cfg := settings.OutsideWorkSettings{
		MaxBlockChainDepth: 3,
	}
	entry := item.OutsideWorkEntry{
		Title:    "Parser fails on trailing comment",
		Words:    "Observed parser failure on multi-line block with trailing comment.",
		CauseKey: "parser:trailing-comment",
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	results := make([]item.OutsideWorkResult, 2)
	items := []string{"item-a", "item-b"}
	runs := []string{"run-a-1", "run-b-1"}
	for i := range items {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = SettleContinue(ctx, "", dbPath, items[idx], runs[idx], []item.OutsideWorkEntry{entry}, cfg, now)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("SettleContinue[%d]: %v", i, err)
		}
	}
	pending := results[0].PendingTriage + results[1].PendingTriage
	if pending != 2 {
		t.Fatalf("pending_triage=%d, want 2 (results=%+v)", pending, results)
	}
	if results[0].Results[0].Disposition != item.OutsideWorkDispositionPendingTriage || results[1].Results[0].Disposition != item.OutsideWorkDispositionPendingTriage {
		t.Fatalf("dispositions = %q, %q; want pending-triage", results[0].Results[0].Disposition, results[1].Results[0].Disposition)
	}

	// Verify RecordSavedRef updates saved_ref on item_followups.
	linkID := results[0].Results[0].FollowupLinkID
	if err := RecordSavedRef(ctx, dbPath, linkID, "refs/tillr/ended/run-a-1", now); err != nil {
		t.Fatalf("RecordSavedRef: %v", err)
	}
	s, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		recs, err := item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-a"})
		if err != nil {
			return err
		}
		if len(recs) != 1 || recs[0].SavedRef != "refs/tillr/ended/run-a-1" {
			t.Fatalf("recs = %+v, want saved_ref=refs/tillr/ended/run-a-1", recs)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}

func TestOutsideWorkCycleAndDepthGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-a", "item-b", "item-c")
	cfg := settings.OutsideWorkSettings{
		MaxBlockChainDepth: 2,
	}

	// Wire item-c -> blocked_by item-a so self-blocking item-a on item-c creates a transitive cycle.
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_edges(item_id, blocked_by, kind) VALUES('item-c', 'item-a', 'blocked_by')`)
		return err
	}); err != nil {
		t.Fatalf("insert edge: %v", err)
	}
	s.Close()

	res, err := SettleSurfaceBlock(ctx, "", dbPath, "item-a", "run-a-1", item.OutsideWorkEntry{
		Title: "Title for item-c",
		Words: "Needs item-c first.",
	}, cfg, now)
	if err != nil {
		t.Fatalf("SettleSurfaceBlock(cycle): %v", err)
	}
	if !res.Refused || res.RefusalReason != "edge-cycle" {
		t.Fatalf("res = %+v, want Refused with edge-cycle", res)
	}

	// Verify item-a remained in-queue (unparked).
	sr, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
			return err
		}
		if state != "in-queue" {
			t.Fatalf("item-a state = %q, want in-queue after refused cycle", state)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	sr.Close()

	// Chain depth test with max_block_chain_depth = 2:
	// item-a self-blocks on item-b (depth 1: ok)
	resAB, err := SettleSurfaceBlock(ctx, "", dbPath, "item-a", "run-a-2", item.OutsideWorkEntry{
		Title: "Title for item-b",
		Words: "Needs item-b.",
	}, cfg, now)
	if err != nil || resAB.Refused || resAB.TargetItemID != "item-b" {
		t.Fatalf("SettleSurfaceBlock(A->B) = %+v, err=%v", resAB, err)
	}
	// item-b self-blocks on prereq-1 (depth 2: ok)
	resBC, err := SettleSurfaceBlock(ctx, "", dbPath, "item-b", "run-b-1", item.OutsideWorkEntry{
		Title: "Prereq 1",
		Words: "Needs prereq 1.",
	}, cfg, now)
	if err != nil || resBC.Refused {
		t.Fatalf("SettleSurfaceBlock(B->prereq1) = %+v, err=%v", resBC, err)
	}
	// prereq-1 self-blocks on prereq-2 (depth 3 > 2: refused)
	resCD, err := SettleSurfaceBlock(ctx, "", dbPath, resBC.TargetItemID, "run-p-1", item.OutsideWorkEntry{
		Title: "Prereq 2",
		Words: "Needs prereq 2.",
	}, cfg, now)
	if err != nil {
		t.Fatalf("SettleSurfaceBlock(depth 3): %v", err)
	}
	if !resCD.Refused || resCD.RefusalReason != "chain-depth-exceeded" {
		t.Fatalf("SettleSurfaceBlock(depth 3) = %+v, want chain-depth-exceeded", resCD)
	}
}

func TestOutsideWorkPolicySeatsAcceptedAndInvalidSeatsRejectedCleanly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-a", "item-b")
	cfg := settings.OutsideWorkSettings{
		MaxBlockChainDepth: 3,
	}
	seatAllowed := func(seat string) bool {
		return seat == "build" || seat == "design" || seat == "edit"
	}

	if err := RequestWorkflowCheckForEntries(t.TempDir(), []item.OutsideWorkEntry{{
		Title: "Edit handoff",
		Words: "Apply edit.",
		Seat:  "edit",
	}}); err != nil {
		t.Fatalf("RequestWorkflowCheckForEntries(edit): %v", err)
	}

	// Continue: valid "edit" seat accepted alongside invalid "bogus" seat (recorded malformed, no error).
	res, err := SettleContinueWithPolicy(ctx, "", dbPath, "item-a", "run-a-1", []item.OutsideWorkEntry{
		{
			Title: "Valid edit handoff",
			Words: "Apply the edit.",
			Seat:  "edit",
		},
		{
			Title: "Invalid bogus handoff",
			Words: "Should be rejected cleanly.",
			Seat:  "bogus",
		},
	}, cfg, seatAllowed, now)
	if err != nil {
		t.Fatalf("SettleContinueWithPolicy: %v", err)
	}
	if res.PendingTriage != 1 || len(res.Results) != 1 {
		t.Fatalf("SettleContinueWithPolicy results = %+v, want 1 pending-triage", res)
	}

	// Block: invalid "bogus" seat returns clean refusal without error, valid "edit" seat succeeds.
	blockRefused, err := SettleSurfaceBlockWithPolicy(ctx, "", dbPath, "item-a", "run-a-2", item.OutsideWorkEntry{
		Title: "Blocked by bogus seat",
		Words: "Should refuse cleanly.",
		Seat:  "bogus",
	}, cfg, seatAllowed, now)
	if err != nil {
		t.Fatalf("SettleSurfaceBlockWithPolicy(bogus): %v", err)
	}
	if !blockRefused.Refused {
		t.Fatalf("SettleSurfaceBlockWithPolicy(bogus) = %+v, want Refused=true", blockRefused)
	}

	blockEdit, err := SettleSurfaceBlockWithPolicy(ctx, "", dbPath, "item-a", "run-a-3", item.OutsideWorkEntry{
		Title: "Blocked by edit seat",
		Words: "Needs edit first.",
		Seat:  "edit",
	}, cfg, seatAllowed, now)
	if err != nil || blockEdit.Refused || blockEdit.TargetItemID == "" {
		t.Fatalf("SettleSurfaceBlockWithPolicy(edit) = %+v, err=%v", blockEdit, err)
	}

	sr, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer sr.Close()
	var malformedCount, refusedCount int
	var followups []item.OutsideWorkRecord
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, item.OutsideWorkMalformedKind).Scan(&malformedCount); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind = ?`, item.OutsideWorkBlockRefusedKind).Scan(&refusedCount); err != nil {
			return err
		}
		var err error
		followups, err = item.ListOutsideWork(r, item.OutsideWorkFilter{SourceItemID: "item-a"})
		return err
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
	if malformedCount != 1 {
		t.Fatalf("malformed events = %d, want 1", malformedCount)
	}
	if refusedCount != 1 {
		t.Fatalf("block refused events = %d, want 1", refusedCount)
	}
	if len(followups) != 2 || followups[0].Seat != "edit" || followups[1].Seat != "edit" {
		t.Fatalf("followups = %+v, want 2 edit-seat followups", followups)
	}
}

// triageSeatFixture records one pending-triage "edit" handoff, claims it under run-t, and returns
// the store path and the followup link id.
func triageSeatFixture(t *testing.T, seat string) (string, string, time.Time) {
	t.Helper()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-a")
	cfg := settings.OutsideWorkSettings{MaxBlockChainDepth: 3}
	res, err := SettleContinue(ctx, "", dbPath, "item-a", "run-a-1", []item.OutsideWorkEntry{{Title: "Handoff", Words: "Do the thing.", Seat: seat}}, cfg, now)
	if err != nil || res.PendingTriage != 1 {
		t.Fatalf("SettleContinue = %+v, err=%v", res, err)
	}
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	var linkID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_followups SET triage_run_id = 'run-t' WHERE source_item_id = 'item-a'`); err != nil {
			return err
		}
		return tx.Reader().QueryRow(`SELECT followup_link_id FROM item_followups WHERE source_item_id = 'item-a'`).Scan(&linkID)
	}); err != nil {
		t.Fatalf("claim: %v", err)
	}
	return dbPath, linkID, now
}

func filedTarget(t *testing.T, dbPath string) (seat, workflow string, explicit bool) {
	t.Helper()
	ctx := context.Background()
	sr, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer sr.Close()
	var targetID string
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT target_item_id FROM item_followups WHERE source_item_id = 'item-a'`).Scan(&targetID); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT seat, workflow FROM items WHERE item_id = ?`, targetID).Scan(&seat, &workflow); err != nil {
			return err
		}
		return r.QueryRow(`SELECT seat_explicit FROM request_words WHERE item_id = ?`, targetID).Scan(&explicit)
	}); err != nil {
		t.Fatalf("read filed item: %v", err)
	}
	return
}

func TestSettleOutsideWorkTriageAcceptsConfiguredPolicySeats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	allowed := func(seat string) bool { return seat == "build" || seat == "design" || seat == "edit" }

	for name, tc := range map[string]struct{ recSeat, decSeat string }{
		"explicit":  {"build", "edit"},
		"inherited": {"edit", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dbPath, linkID, now := triageSeatFixture(t, tc.recSeat)
			out := TriageBatchOutput{Decisions: []TriageDecision{{Action: "file", FollowupLinkIDs: []string{linkID}, Seat: tc.decSeat}}}
			if err := SettleOutsideWorkTriageWithPolicy(ctx, t.TempDir(), dbPath, "item-a", "run-t", out, allowed, now); err != nil {
				t.Fatalf("settle: %v", err)
			}
			seat, wf, explicit := filedTarget(t, dbPath)
			if seat != "edit" || wf != item.SingleWorkerWorkflow {
				t.Fatalf("filed seat=%q workflow=%q, want edit/%s", seat, wf, item.SingleWorkerWorkflow)
			}
			if !explicit {
				t.Fatalf("SeatExplicit = false, want true for non-build seat")
			}
			sr, oerr := store.OpenRead(ctx, dbPath)
			if oerr != nil {
				t.Fatal(oerr)
			}
			defer sr.Close()
			var intakeSource string
			if err := sr.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT intake_source FROM items WHERE item_id = (SELECT target_item_id FROM item_followups WHERE followup_link_id = ?)`, linkID).Scan(&intakeSource)
			}); err != nil {
				t.Fatal(err)
			}
			if intakeSource != item.IntakeSourceAlertTriage {
				t.Fatalf("outside-work triage intake_source = %q, want %q", intakeSource, item.IntakeSourceAlertTriage)
			}
		})
	}
}

func TestSettleOutsideWorkTriageRejectsUnconfiguredSeats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onlyBuild := func(seat string) bool { return seat == "build" || seat == "design" }

	cases := map[string]struct {
		recSeat, decSeat string
		allowed          func(string) bool
	}{
		"explicit-invalid":       {"build", "bogus", onlyBuild},
		"explicit-unconfigured":  {"build", "edit", onlyBuild},
		"inherited-unconfigured": {"edit", "", onlyBuild},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dbPath, linkID, now := triageSeatFixture(t, tc.recSeat)
			out := TriageBatchOutput{Decisions: []TriageDecision{{Action: "file", FollowupLinkIDs: []string{linkID}, Seat: tc.decSeat}}}
			err := SettleOutsideWorkTriageWithPolicy(ctx, t.TempDir(), dbPath, "item-a", "run-t", out, tc.allowed, now)
			if err == nil {
				t.Fatalf("settle accepted seat, want rejection")
			}
			if !strings.Contains(err.Error(), "seat") {
				t.Fatalf("error %q does not name the seat", err)
			}
			sr, oerr := store.OpenRead(ctx, dbPath)
			if oerr != nil {
				t.Fatal(oerr)
			}
			defer sr.Close()
			var filed int
			_ = sr.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow(`SELECT count(*) FROM item_followups WHERE disposition = ?`, item.OutsideWorkDispositionFiled).Scan(&filed)
			})
			if filed != 0 {
				t.Fatalf("filed rows = %d, want 0 after rejection", filed)
			}
		})
	}
}

func TestOutsideWorkTriageBriefPassesPreflight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-source", "item-open")
	laneDir := filepath.Join(t.TempDir(), "triage-1")
	rootDir := t.TempDir()
	records := []item.OutsideWorkRecord{
		{
			FollowupLinkID: "fup-1",
			Title:          "Literal {{braces}} in report title",
			Seat:           item.SeatBuild,
			DedupKey:       "parser:braces",
			Paths:          []string{"tools/tillr-drain/internal/outsidework/triage.go"},
			Criteria:       []string{"c1"},
			Words:          "Found unrelated defect with {{template}} syntax.",
		},
	}

	if err := StageOutsideWorkTriageBrief(
		ctx, dbPath, rootDir, laneDir, "ow-triage-item-source-1-1", "item-source",
		"pi-scout", 30000, "- `triage` (read-only): `pi-scout`", now, records,
	); err != nil {
		t.Fatalf("StageOutsideWorkTriageBrief: %v", err)
	}

	briefPath := filepath.Join(laneDir, "brief.md")
	raw, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("read brief.md: %v", err)
	}
	brief := string(raw)
	for _, heading := range []string{
		"## Header",
		"## Task",
		"## Scope and boundaries",
		"## Seats",
		"## Settled decisions",
		"## Facts carried",
		"## Method",
		"## Verification commands",
		"## Report shape",
		"## Stop conditions",
	} {
		if !strings.Contains(brief, heading) {
			t.Fatalf("outside-work triage brief missing %q:\n%s", heading, brief)
		}
	}

	preflightPath, err := filepath.Abs(filepath.Join("..", "..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	capPath := filepath.Join(laneDir, "ending-capability")
	if got, err := os.ReadFile(capPath); err != nil {
		t.Fatalf("read ending-capability: %v", err)
	} else if string(got) != "footer\n" {
		t.Fatalf("ending-capability = %q, want %q", string(got), "footer\n")
	}
	script := fmt.Sprintf(". %q && PROG=run-pi && preflight_brief %q", preflightPath, briefPath)
	cmd := exec.Command("sh", "-c", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preflight_brief failed on outside-work triage brief: %v\n%s", err, string(out))
	}
}

func TestRecordMissingTriageBackendOnceDeduplicates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dbPath, now := setupOutsideWorkStore(t, "item-source")

	insertPending := func(linkID, runID, hash string, createdAt string) {
		t.Helper()
		s, err := store.Open(ctx, dbPath, false)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(
				`INSERT INTO item_followups (
					followup_link_id, source_item_id, source_run_id, mode, entry_hash,
					title, words, disposition, created_at, updated_at
				) VALUES (?, 'item-source', ?, ?, ?, 'Title', 'Words', ?, ?, ?)`,
				linkID, runID, item.OutsideWorkModeContinue, hash,
				item.OutsideWorkDispositionPendingTriage, createdAt, createdAt,
			)
			return err
		}); err != nil {
			t.Fatalf("insert pending followup %s: %v", linkID, err)
		}
	}

	countEvents := func() int {
		t.Helper()
		s, err := store.OpenRead(ctx, dbPath)
		if err != nil {
			t.Fatalf("store.OpenRead: %v", err)
		}
		defer s.Close()
		var n int
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(
				`SELECT count(*) FROM events WHERE kind = ? AND object_id = ?`,
				item.OutsideWorkTriageFailedKind, "item-source",
			).Scan(&n)
		}); err != nil {
			t.Fatalf("count events: %v", err)
		}
		return n
	}

	// First batch with RFC3339Nano created_at emits once and deduplicates subsequent calls.
	firstTS := now.Add(123456 * time.Nanosecond).UTC().Format(time.RFC3339Nano)
	insertPending("fup-1", "run-1", "h1", firstTS)

	if err := RecordMissingTriageBackendOnce(ctx, dbPath, "item-source", "no triage backend", now.Add(time.Second)); err != nil {
		t.Fatalf("RecordMissingTriageBackendOnce(1st): %v", err)
	}
	if got := countEvents(); got != 1 {
		t.Fatalf("event count after 1st call = %d, want 1", got)
	}

	if err := RecordMissingTriageBackendOnce(ctx, dbPath, "item-source", "no triage backend", now.Add(2*time.Second)); err != nil {
		t.Fatalf("RecordMissingTriageBackendOnce(2nd): %v", err)
	}
	if err := RecordMissingTriageBackendOnce(ctx, dbPath, "item-source", "no triage backend", now.Add(3*time.Second)); err != nil {
		t.Fatalf("RecordMissingTriageBackendOnce(3rd): %v", err)
	}
	if got := countEvents(); got != 1 {
		t.Fatalf("event count after duplicate calls = %d, want 1", got)
	}

	// A newer pending-triage batch emits once more, then deduplicates again.
	secondTS := now.Add(5 * time.Second).UTC().Format(time.RFC3339Nano)
	insertPending("fup-2", "run-2", "h2", secondTS)

	if err := RecordMissingTriageBackendOnce(ctx, dbPath, "item-source", "no triage backend", now.Add(6*time.Second)); err != nil {
		t.Fatalf("RecordMissingTriageBackendOnce(new batch): %v", err)
	}
	if got := countEvents(); got != 2 {
		t.Fatalf("event count after new batch = %d, want 2", got)
	}
	if err := RecordMissingTriageBackendOnce(ctx, dbPath, "item-source", "no triage backend", now.Add(7*time.Second)); err != nil {
		t.Fatalf("RecordMissingTriageBackendOnce(new batch dup): %v", err)
	}
	if got := countEvents(); got != 2 {
		t.Fatalf("event count after new batch duplicate = %d, want 2", got)
	}
}

func TestRecoverStaleOutsideWorkTriageClaimsRecordsReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	cases := []struct {
		name       string
		sourceID   string
		triageRun  string
		wantReason string // empty means the claim must be left alone
	}{
		{
			name:       "missing run",
			sourceID:   "item-missing",
			triageRun:  "run-missing",
			wantReason: "outside-work triage run run-missing is missing from runs table",
		},
		{
			name:       "terminal run",
			sourceID:   "item-terminal",
			triageRun:  "run-terminal",
			wantReason: "outside-work triage run run-terminal is terminal (exited)",
		},
		{
			name:       "running run without live lease",
			sourceID:   "item-leaseless",
			triageRun:  "run-leaseless",
			wantReason: "outside-work triage run run-leaseless has no live lane lease",
		},
		{
			name:      "running run with live lease is kept",
			sourceID:  "item-leased",
			triageRun: "run-leased",
		},
	}
	var sources []string
	for _, c := range cases {
		sources = append(sources, c.sourceID)
	}
	dbPath, now := setupOutsideWorkStore(t, sources...)

	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		created := now.UTC().Format(time.RFC3339Nano)
		for i, c := range cases {
			if _, err := tx.Exec(
				`INSERT INTO item_followups (
					followup_link_id, source_item_id, source_run_id, mode, entry_hash,
					title, words, disposition, triage_run_id, created_at, updated_at
				) VALUES (?, ?, 'run-src', ?, ?, 'Title', 'Words', ?, ?, ?, ?)`,
				"fup-"+c.sourceID, c.sourceID, item.OutsideWorkModeContinue, fmt.Sprintf("h%d", i),
				item.OutsideWorkDispositionPendingTriage, c.triageRun, created, created,
			); err != nil {
				return err
			}
		}
		// Lanes and runs for the non-missing cases.
		for _, stmt := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO lanes (lane_id, state) VALUES ('lane-terminal', 'idle')`, nil},
			{`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
			  VALUES ('run-terminal', 'item-terminal', 'lane-terminal', 'fixture', 'triage', 'exited', 1, 2)`, nil},
			{`INSERT INTO lanes (lane_id, state) VALUES ('lane-leaseless', 'idle')`, nil},
			{`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
			  VALUES ('run-leaseless', 'item-leaseless', 'lane-leaseless', 'fixture', 'triage', 'running', 1, 0)`, nil},
			{`INSERT INTO lanes (lane_id, state, run_id) VALUES ('lane-leased', 'leased', 'run-leased')`, nil},
			{`INSERT INTO runs (run_id, item_id, lane_id, backend, seat, state, started_at, finished_at)
			  VALUES ('run-leased', 'item-leased', 'lane-leased', 'fixture', 'triage', 'running', 1, 0)`, nil},
		} {
			if _, err := tx.Exec(stmt.query, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed stale claims: %v", err)
	}
	_ = s.Close()

	if err := RecoverStaleOutsideWorkTriageClaims(ctx, dbPath, nil, now.Add(time.Second)); err != nil {
		t.Fatalf("RecoverStaleOutsideWorkTriageClaims: %v", err)
	}

	sr, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	defer sr.Close()
	if err := sr.ReadTx(ctx, func(r *store.Reader) error {
		for _, c := range cases {
			var claim string
			if err := r.QueryRow(`SELECT triage_run_id FROM item_followups WHERE source_item_id = ?`, c.sourceID).Scan(&claim); err != nil {
				return err
			}
			var payloads []string
			rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, item.OutsideWorkTriageFailedKind, c.sourceID)
			if err != nil {
				return err
			}
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					rows.Close()
					return err
				}
				payloads = append(payloads, p)
			}
			rows.Close()

			if c.wantReason == "" {
				if claim == "" || len(payloads) != 0 {
					t.Errorf("%s: live claim was modified: triage_run_id=%q events=%d", c.name, claim, len(payloads))
				}
				continue
			}
			if claim != "" {
				t.Errorf("%s: triage_run_id = %q, want cleared", c.name, claim)
			}
			if len(payloads) != 1 {
				t.Errorf("%s: failed events = %d, want 1", c.name, len(payloads))
				continue
			}
			var got struct {
				Reason       string `json:"reason"`
				TriageRunID  string `json:"triage_run_id"`
				SourceItemID string `json:"source_item_id"`
			}
			if err := json.Unmarshal([]byte(payloads[0]), &got); err != nil {
				return err
			}
			if got.Reason != c.wantReason {
				t.Errorf("%s: reason = %q, want %q", c.name, got.Reason, c.wantReason)
			}
			if got.SourceItemID != c.sourceID {
				t.Errorf("%s: source_item_id = %q, want %q", c.name, got.SourceItemID, c.sourceID)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read back: %v", err)
	}
}

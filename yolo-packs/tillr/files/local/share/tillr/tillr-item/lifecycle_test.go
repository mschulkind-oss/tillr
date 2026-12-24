package main_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func lifecycle(t *testing.T, db, verb, reason string) (int, []byte) {
	t.Helper()
	return run(t, verb, "--store", db, "--item", "item_042", "--reason", reason, "--by", "owner", "--now", "2026-11-16T12:00:00Z")
}

func lifecyclePayload(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var env struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	return env.Payload
}

func TestCloseAndReopenRestoreEveryStartingState(t *testing.T) {
	for _, initial := range []string{"not-started", "in-queue", "blocked"} {
		t.Run(initial, func(t *testing.T) {
			db := filepath.Join(scratch(t, "lifecycle"), "state.db")
			seeded := base("item_042", "an item")
			if initial == "in-queue" {
				seeded.State = initial
			}
			if code, out := apply(t, db, envelope(t, "item.record", "rec-1", seeded)); code != 0 {
				t.Fatalf("apply: %d %s", code, out)
			}
			if initial == "blocked" {
				if code, out := state(t, db, "item_042", initial, "2026-11-16T11:00:00Z"); code != 0 {
					t.Fatalf("block: %d %s", code, out)
				}
			}
			code, out := lifecycle(t, db, "close", "not wanted")
			if code != 0 {
				t.Fatalf("close: %d %s", code, out)
			}
			p := lifecyclePayload(t, out)
			for field, want := range map[string]string{"state": "closed", "close_reason": "not wanted", "closed_at": "2026-11-16T12:00:00Z", "closed_by": "owner", "closed_from": initial} {
				if p[field] != want {
					t.Fatalf("%s = %v, want %s", field, p[field], want)
				}
			}
			for _, target := range []string{"closed", "in-queue"} {
				code, out := state(t, db, "item_042", target, "2026-11-16T12:01:00Z")
				if code != 1 || !strings.Contains(string(out), "tillr item reopen") {
					t.Fatalf("state escape: %d %s", code, out)
				}
			}
			edited := seeded
			edited.State = "in-queue"
			if code, out := apply(t, db, envelope(t, "item.record", "rec-2", edited)); code != 1 || decode(t, out).Payload.Rule != "closed-use-reopen" {
				t.Fatalf("apply escape: %d %s", code, out)
			}
			if code, out := lifecycle(t, db, "reopen", " "); code != 1 || decode(t, out).Payload.Rule != "reopen-reason-missing" {
				t.Fatalf("missing reopen reason: %d %s", code, out)
			}
			code, out = lifecycle(t, db, "reopen", "wanted again")
			if code != 0 {
				t.Fatalf("reopen: %d %s", code, out)
			}
			p = lifecyclePayload(t, out)
			if p["state"] != initial {
				t.Fatalf("restored %v, want %s", p["state"], initial)
			}
			if initial == "blocked" {
				wait, ok := p["waiting_on"].(map[string]any)
				if !ok || wait["waiter"] != "owner" || wait["reason"] != "needs a decision" || p["underlying_state"] != "not-started" {
					t.Fatalf("blocked metadata lost: %v", p)
				}
			}
			code, out = run(t, "show", "--store", db, "--item", "item_042")
			if code != 0 || lifecyclePayload(t, out)["state"] != initial {
				t.Fatalf("show: %d %s", code, out)
			}
		})
	}
}

func TestLegacyCloseMetadataReadableBeforeMigration(t *testing.T) {
	db := filepath.Join(scratch(t, "legacy-close"), "state.db")
	if code, out := apply(t, db, envelope(t, "item.record", "rec-1", base("item_042", "old item"))); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{"close_reason", "closed_at", "closed_by", "closed_from"} {
		if _, err := raw.Exec(`ALTER TABLE items DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()
	if code, out := run(t, "show", "--store", db, "--item", "item_042"); code != 0 {
		t.Fatalf("legacy show: %d %s", code, out)
	}
	if code, out := lifecycle(t, db, "close", "not wanted"); code != 0 {
		t.Fatalf("migrating close: %d %s", code, out)
	}
	if code, out := run(t, "show", "--store", db, "--item", "item_042"); code != 0 || lifecyclePayload(t, out)["closed_from"] != "not-started" {
		t.Fatalf("metadata after migration: %d %s", code, out)
	}
}

func TestCloseRefusals(t *testing.T) {
	db := filepath.Join(scratch(t, "close-refusals"), "state.db")
	if code, out := apply(t, db, envelope(t, "item.record", "rec-1", base("item_042", "an item"))); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	if code, out := state(t, db, "item_042", "closed", "2026-11-16T12:00:00Z"); code != 1 || !strings.Contains(string(out), "tillr item close") {
		t.Fatalf("raw close: %d %s", code, out)
	}
	for _, reason := range []string{"", " \n "} {
		if code, out := lifecycle(t, db, "close", reason); code != 1 || decode(t, out).Payload.Rule != "close-reason-missing" {
			t.Fatalf("missing reason: %d %s", code, out)
		}
	}
	if code, out := lifecycle(t, db, "reopen", "wanted"); code != 1 || decode(t, out).Payload.Rule != "item-not-closed" {
		t.Fatalf("not closed: %d %s", code, out)
	}
}

func TestCloseAfterDesignLanding(t *testing.T) {
	db := filepath.Join(scratch(t, "close-after-design"), "state.db")
	seeded := base("item_042", "an item")
	seeded.State = "in-queue"
	if code, out := apply(t, db, envelope(t, "item.record", "rec-1", seeded)); code != 0 {
		t.Fatalf("apply: %d %s", code, out)
	}
	ctx := context.Background()
	s, err := store.Open(ctx, db, false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return land.SeedLandings(tx, land.SeedLanding{
			LandingID:  "landing-design",
			ItemID:     "item_042",
			RunID:      "run-design",
			Result:     land.ResultLanded,
			TrunkAfter: "design-commit",
		})
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if code, out := lifecycle(t, db, "close", "not wanted"); code != 0 || lifecyclePayload(t, out)["closed_from"] != "in-queue" {
		t.Fatalf("close after design landing: %d %s", code, out)
	}
	if got := stateRow(t, db, "item_042"); got != "closed" {
		t.Fatalf("expected closed, got %s", got)
	}
}

func TestCloseRefusesWithOpenDependents(t *testing.T) {
	db := filepath.Join(scratch(t, "close-open-dependents"), "state.db")
	for _, id := range []string{"blocker", "dep-open-1", "dep-open-2", "dep-done"} {
		it := base(id, "item "+id)
		it.State = "in-queue"
		if id == "dep-open-1" || id == "dep-open-2" || id == "dep-done" {
			it.BlockedBy = []string{"blocker"}
		}
		if code, out := apply(t, db, envelope(t, "item.record", "rec-"+id, it)); code != 0 {
			t.Fatalf("apply %s: %d %s", id, code, out)
		}
	}
	if code, out := run(t, "state", "--store", db, "--item", "dep-done", "--state", "resolved-elsewhere", "--resolves-via", "doc:docs/decision.md", "--now", "2026-11-16T11:00:00Z"); code != 0 {
		t.Fatalf("resolve dep-done: %d %s", code, out)
	}

	// Refused while dep-open-1 and dep-open-2 are non-terminal.
	code, out := run(t, "close", "--store", db, "--item", "blocker", "--reason", "not wanted", "--by", "owner", "--now", "2026-11-16T12:00:00Z")
	if code != 1 {
		t.Fatalf("close with open dependents: exit %d, want 1: %s", code, out)
	}
	rej := decode(t, out)
	if rej.Payload.Rule != "close-has-open-dependents" {
		t.Fatalf("rule = %q, want close-has-open-dependents: %s", rej.Payload.Rule, out)
	}
	for _, want := range []string{"dep-open-1", "dep-open-2", "confront them", "--state resolved-elsewhere --resolves-via"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("refusal missing %q: %s", want, out)
		}
	}
	if strings.Contains(string(out), "dep-done") {
		t.Fatalf("refusal should not name terminal dependent dep-done: %s", out)
	}

	// Unlink dep-open-1; dep-open-2 still blocks close.
	if code, out := run(t, "dep", "--store", db, "--item", "dep-open-1", "--remove", "blocker", "--now", "2026-11-16T12:01:00Z"); code != 0 {
		t.Fatalf("unlink dep-open-1: %d %s", code, out)
	}
	code, out = run(t, "close", "--store", db, "--item", "blocker", "--reason", "not wanted", "--by", "owner", "--now", "2026-11-16T12:02:00Z")
	if code != 1 || decode(t, out).Payload.Rule != "close-has-open-dependents" || !strings.Contains(string(out), "dep-open-2") {
		t.Fatalf("close with dep-open-2: %d %s", code, out)
	}

	// Close dep-open-2; now blocker can close.
	if code, out := run(t, "close", "--store", db, "--item", "dep-open-2", "--reason", "not needed", "--by", "owner", "--now", "2026-11-16T12:03:00Z"); code != 0 {
		t.Fatalf("close dep-open-2: %d %s", code, out)
	}
	if code, out := run(t, "close", "--store", db, "--item", "blocker", "--reason", "not wanted", "--by", "owner", "--now", "2026-11-16T12:04:00Z"); code != 0 {
		t.Fatalf("close blocker after dependents resolved: %d %s", code, out)
	}
}

func TestCloseResolvedElsewhereReleasesOpenDependent(t *testing.T) {
	db := filepath.Join(scratch(t, "close-resolved-elsewhere"), "state.db")
	for _, id := range []string{"blocker", "dependent"} {
		it := base(id, "item "+id)
		it.State = "in-queue"
		if id == "dependent" {
			it.BlockedBy = []string{"blocker"}
		}
		if code, out := apply(t, db, envelope(t, "item.record", "rec-"+id, it)); code != 0 {
			t.Fatalf("apply %s: %d %s", id, code, out)
		}
	}
	if code, out := run(t, "state", "--store", db, "--item", "dependent", "--state", "blocked", "--waiter", "item:blocker", "--reason", "needs the upstream delivery", "--now", "2026-11-16T11:00:00Z"); code != 0 {
		t.Fatalf("block dependent: %d %s", code, out)
	}
	if code, out := run(t, "close", "--store", db, "--item", "blocker", "--reason", "resolved-elsewhere", "--by", "owner", "--now", "2026-11-16T12:00:00Z"); code != 0 {
		t.Fatalf("close resolved blocker: %d %s", code, out)
	}
	if got := stateRow(t, db, "blocker"); got != "closed" {
		t.Fatalf("blocker state = %q, want closed", got)
	}
	if got := stateRow(t, db, "dependent"); got != "in-queue" {
		t.Fatalf("dependent state = %q, want in-queue", got)
	}
	if code, out := run(t, "show", "--store", db, "--item", "dependent"); code != 0 {
		t.Fatalf("show dependent: %d %s", code, out)
	} else if p := lifecyclePayload(t, out); p["waiting_on"] != nil || p["underlying_state"] != nil {
		t.Fatalf("dependent retained blocked metadata: %+v", p)
	}
}

func TestCloseDefectUnblocksDownstreamWaiter(t *testing.T) {
	db := filepath.Join(scratch(t, "close-defect-unblocks"), "state.db")
	defectID := "defect-tool-123"
	downstreamID := "item-downstream"
	otherBlockerID := "item-other-blocker"
	stillBlockedID := "item-still-blocked"
	ownerBlockedID := "item-owner-blocked"

	for _, id := range []string{defectID, downstreamID, otherBlockerID, stillBlockedID, ownerBlockedID} {
		it := base(id, "item "+id)
		it.State = "in-queue"
		if id == stillBlockedID {
			it.BlockedBy = []string{otherBlockerID}
		}
		if code, out := apply(t, db, envelope(t, "item.record", "rec-"+id, it)); code != 0 {
			t.Fatalf("apply %s: %d %s", id, code, out)
		}
	}

	// Block downstream items on the generated defect-* item and an unrelated item on owner.
	if code, out := run(t, "state", "--store", db, "--item", downstreamID, "--state", "blocked", "--waiter", "item:"+defectID, "--reason", "tooling-defect: broken tool", "--now", "2026-11-16T11:00:00Z"); code != 0 {
		t.Fatalf("block %s: %d %s", downstreamID, code, out)
	}
	if code, out := run(t, "state", "--store", db, "--item", stillBlockedID, "--state", "blocked", "--waiter", "item:"+defectID, "--reason", "tooling-defect: broken tool", "--now", "2026-11-16T11:01:00Z"); code != 0 {
		t.Fatalf("block %s: %d %s", stillBlockedID, code, out)
	}
	if code, out := run(t, "state", "--store", db, "--item", ownerBlockedID, "--state", "blocked", "--waiter", "owner", "--reason", "needs ruling", "--now", "2026-11-16T11:02:00Z"); code != 0 {
		t.Fatalf("block %s: %d %s", ownerBlockedID, code, out)
	}

	// Seed a finished run on downstreamID to verify wait-release acquits it rather than hitting blocked-use-retry.
	raw := seedBlockedRunTables(t, db)
	if _, err := raw.Exec(
		`INSERT INTO runs (run_id, item_id, lane_id, backend, state, exit_code, started_at, finished_at)
		 VALUES ('run-downstream-1', ?, 'lane-1', 'pi', 'exited', 1, 1000, 2000)`,
		downstreamID,
	); err != nil {
		t.Fatal(err)
	}

	// Closing defect-* unblocks downstreamID back to in-queue, leaves stillBlockedID blocked
	// (otherBlockerID is still open), and leaves ownerBlockedID untouched.
	if code, out := run(t, "close", "--store", db, "--item", defectID, "--reason", "already fixed manually", "--by", "owner", "--now", "2026-11-16T12:00:00Z"); code != 0 {
		t.Fatalf("close %s: %d %s", defectID, code, out)
	}
	if got := stateRow(t, db, defectID); got != "closed" {
		t.Fatalf("%s state = %q, want closed", defectID, got)
	}
	if got := stateRow(t, db, downstreamID); got != "in-queue" {
		t.Fatalf("%s state = %q, want in-queue", downstreamID, got)
	}
	if code, out := run(t, "show", "--store", db, "--item", downstreamID); code != 0 {
		t.Fatalf("show %s: %d %s", downstreamID, code, out)
	} else {
		p := lifecyclePayload(t, out)
		if p["waiting_on"] != nil || p["underlying_state"] != nil {
			t.Fatalf("%s still has blocked metadata after blocker close: waiting_on=%v underlying_state=%v", downstreamID, p["waiting_on"], p["underlying_state"])
		}
	}
	var releasePayload string
	if err := raw.QueryRow(`SELECT payload FROM events WHERE kind = 'item.wait-released' AND object_id = ? ORDER BY seq DESC LIMIT 1`, downstreamID).Scan(&releasePayload); err != nil {
		t.Fatalf("reading item.wait-released for %s: %v", downstreamID, err)
	}
	if !strings.Contains(releasePayload, defectID) || !strings.Contains(releasePayload, "run-downstream-1") {
		t.Fatalf("item.wait-released payload = %s, want blocker %q and run_id run-downstream-1", releasePayload, defectID)
	}
	if got := stateRow(t, db, stillBlockedID); got != "blocked" {
		t.Fatalf("%s state = %q, want blocked (still has open blocker %s)", stillBlockedID, got, otherBlockerID)
	}
	if got := stateRow(t, db, ownerBlockedID); got != "blocked" {
		t.Fatalf("%s state = %q, want blocked (unrelated owner wait)", ownerBlockedID, got)
	}
}

// A proven resolved-elsewhere blocker resolves without `dep --remove` while an open dependent
// still carries its blocked_by edge.
func TestResolvedElsewhereBlockerResolvesWithOpenDependent(t *testing.T) {
	db := filepath.Join(scratch(t, "resolve-open-dependent"), "state.db")
	for _, id := range []string{"blocker", "dep-open"} {
		it := base(id, "item "+id)
		it.State = "in-queue"
		if id == "dep-open" {
			it.BlockedBy = []string{"blocker"}
		}
		if code, out := apply(t, db, envelope(t, "item.record", "rec-"+id, it)); code != 0 {
			t.Fatalf("apply %s: %d %s", id, code, out)
		}
	}
	if code, out := run(t, "state", "--store", db, "--item", "blocker", "--state", "resolved-elsewhere", "--resolves-via", "commit:1234567890abcdef1234567890abcdef12345678", "--by", "tillr-drain/origin-reconcile", "--now", "2026-11-16T11:00:00Z"); code != 0 {
		t.Fatalf("resolve blocker with open dependent: %d %s", code, out)
	}
	if got := stateRow(t, db, "blocker"); got != "resolved-elsewhere" {
		t.Fatalf("blocker state = %q, want resolved-elsewhere", got)
	}
	if got := stateRow(t, db, "dep-open"); got != "in-queue" {
		t.Fatalf("dependent state = %q, want in-queue", got)
	}
}

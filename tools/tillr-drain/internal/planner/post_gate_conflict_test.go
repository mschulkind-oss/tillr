package planner

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-land/land"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPostGateConflictSuperseded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "tillr.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	const itemID = "item-request-534cee3641"
	const conflictID = "post-gate-run-item-request-534cee3641-a3-n2-07592d235dd8"
	const a3Run = "run-item-request-534cee3641-a3-n2"
	const a4Run = "run-item-request-534cee3641-a4"

	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)

	// Seed item, an earlier a1 landing (before a3), and a3's post-gate-* conflict.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, updated_at) VALUES(?, 'Request item', 'in-queue', 'build', ?)`, itemID, now.UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			 VALUES('land-a1', ?, 'run-item-request-534cee3641-a1', 'v-a1', 'landed', 'b0', 'h1', 'b0', 't1', 1)`,
			itemID,
		); err != nil {
			return err
		}
		return item.RecordConflict(tx, item.Conflict{
			ConflictID:      conflictID,
			ItemID:          itemID,
			RunID:           a3Run,
			Text:            "Post-gate review objections the designer repairs before the worker is returned",
			BlockedCriteria: []string{},
			WaitingOn:       "design",
			Status:          "raised",
		}, now)
	}); err != nil {
		t.Fatalf("seed a3 conflict: %v", err)
	}

	// Before a4 lands, a3's post-gate-* conflict is NOT superseded (a1 landed earlier).
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cs, err := item.ReadConflictsForItems(r, []string{itemID})
		if err != nil {
			return err
		}
		sup, err := PostGateConflictSuperseded(r, cs[itemID])
		if err != nil {
			return err
		}
		if sup {
			t.Fatalf("expected a3 post-gate-* conflict NOT to be superseded by earlier a1 landing")
		}
		filtered, supMap, err := filterSupersededPostGateConflicts(r, cs)
		if err != nil {
			return err
		}
		if _, ok := filtered[itemID]; !ok || len(supMap) != 0 {
			t.Fatalf("expected active a3 conflict preserved, got filtered=%+v supMap=%+v", filtered, supMap)
		}
		return nil
	}); err != nil {
		t.Fatalf("read before a4: %v", err)
	}

	// Now a4 lands at a later event_seq.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`INSERT INTO landings(landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq)
			 VALUES('land-a4', ?, ?, 'v-a4', 'landed', 't1', 'h4', 't1', 't4', 999)`,
			itemID, a4Run,
		)
		return err
	}); err != nil {
		t.Fatalf("insert a4 landing: %v", err)
	}

	// Now a3's post-gate-* conflict MUST be detected as superseded and filtered out.
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cs, err := item.ReadConflictsForItems(r, []string{itemID})
		if err != nil {
			return err
		}
		sup, err := PostGateConflictSuperseded(r, cs[itemID])
		if err != nil {
			return err
		}
		if !sup {
			t.Fatalf("expected a3 post-gate-* conflict to be superseded after a4 landing")
		}
		// Ensure filterSupersededPostGateConflicts does not mutate the caller's map
		// and preserves non-post-gate conflicts.
		input := map[string]item.Conflict{
			itemID: cs[itemID],
			"item-other": {
				ConflictID: "conflict-run-item-other-a1",
				ItemID:     "item-other",
				RunID:      "run-item-other-a1",
				WaitingOn:  "design",
				Status:     "raised",
			},
		}
		filtered, supMap, err := filterSupersededPostGateConflicts(r, input)
		if err != nil {
			return err
		}
		if _, ok := filtered[itemID]; ok {
			t.Fatalf("expected %s removed from filtered conflicts, got %+v", itemID, filtered)
		}
		if !supMap[itemID] {
			t.Fatalf("expected %s recorded in superseded map, got %+v", itemID, supMap)
		}
		if _, ok := filtered["item-other"]; !ok {
			t.Fatalf("expected non-post-gate conflict preserved, got %+v", filtered)
		}
		if _, ok := input[itemID]; !ok {
			t.Fatalf("filterSupersededPostGateConflicts mutated caller map")
		}
		return nil
	}); err != nil {
		t.Fatalf("read after a4: %v", err)
	}
}

// These are store compatibility histories, not claims that the current drain
// can publish a late objection. An opaque landing run leaves only event order;
// an old attempt first recorded after landing leaves only attempt order.
func TestPostGateConflictSupersededEvidence(t *testing.T) {
	t.Parallel()
	const (
		itemID = "item-request-534cee3641"
		a3     = "run-" + itemID + "-a3-n2"
		a4     = "run-" + itemID + "-a4"
		a5     = "run-" + itemID + "-a5-n2"
	)
	for _, tc := range []struct {
		name, before, landingItem, landingRun, after string
		want                                         bool
	}{
		{"sequence only", a3, itemID, "manual-run", "", true},
		{"attempt only", "", itemID, a4, a3, true},
		{"same conflict raised again", a3, itemID, "manual-run", a3, true},
		{"different item landed", a3, "item-other", "run-item-other-a4", "", false},
		{"new conflict after landing", a3, itemID, a4, a5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "tillr.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, seat, updated_at) VALUES
					(?, 'Request', 'in-queue', 'build', ?), ('item-other', 'Other', 'in-queue', 'build', ?)`, itemID, now.UnixMilli(), now.UnixMilli()); err != nil {
					return err
				}
				objection := func(run string) item.Conflict {
					return item.Conflict{
						ConflictID: "post-gate-" + run + "-07592d235dd8", ItemID: itemID, RunID: run,
						Text: "Post-gate review objection", WaitingOn: "design", Status: "raised",
					}
				}
				if tc.before != "" {
					c := objection(tc.before)
					if err := item.RecordConflict(tx, c, now); err != nil {
						return err
					}
					if tc.after != "" {
						// Release the first wait so RecordConflict won't deduplicate a repeated raise.
						c.Status, c.WaitingOn = "closed", "build"
						if err := item.RecordConflict(tx, c, now); err != nil {
							return err
						}
					}
				}
				verdict := land.Verdict{VerdictID: "v", BaseSHA: "base", TreeSHA: "tree", Result: land.VerdictPass}
				if _, err := land.RecordReplayLanding(ctx, tx, tc.landingItem, tc.landingRun, "base", "tip", "head", "tip", "base", "tree", verdict, now); err != nil {
					return err
				}
				if tc.after != "" {
					return item.RecordConflict(tx, objection(tc.after), now)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				cs, err := item.ReadConflictsForItems(r, []string{itemID})
				if err != nil {
					return err
				}
				c := cs[itemID]
				wantRun := tc.after
				if wantRun == "" {
					wantRun = tc.before
				}
				if !IsOpenPostGateConflict(c) || c.RunID != wantRun {
					t.Fatalf("expected open post-gate conflict for %s, got %+v", wantRun, c)
				}
				got, err := PostGateConflictSuperseded(r, c)
				if err != nil {
					return err
				}
				if got != tc.want {
					t.Errorf("PostGateConflictSuperseded(%s) = %t, want %t", c.ConflictID, got, tc.want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

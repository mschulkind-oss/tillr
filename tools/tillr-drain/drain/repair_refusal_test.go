package drain

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestRepairRefusalRecordsRepairedChecksWithoutAlteringCauses(t *testing.T) {
	ctx := context.Background()
	fixerID := TrunkFixerID("abcdef123456")
	f, l := passFixture(t, fixerID, "item-ordinary")

	s, err := store.Open(ctx, f.storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO item_criteria(item_id, criterion_id, text, state) VALUES(?, 'trunk-green', 'the full gate is green at abcdef123456 (red: chk-alpha, chk-beta)', 'not-done')`, fixerID)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	if err := l.recordRefusal(ctx, Candidate{
		ItemID: fixerID,
		RunID:  "run-fixer-refused",
		LaneID: "lane-1",
	}, RefusalNoOp); err != nil {
		t.Fatal(err)
	}
	fixerRefusal := refusalOf(t, f, "run-fixer-refused")
	wantRepaired := []RepairedCheck{{CheckID: "chk-alpha"}, {CheckID: "chk-beta"}}
	if !slices.Equal(fixerRefusal.RepairedChecks, wantRepaired) {
		t.Fatalf("fixer RepairedChecks = %+v, want %+v", fixerRefusal.RepairedChecks, wantRepaired)
	}
	wantCauses := []RefusalCause{{Cause: RefusalNoOp}}
	if !slices.Equal(fixerRefusal.RefusalCauses, wantCauses) {
		t.Fatalf("fixer RefusalCauses = %+v, want %+v (cross-item cause grouping must not change)", fixerRefusal.RefusalCauses, wantCauses)
	}

	if err := l.recordRefusal(ctx, Candidate{
		ItemID: "item-ordinary",
		RunID:  "run-ordinary-refused",
		LaneID: "lane-1",
	}, RefusalNoOp); err != nil {
		t.Fatal(err)
	}
	ordRefusal := refusalOf(t, f, "run-ordinary-refused")
	if len(ordRefusal.RepairedChecks) != 0 {
		t.Fatalf("ordinary RepairedChecks = %+v, want empty", ordRefusal.RepairedChecks)
	}

	if err := l.appendRevert(ctx, revertPayload{
		Landing: "deadbeef1234",
		Tip:     "111122223333",
		Checks:  []string{"chk-alpha", "chk-gamma"},
		Result:  "not-possible",
		Reason:  "revert conflicted",
	}, nil); err != nil {
		t.Fatal(err)
	}
	rd, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var raw string
	if err := rd.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, RevertKind).Scan(&raw)
	}); err != nil {
		t.Fatal(err)
	}
	var rev revertPayload
	if err := json.Unmarshal([]byte(raw), &rev); err != nil {
		t.Fatal(err)
	}
	wantRevChecks := []RepairedCheck{{CheckID: "chk-alpha"}, {CheckID: "chk-gamma"}}
	if !slices.Equal(rev.RepairedChecks, wantRevChecks) {
		t.Fatalf("revert RepairedChecks = %+v, want %+v", rev.RepairedChecks, wantRevChecks)
	}
}

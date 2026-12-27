package item_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// rankOf reads one item's stored rank.
func rankOf(t *testing.T, s *store.Store, id string) string {
	t.Helper()
	var rank string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT rank FROM items WHERE item_id=?`, id).Scan(&rank)
	}); err != nil {
		t.Fatal(err)
	}
	return rank
}

// A FileSplit with no lexical rank left before its roadmap parent inherits the
// parent's rank, anchors ordering to it, and leaves the roadmap ranks untouched.
func TestFileSplitBeforeTiedRoadmapParentKeepsRoadmapRankBand(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	var parentID string
	const roadmapRank = "r-"
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-before','before','in-queue',?,'docs/roadmap.md',0)`, roadmapRank); err != nil {
			return err
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words: []byte("Split this roadmap item."), Title: "Split roadmap item",
			Destination: item.Destination{To: "last"}, At: syncAt, By: "owner", Via: "sync",
		})
		if err != nil {
			return err
		}
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &body); err != nil {
			return err
		}
		parentID = body.ItemID
		_, err = tx.Exec(`UPDATE items SET rank=?,roadmap_file='docs/roadmap.md' WHERE item_id=?`, roadmapRank, parentID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	stmt := item.SplitStatement{
		Parts: []item.SplitPart{
			{Label: "alpha", Title: "Handle alpha", Share: "Handle the alpha case.", Leaves: map[string]string{"beta": "Handle the beta case."}, Required: boolPtr(true)},
			{Label: "beta", Title: "Handle beta", Share: "Handle the beta case.", Leaves: map[string]string{"alpha": "Handle the alpha case."}, Required: boolPtr(true)},
		},
		Coverage: map[string][]item.SplitCoverage{},
	}
	var partIDs map[string]string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		partIDs, err = item.FileSplit(ctx, tx, parentID, stmt, syncAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("FileSplit before tied roadmap parent: %v", err)
	}
	for label, id := range partIDs {
		if got := rankOf(t, s, id); got != roadmapRank {
			t.Fatalf("part %s rank=%q, want inherited roadmap rank %q", label, got, roadmapRank)
		}
		if got := column(t, s, `SELECT rank_before FROM items WHERE item_id=?`, id); got != parentID {
			t.Fatalf("part %s rank_before=%q, want parent %q", label, got, parentID)
		}
	}
	if got := rankOf(t, s, parentID); got != roadmapRank {
		t.Fatalf("parent rank changed from %q to %q", roadmapRank, got)
	}
	assertRanksUnchanged(t, s, map[string]string{"item-roadmap-before": roadmapRank})
}

// The split-part path: a part filed before a ranked parent lands in the gap
// between an immutable roadmap row whose key is at the 64-byte cap and the parent.
func TestSplitPartsSettleInBoundedGapBehindFullLengthRoadmapRank(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	var parentID string
	roadmapLo := "r-0005" + strings.Repeat("z", 58)
	const parentRank = "r-00060"
	roadmapRanks := map[string]string{"item-roadmap-lo": roadmapLo}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-lo','lo','in-queue',?,'docs/roadmap.md',0)`, roadmapLo); err != nil {
			return err
		}
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words: []byte("Split me."), Title: "Split me", Destination: item.Destination{To: "last"},
			At: syncAt, By: "owner", Via: "cli",
		})
		if err != nil {
			return err
		}
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &body); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE items SET rank=? WHERE item_id=?`, parentRank, body.ItemID)
		parentID = body.ItemID
		return err
	}); err != nil {
		t.Fatal(err)
	}

	stmt := item.SplitStatement{
		Parts: []item.SplitPart{
			{Label: "alpha", Title: "Handle alpha", Share: "Handle the alpha case.", Leaves: map[string]string{"beta": "Handle the beta case."}, Required: boolPtr(true)},
			{Label: "beta", Title: "Handle beta", Share: "Handle the beta case.", Leaves: map[string]string{"alpha": "Handle the alpha case."}, Required: boolPtr(true)},
		},
		Coverage: map[string][]item.SplitCoverage{},
	}
	var partIDs map[string]string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		partIDs, err = item.FileSplit(ctx, tx, parentID, stmt, syncAt.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatalf("FileSplit before a ranked parent: %v", err)
	}

	alpha := rankOf(t, s, partIDs["alpha"])
	beta := rankOf(t, s, partIDs["beta"])
	for label, rank := range map[string]string{"alpha": alpha, "beta": beta} {
		if rank == "" || len(rank) > 64 || rank <= roadmapLo || rank >= parentRank {
			t.Fatalf("part %s rank %q is not between roadmap %q and parent %q", label, rank, roadmapLo, parentRank)
		}
	}
	if alpha >= beta {
		t.Fatalf("parts out of order: alpha %q, beta %q", alpha, beta)
	}
	if got := rankOf(t, s, parentID); got != parentRank {
		t.Fatalf("parent rank changed from %q to %q", parentRank, got)
	}
	assertRanksUnchanged(t, s, roadmapRanks)
}

// The open-tail path used by request filing during settlement: a non-roadmap tail
// at the 64-byte cap, filed with To:last.
func TestRequestFiledPastFullLengthTailKeepsRoadmapRank(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	tail := "r-00500" + strings.Repeat("m", 57)
	roadmapRanks := map[string]string{"item-roadmap-500": "r-00500"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-500','r','in-queue','r-00500','docs/roadmap.md',0)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-tail','tail','in-queue',?,0)`, tail)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var newID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words: []byte("Follow up."), Title: "Follow up", Destination: item.Destination{To: "last"},
			At: syncAt, By: "owner", Via: "cli",
		})
		if err != nil {
			return fmt.Errorf("FileRequest To:last after a full-length tail: %w", err)
		}
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &body); err != nil {
			return err
		}
		newID = body.ItemID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := rankOf(t, s, newID); got == "" || got <= tail || len(got) > 64 {
		t.Fatalf("new request rank %q does not follow tail %q", got, tail)
	}
	assertRanksUnchanged(t, s, roadmapRanks)
}

// An unranked tail must not block respacing of the ranked, non-roadmap prefix.
func TestUnrankedTailRespacesRankedPrefixWithoutRoadmapChange(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	full := strings.Repeat("z", 64)
	roadmapRanks := map[string]string{"item-roadmap-500": "r-00500"}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []string{
			`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-500','r','in-queue','r-00500','docs/roadmap.md',0)`,
			fmt.Sprintf(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-prefix','p','in-queue','%s',0)`, full),
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-unranked','u','in-queue','',0)`,
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-alert','a','in-queue','',0)`,
		} {
			if _, err := tx.Exec(row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Place(ctx, tx, "item-alert", item.Destination{To: "last"}, syncAt, "tillr-alert-route", "tillr-drain")
		return err
	}); err != nil {
		t.Fatalf("place last after an unranked tail: %v", err)
	}
	if got := rankOf(t, s, "item-unranked"); got != "" {
		t.Fatalf("unranked row was ranked %q", got)
	}
	if got := rankOf(t, s, "item-alert"); got == "" || got <= rankOf(t, s, "item-prefix") {
		t.Fatalf("alert rank %q does not follow the ranked prefix", got)
	}
	assertRanksUnchanged(t, s, roadmapRanks)
}

// A genuinely empty roadmap-bounded gap: an anchored split part falls back to the
// anchor's rank with rank_before set (D-SP22 item 3), leaving every roadmap rank and
// sibling rank untouched; an unanchored placement into the same gap still refuses.
func TestTiedRoadmapGapStillRefusesWithoutMutation(t *testing.T) {
	ctx := context.Background()
	seed := func(t *testing.T) *store.Store {
		s := syncStore(t)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, row := range []string{
				`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-a','a','in-queue','r-00500','docs/roadmap.md',0)`,
				`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-b','b','in-queue','r-00500','docs/roadmap.md',0)`,
				`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-zz','z','in-queue','',0)`,
			} {
				if _, err := tx.Exec(row); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}

	t.Run("anchored", func(t *testing.T) {
		s := seed(t)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Place(ctx, tx, "item-zz", item.Destination{Before: "item-roadmap-b"}, syncAt, "tillr-alert-route", "tillr-drain")
			return err
		}); err != nil {
			t.Fatalf("anchored Place into a tied roadmap gap: %v", err)
		}
		assertRanksUnchanged(t, s, map[string]string{"item-roadmap-a": "r-00500", "item-roadmap-b": "r-00500", "item-zz": "r-00500"})
		if got := column(t, s, `SELECT rank_before FROM items WHERE item_id='item-zz'`); got != "item-roadmap-b" {
			t.Fatalf("rank_before=%q, want item-roadmap-b", got)
		}
	})

	t.Run("unanchored", func(t *testing.T) {
		s := seed(t)
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.Place(ctx, tx, "item-zz", item.Destination{After: "item-roadmap-a"}, syncAt, "tillr-alert-route", "tillr-drain")
			return err
		})
		var ee *item.ExitError
		if !errors.As(err, &ee) || ee.Rule != "placement-gap-exhausted" {
			t.Fatalf("unanchored Place into a tied roadmap gap: err = %v, want rule placement-gap-exhausted", err)
		}
		assertRanksUnchanged(t, s, map[string]string{"item-roadmap-a": "r-00500", "item-roadmap-b": "r-00500", "item-zz": ""})
	})
}

// An anchored split part preceded by a below-band row enters the roadmap band at
// "r-" rather than between that row and the roadmap item (D-SP22 item 1). The
// below-band row keeps its rank, and the update event records rank_before.
func TestAnchoredPartClampsToRoadmapBandFloorAndRecordsRankBefore(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []string{
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-fixer','f','in-queue','0001',0)`,
			`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-a','a','in-queue','r-00010','docs/roadmap.md',0)`,
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-part','p','in-queue','',0)`,
		} {
			if _, err := tx.Exec(row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Place(ctx, tx, "item-part", item.Destination{Before: "item-roadmap-a"}, syncAt, "tillr-alert-route", "tillr-drain")
		return err
	}); err != nil {
		t.Fatalf("anchored Place: %v", err)
	}
	got := rankOf(t, s, "item-part")
	if !strings.HasPrefix(got, "r-") || got >= "r-00010" {
		t.Fatalf("part rank=%q, want a key in the r- band below r-00010", got)
	}
	assertRanksUnchanged(t, s, map[string]string{"item-fixer": "0001", "item-roadmap-a": "r-00010", "item-part": got})
	if rb := column(t, s, `SELECT json_extract(payload,'$.rank_before') FROM events WHERE kind=? AND object_id='item-part' ORDER BY seq DESC LIMIT 1`, item.UpdateKind); rb != "item-roadmap-a" {
		t.Fatalf("last item.update rank_before=%q, want item-roadmap-a", rb)
	}
}

// int64Column reads one integer value, such as an event sequence.
func int64Column(t *testing.T, s *store.Store, query string, args ...any) int64 {
	t.Helper()
	var v int64
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(query, args...).Scan(&v)
	}); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

// receiptEventSeq reads the event_seq a placement receipt reports for its item.
func receiptEventSeq(t *testing.T, env record.Envelope) int64 {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatalf("decoding receipt: %v", err)
	}
	seq, ok := payload["event_seq"].(float64)
	if !ok {
		t.Fatalf("receipt event_seq missing from %s", env.Payload)
	}
	return int64(seq)
}

// An anchor-only placement at an unchanged position appends exactly one item.update,
// and the item.place receipt reports the same event_seq as the item row. Setting and
// clearing the anchor both count; an identical repeat appends nothing.
func TestAnchorOnlyPlacementReceiptMatchesRowAndUpdate(t *testing.T) {
	s := syncStore(t)
	ctx := context.Background()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, row := range []string{
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-p','p','in-queue','r-00005',0)`,
			`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-r','r','in-queue','r-00010','docs/roadmap.md',0)`,
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-q','q','in-queue','0002',0)`,
			`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-n','n','in-queue','0003',0)`,
		} {
			if _, err := tx.Exec(row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	exec(t, s, `UPDATE items SET rank_before='item-r' WHERE item_id='item-q'`)
	ranks := map[string]string{"item-p": "r-00005", "item-r": "r-00010", "item-q": "0002", "item-n": "0003"}

	place := func(id string, d item.Destination) record.Envelope {
		t.Helper()
		var env record.Envelope
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			var err error
			env, err = item.Place(ctx, tx, id, d, syncAt, "tillr-alert-route", "tillr-drain")
			return err
		}); err != nil {
			t.Fatalf("Place %s: %v", id, err)
		}
		return env
	}
	updates := func(id string) int {
		return count(t, s, `SELECT COUNT(*) FROM events WHERE kind=? AND object_id=?`, item.UpdateKind, id)
	}
	events := func() int {
		return count(t, s, `SELECT COUNT(*) FROM events`)
	}

	// Setting the anchor on item-p, which already sits before item-r.
	before := updates("item-p")
	env := place("item-p", item.Destination{Before: "item-r"})
	if got := updates("item-p") - before; got != 1 {
		t.Fatalf("setting the anchor appended %d item.update events, want 1", got)
	}
	seq := int64Column(t, s, `SELECT event_seq FROM items WHERE item_id='item-p'`)
	if last := int64Column(t, s, `SELECT MAX(seq) FROM events WHERE kind=? AND object_id='item-p'`, item.UpdateKind); last != seq {
		t.Fatalf("row event_seq=%d, last item.update seq=%d; want equal", seq, last)
	}
	if got := receiptEventSeq(t, env); got != seq {
		t.Fatalf("receipt event_seq=%d, row event_seq=%d; want equal", got, seq)
	}
	if rb := column(t, s, `SELECT COALESCE(rank_before,'') FROM items WHERE item_id='item-p'`); rb != "item-r" {
		t.Fatalf("rank_before=%q, want item-r", rb)
	}
	assertRanksUnchanged(t, s, ranks)

	// An identical repeat writes nothing and reports the row's current event_seq.
	total := events()
	env = place("item-p", item.Destination{Before: "item-r"})
	if got := events(); got != total {
		t.Fatalf("identical repeat appended %d events, want 0", got-total)
	}
	if got := receiptEventSeq(t, env); got != seq {
		t.Fatalf("repeat receipt event_seq=%d, want row event_seq %d", got, seq)
	}

	// Clearing the anchor on item-q at its unchanged position, before non-roadmap item-n.
	before = updates("item-q")
	env = place("item-q", item.Destination{Before: "item-n"})
	if got := updates("item-q") - before; got != 1 {
		t.Fatalf("clearing the anchor appended %d item.update events, want 1", got)
	}
	seq = int64Column(t, s, `SELECT event_seq FROM items WHERE item_id='item-q'`)
	if last := int64Column(t, s, `SELECT MAX(seq) FROM events WHERE kind=? AND object_id='item-q'`, item.UpdateKind); last != seq {
		t.Fatalf("row event_seq=%d, last item.update seq=%d; want equal", seq, last)
	}
	if got := receiptEventSeq(t, env); got != seq {
		t.Fatalf("receipt event_seq=%d, row event_seq=%d; want equal", got, seq)
	}
	if rb := column(t, s, `SELECT COALESCE(rank_before,'') FROM items WHERE item_id='item-q'`); rb != "" {
		t.Fatalf("rank_before=%q after clearing, want empty", rb)
	}
	assertRanksUnchanged(t, s, ranks)
}

// fileRequestRank files one request with the given destination and returns its new rank.
func fileRequestRank(t *testing.T, s *store.Store, dest item.Destination, title string) string {
	t.Helper()
	ctx := context.Background()
	var newID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words: []byte(title + "."), Title: title, Destination: dest,
			At: syncAt, By: "owner", Via: "cli",
		})
		if err != nil {
			return err
		}
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &body); err != nil {
			return err
		}
		newID = body.ItemID
		return nil
	}); err != nil {
		t.Fatalf("file %q with %+v: %v", title, dest, err)
	}
	return rankOf(t, s, newID)
}

// Long runs of placements against a fixed roadmap must all file, keep their ranks in
// filing order and within the 64-byte cap, and leave every roadmap rank untouched.
func TestLongPlacementRunsStayOrderedBoundedAndRoadmapImmutable(t *testing.T) {
	t.Run("last-after-roadmap-row", func(t *testing.T) {
		tails := map[string]string{
			"no-other-row": "",
			"m-tail":       "r-00500" + strings.Repeat("m", 57),
			"z-tail":       strings.Repeat("z", 64),
		}
		for name, tail := range tails {
			t.Run(name, func(t *testing.T) {
				s := syncStore(t)
				ctx := context.Background()
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-500','r','in-queue','r-00500','docs/roadmap.md',0)`); err != nil {
						return err
					}
					if tail == "" {
						return nil
					}
					_, err := tx.Exec(`INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-tail','tail','in-queue',?,0)`, tail)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				prev := "r-00500"
				for i := range 70 {
					got := fileRequestRank(t, s, item.Destination{To: "last"}, fmt.Sprintf("Follow-up %d", i))
					if got == "" || len(got) > 64 {
						t.Fatalf("request %d rank %q is empty or longer than 64 bytes", i, got)
					}
					if i == 0 && tail != "" {
						// A non-roadmap tail may be respaced by the first placement, so the
						// request is compared with the tail's rank as stored after filing.
						prev = column(t, s, `SELECT rank FROM items WHERE item_id='item-tail'`)
					}
					if got <= prev {
						t.Fatalf("request %d rank %q does not follow %q", i, got, prev)
					}
					if got <= "r-00500" {
						t.Fatalf("request %d rank %q does not follow the roadmap row r-00500", i, got)
					}
					prev = got
				}
				assertRanksUnchanged(t, s, map[string]string{"item-roadmap-500": "r-00500"})
			})
		}
	})

	t.Run("bounded-between-roadmap-rows", func(t *testing.T) {
		s := syncStore(t)
		ctx := context.Background()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, row := range []string{
				`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-50','a','in-queue','r-00050','docs/roadmap.md',0)`,
				`INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES('item-roadmap-60','b','in-queue','r-00060','docs/roadmap.md',0)`,
			} {
				if _, err := tx.Exec(row); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		prevID := "item-roadmap-50"
		prev := "r-00050"
		for i := range 100 {
			got := fileRequestRank(t, s, item.Destination{After: prevID}, fmt.Sprintf("Bounded %d", i))
			if got == "" || len(got) > 64 {
				t.Fatalf("bounded request %d rank %q is empty or longer than 64 bytes", i, got)
			}
			if got <= prev || got >= "r-00060" {
				t.Fatalf("bounded request %d rank %q is not strictly between %q and r-00060", i, got, prev)
			}
			prev = got
			prevID = itemIDOfRank(t, s, got)
		}
		assertRanksUnchanged(t, s, map[string]string{"item-roadmap-50": "r-00050", "item-roadmap-60": "r-00060"})
	})
}

// itemIDOfRank returns the item whose stored rank is rank.
func itemIDOfRank(t *testing.T, s *store.Store, rank string) string {
	t.Helper()
	var id string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT item_id FROM items WHERE rank=?`, rank).Scan(&id)
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

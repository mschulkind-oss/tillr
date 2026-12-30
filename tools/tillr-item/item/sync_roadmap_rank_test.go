package item_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSyncRoadmapMiddleBandOrderReorderAndNoOp(t *testing.T) {
	s := syncStore(t)

	// Non-roadmap items above (< "r-") and below (> "r-") the roadmap band.
	for _, tc := range []struct{ id, state, rank string }{
		{"fixer-main-1234", "in-queue", "0001"},
		{"item-request-urgent", "in-queue", "5000"},
		{"item-request-later", "in-queue", "z-0001"},
		{"item-parked", "not-started", ""},
	} {
		exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, tc.id, tc.id, tc.state, tc.rank)
	}

	docs := []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", "")+fromBlock("item-c", "")+"## Icebox\n"+fromBlock("item-parked", "")),
	}
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/tillr/roadmap.md"}, Documents: docs, At: syncAt}
	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(report.Findings) != 0 {
		t.Fatal(report.Findings)
	}

	for _, want := range []struct{ id, rank, rf string }{
		{"item-a", "r-00010", "docs/tillr/roadmap.md"},
		{"item-b", "r-00020", "docs/tillr/roadmap.md"},
		{"item-c", "r-00030", "docs/tillr/roadmap.md"},
		{"item-parked", "", ""},
		{"fixer-main-1234", "0001", ""},
		{"item-request-urgent", "5000", ""},
		{"item-request-later", "z-0001", ""},
	} {
		gotRank := column(t, s, `SELECT rank FROM items WHERE item_id=?`, want.id)
		gotRF := column(t, s, `SELECT roadmap_file FROM items WHERE item_id=?`, want.id)
		if gotRank != want.rank || gotRF != want.rf {
			t.Fatalf("%s: got rank=%q roadmap_file=%q, want rank=%q roadmap_file=%q", want.id, gotRank, gotRF, want.rank, want.rf)
		}
	}
	assertFromOrder(t, s, "fixer-main-1234,item-request-urgent,item-a,item-b,item-c,item-request-later,item-parked")

	// No-op sync when roadmap order is unchanged writes zero events.
	eventsBefore := count(t, s, `SELECT count(*) FROM events`)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := count(t, s, `SELECT count(*) FROM events`); got != eventsBefore {
		t.Fatalf("unchanged sync appended %d events", got-eventsBefore)
	}
	if report.UpdatedCount != 0 {
		t.Fatalf("unchanged sync updated=%v, want 0", report.Updated)
	}

	// Reorder the roadmap: c, a, b.
	in.Documents = []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-c", "")+fromBlock("item-a", "")+fromBlock("item-b", "")+"## Icebox\n"+fromBlock("item-parked", "")),
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ id, rank string }{
		{"item-c", "r-00010"},
		{"item-a", "r-00020"},
		{"item-b", "r-00030"},
		{"fixer-main-1234", "0001"},
		{"item-request-urgent", "5000"},
		{"item-request-later", "z-0001"},
	} {
		if got := column(t, s, `SELECT rank FROM items WHERE item_id=?`, want.id); got != want.rank {
			t.Fatalf("after reorder %s: rank=%q, want %q", want.id, got, want.rank)
		}
	}
	assertFromOrder(t, s, "fixer-main-1234,item-request-urgent,item-c,item-a,item-b,item-request-later,item-parked")
}

func TestRankAndPlaceRefuseRoadmapGovernedItemsAndAllowNonRoadmapAndUnconfigured(t *testing.T) {
	s := syncStore(t)
	docs := []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", "")),
	}
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/tillr/roadmap.md"}, Documents: docs, At: syncAt}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Non-roadmap item can be ranked freely.
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-req-1','Req','in-queue','',0)`)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SetRank(context.Background(), tx, "item-req-1", "0001", syncAt)
		return err
	}); err != nil {
		t.Fatalf("ranking non-roadmap item: %v", err)
	}

	// Roadmap-backed item is refused by SetRank and PlaceWhy, naming the governing roadmap file.
	for _, op := range []struct {
		name string
		fn   func(*store.Tx) error
	}{
		{"SetRank", func(tx *store.Tx) error {
			_, err := item.SetRank(context.Background(), tx, "item-a", "0001", syncAt)
			return err
		}},
		{"SetRankBefore", func(tx *store.Tx) error {
			_, err := item.SetRankBefore(context.Background(), tx, "item-a", "item-b", syncAt)
			return err
		}},
		{"PlaceWhy", func(tx *store.Tx) error {
			_, err := item.PlaceWhy(context.Background(), tx, "item-a", item.Destination{To: "last"}, syncAt, "owner", "cli", "")
			return err
		}},
	} {
		err := s.WriteTx(context.Background(), op.fn)
		rej, ok := item.RejectionOf(err)
		if !ok || rej.Rule != "roadmap-governed" || !strings.Contains(rej.Error(), "docs/tillr/roadmap.md") {
			t.Fatalf("%s: got %v, want roadmap-governed naming docs/tillr/roadmap.md", op.name, err)
		}
	}

	// When no roadmap is configured ([sync] roadmaps absent), all items are store-ranked.
	s2 := syncStore(t)
	runSync(t, s2, "", docs...)
	if err := s2.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SetRank(context.Background(), tx, "item-a", "0001", syncAt)
		return err
	}); err != nil {
		t.Fatalf("ranking item in repo with no roadmap configured: %v", err)
	}
	if got := column(t, s2, `SELECT rank FROM items WHERE item_id='item-a'`); got != "0001" {
		t.Fatalf("rank=%q, want 0001", got)
	}
}

func TestAnchoredNonRoadmapItemTracksTargetAcrossRoadmapReordersAndPark(t *testing.T) {
	s := syncStore(t)
	docs := []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-a", "")+fromBlock("item-b", "")+fromBlock("item-c", "")),
	}
	in := item.SyncInput{Partial: true, Roadmaps: []string{"docs/tillr/roadmap.md"}, Documents: docs, At: syncAt}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	exec(t, s, `INSERT INTO items(item_id,title,state,rank,updated_at) VALUES('item-req-1','Req 1','in-queue','z-0001',0)`)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.SetRankBefore(context.Background(), tx, "item-req-1", "item-b", syncAt)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT rank_before FROM items WHERE item_id='item-req-1'`); got != "item-b" {
		t.Fatalf("rank_before=%q, want item-b", got)
	}
	assertFromOrder(t, s, "item-a,item-req-1,item-b,item-c")

	// Unchanged sync keeps anchor without writing events.
	eventsBefore := count(t, s, `SELECT count(*) FROM events`)
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := count(t, s, `SELECT count(*) FROM events`); got != eventsBefore {
		t.Fatalf("unchanged sync with anchor appended %d events", got-eventsBefore)
	}

	// Reorder roadmap: item-b moves to 1st.
	in.Documents = []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-b", "")+fromBlock("item-a", "")+fromBlock("item-c", "")),
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertFromOrder(t, s, "item-req-1,item-b,item-a,item-c")

	// Reorder roadmap: item-b moves to 3rd.
	in.Documents = []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-a", "")+fromBlock("item-c", "")+fromBlock("item-b", "")),
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertFromOrder(t, s, "item-a,item-c,item-req-1,item-b")

	// Park item-b in Icebox: item-req-1 keeps its last key.
	lastKey := column(t, s, `SELECT rank FROM items WHERE item_id='item-req-1'`)
	in.Documents = []item.SyncDocument{
		doc("docs/tillr/roadmap.md", "## Next\n"+fromBlock("item-a", "")+fromBlock("item-c", "")+"## Icebox\n"+fromBlock("item-b", "")),
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT rank FROM items WHERE item_id='item-req-1'`); got != lastKey {
		t.Fatalf("parked target changed anchored key: %q -> %q", lastKey, got)
	}
}

func TestSyncCompanionAfterStaleRoadmapRankTie(t *testing.T) {
	s := syncStore(t)
	const roadmap = "docs/roadmap.md"
	const staleTask = "item-tasks-reliability-roadmap-audit-p0-dispositions"
	const source = "item-design-design-closed-loop-drain-and-seat-contracts"
	const task = "item-closed-loop-0"
	const design = "docs/design/closed-loop-drain-and-seat-contracts.md"
	const companion = "docs/design/closed-loop-drain-and-seat-contracts-plan.md"
	exec(t, s, `INSERT INTO items(item_id,title,state,rank,roadmap_file,updated_at) VALUES(?,?,'in-queue','r-00010',?,0)`, staleTask, staleTask, roadmap)
	in := item.SyncInput{
		At: syncAt, Roadmaps: []string{roadmap},
		Index: companionIndex(map[string]string{design: "DESIGN", companion: "DECIDED"}),
		Documents: []item.SyncDocument{
			doc(roadmap, "# Roadmap\n\n## Proposed top milestone\n\n<a id=\"ms-closed-loop-drain-pilot\"></a>\n\n- [Closed-loop design](design/closed-loop-drain-and-seat-contracts.md) ([plan](design/closed-loop-drain-and-seat-contracts-plan.md))\n\n## Next milestone\n\n"+fromBlock("item-next", "")),
			doc(design, companionDesign),
			doc(companion, strings.Replace(companionPlanDoc("DECIDED", "## Tasks\n\n### Task 0: Prove admission\n\n- **ID:** `item-closed-loop-0`\n- **After:** none\n- **Criteria:**\n  - **c1:** Admission is checked.\n"), "  - foo.md", "  - closed-loop-drain-and-seat-contracts.md", 1)),
		},
	}
	ctx := context.Background()
	var dry, live item.SyncReport
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		dry, err = item.Sync(ctx, r, nil, in)
		return err
	}); err != nil {
		t.Fatalf("dry-run sync: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		live, err = item.Sync(ctx, tx.Reader(), tx, in)
		return err
	}); err != nil {
		t.Fatalf("live sync (dry run succeeded): %v", err)
	}
	assertFromOrder(t, s, source+","+staleTask+","+task+",item-next")
	for _, id := range []string{source, staleTask} {
		if got := column(t, s, `SELECT rank || '|' || roadmap_file FROM items WHERE item_id=?`, id); got != "r-00010|"+roadmap {
			t.Fatalf("%s moved: %s", id, got)
		}
	}
	for _, report := range []item.SyncReport{dry, live} {
		want := item.SyncPlacement{ItemID: task, Place: 3, From: source}
		if !slices.Contains(report.Placed, want) {
			t.Fatalf("dry-run=%v: placements %+v missing %+v", report.DryRun, report.Placed, want)
		}
	}
}

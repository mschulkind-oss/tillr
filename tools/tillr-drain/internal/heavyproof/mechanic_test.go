package heavyproof

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr/graphstore"
)

// redCheckExec fails chk-a and passes every other check.
func redCheckExec(ctx context.Context, commitSHA, checkID string) (CheckResult, error) {
	if checkID == "chk-a" {
		return CheckResult{CheckID: checkID, Passed: false, OutputHash: "h-" + commitSHA, OutputExcerpt: "chk-a failed at " + commitSHA}, nil
	}
	return CheckResult{CheckID: checkID, Passed: true, OutputHash: "ok-" + commitSHA}, nil
}

func runRedProof(t *testing.T, w graphwire.Writer, tip string) FullProofOutcome {
	t.Helper()
	out, err := RunFullProof(context.Background(), w, "main", tip, []string{"chk-a", "chk-b"}, redCheckExec, nil)
	if err != nil || out.Status != "red" {
		t.Fatalf("RunFullProof(%s) = (%+v, %v), want red", tip, out, err)
	}
	return out
}

// latestRed returns the most recent trunk-red fact for checkID opened by the full proof of tip.
func latestRed(t *testing.T, w graphwire.Writer, tip, checkID string) graphstore.TrunkRedFact {
	t.Helper()
	q, err := w.ReadQueue(context.Background())
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	reds, err := graphstore.TrunkRedFacts(q.Facts)
	if err != nil {
		t.Fatalf("TrunkRedFacts: %v", err)
	}
	var found *graphstore.TrunkRedFact
	for i := range reds {
		if reds[i].CheckID == checkID && reds[i].ProofNodeID == FullProofNodeID(tip) {
			found = &reds[i]
		}
	}
	if found == nil {
		t.Fatalf("no trunk-red fact for %s on %s", checkID, tip)
	}
	return *found
}

// mechanicItemIDs lists every queue item filed as a pending-attribution mechanic for checkID.
func mechanicItemIDs(t *testing.T, w graphwire.Writer, checkID string) []string {
	t.Helper()
	q, err := w.ReadQueue(context.Background())
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	prefix := graphwire.MechanicItemIDPrefix(checkID, graphstore.AttributionPending)
	var ids []string
	for _, it := range q.Items {
		if it.ItemID == prefix || len(it.ItemID) > len(prefix) && it.ItemID[:len(prefix)+1] == prefix+"-" {
			ids = append(ids, it.ItemID)
		}
	}
	return ids
}

// landItem drives itemID's work node to submitted and then lands it, so the item is closed.
func landItem(t *testing.T, path, itemID string) {
	t.Helper()
	ctx := context.Background()
	gs, err := graphstore.OpenSQLite(ctx, path, graphwire.Policy())
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer gs.Close()
	check := func(res graphstore.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if res.Refusal != nil {
			t.Fatalf("refused: %+v", res.Refusal)
		}
	}
	v, err := gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		t.Fatalf("ReadItem: %v", err)
	}
	check(gs.Claim(ctx, graphstore.ClaimRequest{RequestID: "claim-work:" + itemID, ItemID: itemID, NodeID: "work", Base: v.Revision, By: "test", Chosen: graphstore.Chosen{Seat: "mechanic"}}))
	check(gs.End(ctx, graphstore.EndRequest{RequestID: "end-work:" + itemID, ItemID: itemID, NodeID: "work", Ending: graphstore.Ending{Cause: "submitted"}}))
	v, err = gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		t.Fatalf("ReadItem: %v", err)
	}
	check(gs.Transform(ctx, graphstore.TransformRequest{RequestID: "land-node:" + itemID, ItemID: itemID, Base: v.Revision, Rule: "test-land", Add: []graphstore.Node{{ID: "land", Kind: graphstore.KindLandAttempt, Command: "land"}}}))
	v, err = gs.ReadItem(ctx, itemID, 0)
	if err != nil {
		t.Fatalf("ReadItem: %v", err)
	}
	check(gs.Claim(ctx, graphstore.ClaimRequest{RequestID: "claim-land:" + itemID, ItemID: itemID, NodeID: "land", Base: v.Revision, By: "test"}))
	check(gs.End(ctx, graphstore.EndRequest{RequestID: "end-land:" + itemID, ItemID: itemID, NodeID: "land", Ending: graphstore.Ending{Cause: "landed"}}))
}

func TestRedProofFilesOneMechanicLinkedOnTrunkRed(t *testing.T) {
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	runRedProof(t, w, "tip-1")

	red := latestRed(t, w, "tip-1", "chk-a")
	if red.RemedyKind != graphstore.RemedyMechanic || red.RemedyItemID == "" {
		t.Fatalf("trunk-red remedy = (%q, %q), want mechanic with an item", red.RemedyKind, red.RemedyItemID)
	}
	if red.Attribution != graphstore.AttributionPending {
		t.Fatalf("attribution = %q, want pending (a red is never attributed here)", red.Attribution)
	}
	ids := mechanicItemIDs(t, w, "chk-a")
	if len(ids) != 1 || ids[0] != red.RemedyItemID {
		t.Fatalf("mechanic items = %v, want exactly [%s]", ids, red.RemedyItemID)
	}

	// No revert or bisect queue node is added, and no landing is attributed.
	q, err := w.ReadQueue(context.Background())
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	for _, n := range q.Nodes {
		if n.Kind != graphstore.KindProof || (n.Proof != nil && n.Proof.Mode != "full") {
			t.Fatalf("queue node %s = kind %s, want only full proofs", n.ID, n.Kind)
		}
	}
	if red.AttributedLandingID != "" || red.AttributedItemID != "" {
		t.Fatalf("red attributed to landing %q / item %q, want none", red.AttributedLandingID, red.AttributedItemID)
	}
}

func TestRedMechanicIsSafeToRepeatAndAfterRestart(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	runRedProof(t, w, "tip-1")
	first := latestRed(t, w, "tip-1", "chk-a").RemedyItemID

	// A repeated call on the ended red node links the same open mechanic.
	out, err := RunFullProof(ctx, w, "main", "tip-1", []string{"chk-a", "chk-b"}, redCheckExec, nil)
	if err != nil || out.Status != "red" {
		t.Fatalf("repeated RunFullProof = (%+v, %v), want red", out, err)
	}
	if got := latestRed(t, w, "tip-1", "chk-a").RemedyItemID; got != first {
		t.Fatalf("repeated call linked %q, want %q", got, first)
	}

	// A restart after the red ending and before any trunk-red fact: the ended node has no facts yet.
	endRedWithoutFacts(t, w, "tip-2")
	out, err = RunFullProof(ctx, w, "main", "tip-2", []string{"chk-a", "chk-b"}, redCheckExec, nil)
	if err != nil || out.Status != "red" {
		t.Fatalf("resumed red RunFullProof = (%+v, %v), want red", out, err)
	}

	// A later red tip joins the mechanic still open for chk-a.
	if got := latestRed(t, w, "tip-2", "chk-a").RemedyItemID; got != first {
		t.Fatalf("later red tip linked %q, want the open mechanic %q", got, first)
	}
	if ids := mechanicItemIDs(t, w, "chk-a"); len(ids) != 1 {
		t.Fatalf("mechanic items = %v, want one", ids)
	}
}

// endRedWithoutFacts writes the state a restart leaves behind: a full proof node ended red
// whose trunk-red facts were never recorded.
func endRedWithoutFacts(t *testing.T, w graphwire.Writer, tip string) {
	t.Helper()
	ctx := context.Background()
	node, _, err := EnsureFullProof(ctx, w, "main", tip, []string{"chk-a", "chk-b"})
	if err != nil {
		t.Fatalf("EnsureFullProof: %v", err)
	}
	q, err := w.ReadQueue(ctx)
	if err != nil {
		t.Fatalf("ReadQueue: %v", err)
	}
	if _, err := w.ClaimQueueNode(ctx, graphstore.ClaimQueueNodeRequest{RequestID: "claim:" + string(node.ID), NodeID: node.ID, Base: q.Revision, By: "drain", Lane: "proof"}); err != nil {
		t.Fatalf("ClaimQueueNode: %v", err)
	}
	if _, err := w.EndQueueNode(ctx, graphstore.EndQueueNodeRequest{
		RequestID: "end:" + string(node.ID),
		NodeID:    node.ID,
		Ending: graphstore.Ending{Cause: "red", Proof: &graphstore.ProofEnding{
			CommitSHA:     tip,
			FailingChecks: []graphstore.ProofCheckOutput{{CheckID: "chk-a", OutputHash: "h-" + tip, OutputExcerpt: "chk-a failed at " + tip}},
			PassingChecks: []string{"chk-b"},
		}},
	}); err != nil {
		t.Fatalf("EndQueueNode: %v", err)
	}
}

func TestRedAfterLandedMechanicFilesNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	w := graphwire.Writer{Path: path}
	runRedProof(t, w, "tip-1")
	first := latestRed(t, w, "tip-1", "chk-a").RemedyItemID

	landItem(t, path, first)

	runRedProof(t, w, "tip-2")
	second := latestRed(t, w, "tip-2", "chk-a").RemedyItemID
	if second == "" || second == first {
		t.Fatalf("red after landed mechanic linked %q, want a new item (landed %q)", second, first)
	}
}

func TestRedProofSkipsDisabledAndClearedChecks(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	if _, err := w.RecordTrunkCheckDisabled(ctx, "disabled:chk-a", graphstore.TrunkCheckDisabledFact{
		CheckID: "chk-a", Disabled: true, ContradictedCommitSHA: "old", RedProofNodeID: "p-old", GreenProofNodeID: "p-older",
		DefectItemID: "defect-chk-a", Reason: "contradicted-flaky",
	}); err != nil {
		t.Fatalf("RecordTrunkCheckDisabled: %v", err)
	}
	runRedProof(t, w, "tip-1")
	if red := latestRed(t, w, "tip-1", "chk-a"); red.RemedyKind != graphstore.RemedyNone || red.RemedyItemID != "" {
		t.Fatalf("disabled check remedy = (%q, %q), want none", red.RemedyKind, red.RemedyItemID)
	}
	if ids := mechanicItemIDs(t, w, "chk-a"); len(ids) != 0 {
		t.Fatalf("disabled check filed mechanics %v, want none", ids)
	}
}

func TestRedProofResumeAfterClearedFilesNothing(t *testing.T) {
	ctx := context.Background()
	w := graphwire.Writer{Path: filepath.Join(t.TempDir(), "store.db")}
	runRedProof(t, w, "tip-1")
	before := mechanicItemIDs(t, w, "chk-a")
	if len(before) != 1 {
		t.Fatalf("mechanic items after red = %v, want one", before)
	}

	// The check went green after the red: its fact is cleared, and a resumed proof must not reopen it.
	if _, err := w.RecordTrunkRed(ctx, "cleared:tip-1", graphstore.TrunkRedFact{
		CheckID: "chk-a", Status: graphstore.TrunkRedStatusCleared, RedCommitSHA: "tip-1",
		ProofNodeID: FullProofNodeID("tip-1"), Attribution: graphstore.AttributionPending,
		RemedyKind: graphstore.RemedyMechanic, RemedyItemID: before[0], OpenedSeq: 1, ClearedSeq: 2,
	}); err != nil {
		t.Fatalf("RecordTrunkRed cleared: %v", err)
	}
	if _, err := RunFullProof(ctx, w, "main", "tip-1", []string{"chk-a", "chk-b"}, redCheckExec, nil); err != nil {
		t.Fatalf("resumed RunFullProof: %v", err)
	}
	if got := latestRed(t, w, "tip-1", "chk-a"); got.Status != graphstore.TrunkRedStatusCleared {
		t.Fatalf("latest fact after resume = %+v, want the cleared fact", got)
	}
	if after := mechanicItemIDs(t, w, "chk-a"); len(after) != len(before) {
		t.Fatalf("mechanics after resume = %v, want %v", after, before)
	}
}

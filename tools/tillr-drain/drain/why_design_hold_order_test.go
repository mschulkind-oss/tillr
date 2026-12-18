package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func TestWhyOrdersDesignDocumentHoldsAheadOfLoopWideHolds(t *testing.T) {
	f, l := passFixture(t,
		"item-design-icebox",
		"item-design-open-q",
		"item-design-unknown-q",
		"item-design-pieces",
		"item-pieces-t1",
	)
	installQuestionGatedDefinition(t, f)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(f.root, "docs/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/tillr/roadmap.md"),
		"# Roadmap\n\n- [OpenQ](../design/open-q.md)\n- [UnknownQ](../design/unknown-q.md)\n- [Pieces](../design/pieces.md)\n\n## Icebox\n\n- [Parked Design](../design/icebox.md)\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/icebox.md"), "---\nstage: DESIGN\n---\n# Parked Design\n")
	openQDoc := "---\nstage: DESIGN\n---\n# Open Q\n"
	writeForkFile(t, filepath.Join(f.root, "docs/design/open-q.md"), openQDoc)
	openQBlob := strings.TrimSpace(runGit(t, f.root, "hash-object", "docs/design/open-q.md"))
	writeForkFile(t, filepath.Join(f.root, "docs/design/open-q-plan.md"),
		"---\nstatus: accepted\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - open-q.md\n---\n# Open Q Plan\n\n**Design stamped at:** `"+openQBlob+"`\n")
	writeForkFile(t, filepath.Join(f.root, "docs/design/unknown-q.md"), "---\nstage: DESIGN\n---\n# Unknown Q\n")
	piecesDoc := "---\nstage: DECIDED\n---\n# Pieces\n"
	writeForkFile(t, filepath.Join(f.root, "docs/design/pieces.md"), piecesDoc)
	piecesBlob := strings.TrimSpace(runGit(t, f.root, "hash-object", "docs/design/pieces.md"))
	writeForkFile(t, filepath.Join(f.root, "docs/design/pieces-plan.md"),
		"---\nstatus: accepted\nstage: DECIDED\nplanning-actions: none\ndepends-on:\n  - pieces.md\n---\n# Pieces Plan\n\n**Design stamped at:** `"+piecesBlob+"`\n")
	runGit(t, f.root, "add", "docs")
	runGit(t, f.root, "commit", "-qm", "add roadmap and design docs")

	// Make trunk unproved / broken: GreenRef behind TrunkRef with a trunk fixer.
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runGit(t, f.root, "update-ref", GreenRef, base)
	red := ownerCommit(t, f.root, "red.txt")
	if _, err := l.fileTrunkFixer(ctx, red, []string{"go-test-tillr-drain"}, GateOutcome{SuspectPaths: []string{"red.txt"}}); err != nil {
		t.Fatal(err)
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		for id, doc := range map[string]string{
			"item-design-icebox":    "docs/design/icebox.md",
			"item-design-open-q":    "docs/design/open-q.md",
			"item-design-unknown-q": "docs/design/unknown-q.md",
			"item-design-pieces":    "docs/design/pieces.md",
			"item-pieces-t1":        "docs/design/pieces.md",
		} {
			if _, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, doc, id); err != nil {
				return err
			}
		}
		if _, err := item.SetState(ctx, tx, "item-design-icebox", StateBlocked, l.cfg.Now(), item.WaitingOn{Waiter: "owner", Reason: "icebox"}); err != nil {
			return err
		}
		return nil
	})

	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	idx := vantage.ParseIndex([]byte(`{"index":{"documents":[
		{"path":"docs/design/icebox.md","status":"draft","stage":"DESIGN","questions":[]},
		{"path":"docs/design/open-q.md","status":"draft","stage":"DESIGN","questions":[{"id":"OQ-1","title":"Which shape?","state":"open"}]},
		{"path":"docs/design/pieces.md","status":"accepted","stage":"DECIDED","questions":[]}
	]}}`), "preloaded")

	var ans, unknownAns WhyAnswer
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		ans, err = Why(r, Pass{
			StorePath:      f.storePath,
			Root:           f.root,
			Now:            l.cfg.Now().Format(time.RFC3339),
			AvailableLanes: &l.cfg.Lanes,
		}, l.cfg.Policy, vantage.Preloaded(f.root, idx))
		if err != nil {
			return err
		}
		unknownAns, err = Why(r, Pass{
			StorePath:      f.storePath,
			Root:           f.root,
			Now:            l.cfg.Now().Format(time.RFC3339),
			AvailableLanes: &l.cfg.Lanes,
		}, l.cfg.Policy, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	byID := map[string]WhyRow{}
	for _, row := range ans.Rows {
		byID[row.ItemID] = row
	}
	unknownByID := map[string]WhyRow{}
	for _, row := range unknownAns.Rows {
		unknownByID[row.ItemID] = row
	}

	ice := byID["item-design-icebox"]
	if !strings.HasPrefix(ice.Reason, "icebox") || ice.Class != "parked" || !strings.HasPrefix(ice.Mover, "owner; move ") {
		t.Fatalf("icebox row = %+v, want reason=icebox*, class=parked, mover=owner; move ...", ice)
	}
	if ans.Summary.OwnerWaiting != 1 {
		t.Fatalf("Summary.OwnerWaiting = %d, want 1 (only open-q; icebox parked must not count)", ans.Summary.OwnerWaiting)
	}

	openQ := byID["item-design-open-q"]
	if openQ.Reason != ReasonQuestionOpen || !strings.HasPrefix(openQ.Mover, "owner; answer ") {
		t.Fatalf("open-q row = %+v, want question-open with owner; answer ... ahead of trunk-broken", openQ)
	}

	unknownQ := unknownByID["item-design-unknown-q"]
	if unknownQ.Reason != ReasonQuestionsUnknown || !strings.HasPrefix(unknownQ.Mover, "drain; ") {
		t.Fatalf("unknown-q row = %+v, want questions-unknown with drain; ... ahead of trunk-broken", unknownQ)
	}

	pieces := byID["item-design-pieces"]
	if pieces.Reason != ReasonWaitsOnPieces || !strings.HasPrefix(pieces.Mover, "drain; ") {
		t.Fatalf("pieces row = %+v, want waits-on-pieces with drain; ... ahead of trunk-broken", pieces)
	}
}

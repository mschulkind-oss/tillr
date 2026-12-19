package drain_test

import (
	"context"
	"crypto/sha1" //nolint:gosec // git blob identity
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

const openDesign = "# D\n\n## Open questions\n\nShould it refresh?\n"

func blobSHA(text string) string {
	h := sha1.New() //nolint:gosec
	fmt.Fprintf(h, "blob %d\x00", len(text))
	h.Write([]byte(text))
	return fmt.Sprintf("%x", h.Sum(nil))
}

func companionPlan(stage, stamp string) string {
	return "---\nstatus: accepted\nstage: " + stage + "\nplanning-actions: none\n---\n\n# D plan\n\n**Design stamped at:** `" + stamp + "`\n\n## Tasks\n"
}

// openDesignPlan files the routed design item `item-design-d` and the named tasks against
// docs/d.md, writes the plan text given (none when ""), plans one tick and answers each decision.
func openDesignPlan(t *testing.T, designState, plan string, tasks map[string]string, waits []waitRow, free ...string) map[string]decision {
	t.Helper()
	root := fixtureRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/d.md"), []byte(openDesign), 0o644); err != nil {
		t.Fatal(err)
	}
	if plan != "" {
		if err := os.WriteFile(filepath.Join(root, "docs/d-plan.md"), []byte(plan), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	records := []string{itemRecordWithDoc("item-design-d", designState, "docs/d.md")}
	for id, state := range tasks {
		records = append(records, itemRecordWithDoc(id, state, "docs/d.md"))
	}
	storePath := fixture(t, records...)
	selectDesignPrerequisites(t, storePath)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, w := range waits {
			if _, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, heading_slug, quoted_question, section_sha256, source) VALUES(?,?,?,?,?,?,?, 'plan')`,
				w.item, w.ref, w.doc, w.qid, w.slug, w.quote, w.hash); err != nil {
				return err
			}
		}
		for _, id := range free {
			if _, err := tx.Exec(`INSERT INTO item_question_overrides(item_id, ref_key, op, doc_path, question_id) VALUES(?,?,?,?,?)`, id, "*", "drop", "", ""); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	idx := indexStub(t, map[string]any{"path": "docs/d.md", "questions": []map[string]any{{"id": "OQ-1", "state": "open"}}})
	tickPath := tick(t, "2026-11-28T00:00:00Z", []string{"lane-1", "lane-2"}, 2, policy(t, "/bin/true"))
	out := map[string]decision{}
	for _, r := range planFrom(t, storePath, tickPath, root, idx) {
		out[r.Payload.ItemID] = r.Payload
	}
	return out
}

func TestOpenDesignPlansWhenCompanionPlanMissingOrUndecided(t *testing.T) {
	t.Parallel()
	stamp := blobSHA(openDesign)
	for name, plan := range map[string]string{
		"absent":     "",
		"undecided":  companionPlan("PROPOSED", stamp),
		"no-section": "# plan with no frontmatter\n**Design stamped at:** " + stamp + "\n",
	} {
		got := openDesignPlan(t, "in-queue", plan, nil, nil)
		if d := got["item-design-d"]; d.Action != "dispatch" {
			t.Fatalf("%s: a design with an open question and no current plan must dispatch its plan run: %+v", name, d)
		}
	}
	// A DECIDED companion plan without a matching blob-SHA stamp is still current and must NOT dispatch plan.
	for name, plan := range map[string]string{
		"different-blob": companionPlan("DECIDED", blobSHA("an older design")),
		"unstamped":      "---\nstage: DECIDED\n---\n\n# plan\n",
	} {
		got := openDesignPlan(t, "in-queue", plan, nil, nil)
		if d := got["item-design-d"]; d.Action == "dispatch" {
			t.Fatalf("%s: a DECIDED companion plan must not trigger a restamp plan dispatch: %+v", name, d)
		}
	}
}

func TestOpenDesignWaitsOnPiecesWhileATaskIsFree(t *testing.T) {
	t.Parallel()
	plan := companionPlan("DECIDED", blobSHA(openDesign))
	got := openDesignPlan(t, "in-queue", plan, map[string]string{"item-d-t1": "in-queue", "item-d-t2": "in-queue"},
		[]waitRow{{item: "item-d-t2", ref: "docs/d.md#OQ-1", doc: "docs/d.md", qid: "OQ-1"}}, "item-d-t1")
	if d := got["item-design-d"]; d.Action != "hold" || d.Reason != "waits-on-pieces" {
		t.Fatalf("an unfinished unheld task keeps the design waiting on pieces: %+v", d)
	}
	if d := got["item-d-t1"]; d.Action != "dispatch" {
		t.Fatalf("the free task dispatches: %+v", d)
	}
	if d := got["item-d-t2"]; d.Reason != "question-open" {
		t.Fatalf("the dependent task holds on its question only: %+v", d)
	}
}

func TestOpenDesignRestsOnQuestionWhenEveryTaskIsHeldOrNone(t *testing.T) {
	t.Parallel()
	plan := companionPlan("DECIDED", blobSHA(openDesign))
	got := openDesignPlan(t, "in-queue", plan, map[string]string{"item-d-t2": "in-queue", "item-d-t0": "landed"},
		[]waitRow{{item: "item-d-t2", ref: "docs/d.md#OQ-1", doc: "docs/d.md", qid: "OQ-1"}})
	if d := got["item-design-d"]; d.Action != "hold" || d.Reason != "question-open" || d.QuestionID != "OQ-1" {
		t.Fatalf("every unfinished task held: the design rests on the question: %+v", d)
	}
	got = openDesignPlan(t, "in-queue", plan, nil, nil)
	if d := got["item-design-d"]; d.Reason != "question-open" || d.QuestionID != "OQ-1" {
		t.Fatalf("a current plan with no tasks rests on the question: %+v", d)
	}
}

// An Icebox-parked design is not ready, so it never reaches the question read and never plans.
func TestOpenDesignParkedNeverDispatches(t *testing.T) {
	t.Parallel()
	got := openDesignPlan(t, "not-started", "", nil, nil)
	if d := got["item-design-d"]; d.Action == "dispatch" {
		t.Fatalf("a parked design must not dispatch: %+v", d)
	}
}

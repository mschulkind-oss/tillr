package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

const rollupDesign = "# D\n\n## Open questions\n\nShould it refresh?\n"

// rollupWhy files the routed design `item-design-d` and tasks t0 (landed), t1 (free),
// t2 (waits on OQ-2 for a reason) and t3 (waits on OQ-1 and OQ-2), then answers
// `tillr-drain why <item> --json`.
func rollupWhy(t *testing.T, itemID string, tasks map[string]string, states map[string]string) map[string]any {
	t.Helper()
	root := fixtureRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/d.md"), []byte(rollupDesign), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/d-plan.md"), []byte(companionPlan("DECIDED", blobSHA(rollupDesign))), 0o644); err != nil {
		t.Fatal(err)
	}
	records := []string{itemRecordWithDoc("item-design-d", "in-queue", "docs/d.md")}
	for id, state := range tasks {
		records = append(records, itemRecordWithDoc(id, state, "docs/d.md"))
	}
	storePath := fixture(t, records...)
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, w := range []struct{ item, qid, reason string }{
			{"item-d-t2", "OQ-2", "needs the refresh cadence"},
			{"item-d-t3", "OQ-1", "assumes manual refresh"},
			{"item-d-t3", "OQ-2", ""},
		} {
			if _, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, reason, source) VALUES(?,?,?,?,?, 'plan')`,
				w.item, "docs/d.md#"+w.qid, "docs/d.md", w.qid, w.reason); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT INTO item_question_overrides(item_id, ref_key, op) VALUES('item-d-t1', '*', 'drop')`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	var qs []map[string]any
	for id, state := range states {
		qs = append(qs, map[string]any{"id": id, "state": state, "title": "title of " + id})
	}
	idx := indexStub(t, map[string]any{"path": "docs/d.md", "questions": qs})
	code, out := invoke(t, "why", itemID, "--json", "--store", storePath, "--root", root, "--questions-cmd", idx,
		"--policy", policy(t, "/bin/true"), "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why exited %d: %s", code, out)
	}
	var row map[string]any
	if err := json.Unmarshal(out, &row); err != nil || row["item_id"] != itemID {
		t.Fatalf("a named why answers the item's own row (%v): %s", err, out)
	}
	return row
}

func TestWhyNamesEveryQuestionATaskWaitsOnWithTitleAndReason(t *testing.T) {
	t.Parallel()
	tasks := map[string]string{"item-d-t0": "landed", "item-d-t1": "in-queue", "item-d-t2": "in-queue", "item-d-t3": "in-queue"}
	row := rollupWhy(t, "item-d-t3", tasks, map[string]string{"OQ-1": "open", "OQ-2": "open"})
	if got := row["waiting_on"].([]any); len(got) != 2 || got[0] != "docs/d.md#OQ-1" || got[1] != "docs/d.md#OQ-2" {
		t.Fatalf("waiting_on must list both questions: %v", got)
	}
	why := row["why"].(string)
	for _, want := range []string{"question-open: waits on docs/d.md#OQ-1", `"title of OQ-1"`, "assumes manual refresh", "docs/d.md#OQ-2"} {
		if !strings.Contains(why, want) {
			t.Fatalf("why lacks %q: %s", want, why)
		}
	}
	if row["mover"] != "owner; answer docs/d.md#OQ-1, docs/d.md#OQ-2" {
		t.Fatalf("mover = %v", row["mover"])
	}
	// Once OQ-1 is answered the list narrows to the one still open.
	row = rollupWhy(t, "item-d-t3", tasks, map[string]string{"OQ-1": "answered", "OQ-2": "open"})
	if got := row["waiting_on"].([]any); len(got) != 1 || got[0] != "docs/d.md#OQ-2" {
		t.Fatalf("waiting_on must narrow: %v", got)
	}
}

func TestWhyRollsAPartlyBuiltDesignUpOnItsDesignItem(t *testing.T) {
	t.Parallel()
	tasks := map[string]string{"item-d-t0": "landed", "item-d-t2": "in-queue", "item-d-t3": "in-queue"}
	row := rollupWhy(t, "item-design-d", tasks, map[string]string{"OQ-1": "open", "OQ-2": "open"})
	if row["reason"] != "question-open" {
		t.Fatalf("reason = %v", row["reason"])
	}
	why := row["why"].(string)
	for _, want := range []string{"partly built (1/3 tasks landed: t0)", "2 waiting on questions (t2 -> OQ-2, t3 -> OQ-1, OQ-2)", "item-d-t2 waits on docs/d.md#OQ-2"} {
		if !strings.Contains(why, want) {
			t.Fatalf("why lacks %q: %s", want, why)
		}
	}
	if got := row["waiting_on"].([]any); len(got) != 3 || got[0] != "item-d-t2 -> docs/d.md#OQ-2" {
		t.Fatalf("waiting_on = %v", got)
	}
	if mover := row["mover"].(string); !strings.HasPrefix(mover, "owner; answer docs/d.md#OQ-2, docs/d.md#OQ-1") {
		t.Fatalf("mover = %q", mover)
	}
	// While an unheld task drains, the design waits on pieces and still shows the roll-up.
	tasks["item-d-t1"] = "in-queue"
	row = rollupWhy(t, "item-design-d", tasks, map[string]string{"OQ-1": "open", "OQ-2": "open"})
	if row["reason"] != "waits-on-pieces" || !strings.Contains(row["why"].(string), "1 draining (t1)") {
		t.Fatalf("waits-on-pieces roll-up: %v / %v", row["reason"], row["why"])
	}
}

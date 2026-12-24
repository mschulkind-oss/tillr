package drain_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// questionGatedDefinition is git-lean with the design-document and design-questions
// prerequisites the question holds need; git-lean itself declares only owner-clean.
func questionGatedDefinition(t *testing.T) definition.Definition {
	t.Helper()
	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Prerequisites = []string{definition.PrerequisiteDesignDocument, definition.PrerequisiteDesignQuestions, definition.PrerequisiteOwnerClean}
	return d
}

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
	setPlannerDefinition(t, storePath, questionGatedDefinition(t))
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

func TestWhyBoundedDefaultKeepsCurrentQuestionMoverAndReason(t *testing.T) {
	root := fixtureRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := `---
stage: DESIGN
---
# D

## Open Questions

1. 💬 **OQ-1: Which bounded path?**

   <!-- vantage: question id=OQ-1 -->
`
	if err := os.WriteFile(filepath.Join(root, "docs/d.md"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	// The bounded path must not fan out into unrelated Markdown while answering either
	// one item or the queue-wide report. A broken symlink makes any full queue read fail.
	if err := os.Symlink("missing.md", filepath.Join(root, "docs/unrelated.md")); err != nil {
		t.Fatal(err)
	}
	storePath := fixture(t, itemRecordWithDoc("item-d", "in-queue", "docs/d.md"))
	setPlannerDefinition(t, storePath, questionGatedDefinition(t))
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, question_id, reason, source) VALUES('item-d', 'docs/d.md#OQ-1', 'docs/d.md', 'OQ-1', 'needs the path', 'plan')`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	code, out := invoke(t, "why", "item-d", "--json", "--store", storePath, "--root", root,
		"--policy", policy(t, "/bin/true"), "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("bounded why exited %d: %s", code, out)
	}
	var row map[string]any
	if err := json.Unmarshal(out, &row); err != nil {
		t.Fatalf("decode bounded why: %v\n%s", err, out)
	}
	if row["reason"] != "question-open" {
		t.Fatalf("reason = %v, want question-open", row["reason"])
	}
	if row["mover"] != "owner; answer docs/d.md#OQ-1" {
		t.Fatalf("mover = %v", row["mover"])
	}
	omitted, ok := row["omitted_details"].([]any)
	if !ok || len(omitted) != 1 || !strings.Contains(omitted[0].(string), "document-sharing prerequisites") {
		t.Fatalf("omitted_details = %#v", row["omitted_details"])
	}

	code, out = invoke(t, "why", "--json", "--store", storePath, "--root", root,
		"--policy", policy(t, "/bin/true"), "--lanes", "lane-1")
	if code != 0 {
		t.Fatalf("bounded queue-wide why exited %d: %s", code, out)
	}
	var report map[string]any
	if err := json.Unmarshal(out, &report); err != nil {
		t.Fatalf("decode queue-wide bounded why: %v\n%s", err, out)
	}
	rows, ok := report["rows"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("queue rows = %#v", report["rows"])
	}
	queueRow := rows[0].(map[string]any)
	if queueRow["reason"] != "question-open" || queueRow["mover"] != "owner; answer docs/d.md#OQ-1" {
		t.Fatalf("queue row lost binding reason/mover: %#v", queueRow)
	}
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

func TestWhyNamesTargetChainExternalBlockerCycleAndMissingTarget(t *testing.T) {
	t.Parallel()
	root := fixtureRepo(t)
	if err := os.MkdirAll(filepath.Join(root, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"docs/design/a.md", "docs/design/b.md", "docs/design/c.md",
		"docs/design/cy1.md", "docs/design/cy2.md", "docs/design/miss.md",
		"docs/design/ready.md", "docs/design/base.md",
	} {
		if err := os.WriteFile(filepath.Join(root, rel), []byte("# "+rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	storePath := fixture(t,
		itemRecordWithDoc("item-blocked", "in-queue", "docs/design/a.md"),
		itemRecordWithDoc("item-ext", "in-queue", "docs/design/c.md"),
		itemRecordWithDoc("item-cycle", "in-queue", "docs/design/cy1.md"),
		itemRecordWithDoc("item-missing", "in-queue", "docs/design/miss.md"),
		itemRecordWithDoc("item-ready", "in-queue", "docs/design/ready.md"),
	)
	setPlannerDefinition(t, storePath, questionGatedDefinition(t))
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, _, err := item.RecordDocumentChangeNotice(tx, item.DocumentChangeNotice{
			DependentDoc:  "docs/design/ready.md",
			DependencyDoc: "docs/design/base.md",
			TrunkSHA:      "abc1234567890",
			OldBlob:       "1111111",
			NewBlob:       "2222222",
			Summary:       "updated section 2",
		}, time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC))
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	idx := indexStub(t,
		map[string]any{
			"path": "docs/design/a.md",
			"questions": []map[string]any{{
				"id":    "OQ-1",
				"state": "blocked",
				"title": "A question",
				"blockedOn": []map[string]any{{
					"kind":     "target",
					"raw":      "./b.md#OQ-2",
					"target":   "docs/design/b.md",
					"fragment": "OQ-2",
				}},
			}},
		},
		map[string]any{
			"path": "docs/design/b.md",
			"questions": []map[string]any{{
				"id":    "OQ-2",
				"state": "blocked",
				"title": "B question",
				"blockedOn": []map[string]any{{
					"kind": "external",
					"name": "owner-ready-to-run-a-round",
				}},
			}},
		},
		map[string]any{
			"path": "docs/design/c.md",
			"questions": []map[string]any{{
				"id":    "OQ-3",
				"state": "blocked",
				"title": "C question",
				"blockedOn": []map[string]any{{
					"kind": "external",
					"name": "owner-taking-out-of-icebox",
				}},
			}},
		},
		map[string]any{
			"path": "docs/design/cy1.md",
			"questions": []map[string]any{{
				"id":    "OQ-C1",
				"state": "blocked",
				"title": "Cycle 1",
				"blockedOn": []map[string]any{{
					"kind":     "target",
					"raw":      "./cy2.md#OQ-C2",
					"target":   "docs/design/cy2.md",
					"fragment": "OQ-C2",
				}},
			}},
		},
		map[string]any{
			"path": "docs/design/cy2.md",
			"questions": []map[string]any{{
				"id":    "OQ-C2",
				"state": "blocked",
				"title": "Cycle 2",
				"blockedOn": []map[string]any{{
					"kind":     "target",
					"raw":      "./cy1.md#OQ-C1",
					"target":   "docs/design/cy1.md",
					"fragment": "OQ-C1",
				}},
			}},
		},
		map[string]any{
			"path": "docs/design/miss.md",
			"dependsOn": []map[string]any{{
				"raw":      "./absent.md#OQ-9",
				"target":   "docs/design/absent.md",
				"fragment": "OQ-9",
			}},
		},
		map[string]any{
			"path": "docs/design/ready.md",
		},
	)

	pol := policy(t, "/bin/true")
	code, jsonOut := invoke(t, "why", "--json", "--store", storePath, "--root", root, "--questions-cmd", idx, "--policy", pol, "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why --json exited %d: %s", code, jsonOut)
	}
	var ans struct {
		Rows []struct {
			ItemID            string           `json:"item_id"`
			Reason            string           `json:"reason"`
			Class             string           `json:"class"`
			Why               string           `json:"why"`
			Mover             string           `json:"mover"`
			CyclePath         []string         `json:"cycle_path"`
			MissingTarget     string           `json:"missing_target"`
			BlockedOn         []map[string]any `json:"blocked_on"`
			DependencyNotices []map[string]any `json:"dependency_notices"`
		} `json:"rows"`
		DependencyNotices []map[string]any `json:"dependency_notices"`
	}
	if err := json.Unmarshal(jsonOut, &ans); err != nil {
		t.Fatalf("decode why --json: %v\n%s", err, jsonOut)
	}
	byID := map[string]int{}
	for i, r := range ans.Rows {
		byID[r.ItemID] = i
	}

	rBlocked := ans.Rows[byID["item-blocked"]]
	if rBlocked.Reason != "question-blocked" {
		t.Fatalf("item-blocked reason = %q, want question-blocked", rBlocked.Reason)
	}
	if want := `docs/design/a.md#OQ-1 blocked on docs/design/b.md#OQ-2 ("B question") -> external: "owner-ready-to-run-a-round"`; !strings.Contains(rBlocked.Why, want) {
		t.Fatalf("item-blocked why = %q, want %q", rBlocked.Why, want)
	}
	if want := `owner; satisfy "owner-ready-to-run-a-round" and answer docs/design/b.md#OQ-2`; rBlocked.Mover != want {
		t.Fatalf("item-blocked mover = %q, want %q", rBlocked.Mover, want)
	}
	if len(rBlocked.BlockedOn) != 1 || rBlocked.BlockedOn[0]["kind"] != "target" {
		t.Fatalf("item-blocked blocked_on = %+v", rBlocked.BlockedOn)
	}

	rExt := ans.Rows[byID["item-ext"]]
	if rExt.Reason != "question-blocked-external" {
		t.Fatalf("item-ext reason = %q, want question-blocked-external", rExt.Reason)
	}
	if want := `docs/design/c.md#OQ-3 blocked on external "owner-taking-out-of-icebox"`; !strings.Contains(rExt.Why, want) {
		t.Fatalf("item-ext why = %q, want %q", rExt.Why, want)
	}
	if want := `owner; satisfy "owner-taking-out-of-icebox" and answer docs/design/c.md#OQ-3`; rExt.Mover != want {
		t.Fatalf("item-ext mover = %q, want %q", rExt.Mover, want)
	}

	rCycle := ans.Rows[byID["item-cycle"]]
	if rCycle.Reason != "dependency-cycle" {
		t.Fatalf("item-cycle reason = %q, want dependency-cycle", rCycle.Reason)
	}
	if want := "cycle: docs/design/cy1.md#OQ-C1 -> docs/design/cy2.md#OQ-C2 -> docs/design/cy1.md#OQ-C1"; !strings.Contains(rCycle.Why, want) {
		t.Fatalf("item-cycle why = %q, want %q", rCycle.Why, want)
	}
	if want := "owner; break question dependency cycle"; rCycle.Mover != want {
		t.Fatalf("item-cycle mover = %q, want %q", rCycle.Mover, want)
	}
	if len(rCycle.CyclePath) != 3 {
		t.Fatalf("item-cycle cycle_path = %v", rCycle.CyclePath)
	}

	rMiss := ans.Rows[byID["item-missing"]]
	if rMiss.Reason != "dependency-target-missing" {
		t.Fatalf("item-missing reason = %q, want dependency-target-missing", rMiss.Reason)
	}
	if want := "docs/design/miss.md references missing docs/design/absent.md#OQ-9"; !strings.Contains(rMiss.Why, want) {
		t.Fatalf("item-missing why = %q, want %q", rMiss.Why, want)
	}
	if want := "designer; fix broken reference in docs/design/miss.md"; rMiss.Mover != want {
		t.Fatalf("item-missing mover = %q, want %q", rMiss.Mover, want)
	}
	if rMiss.MissingTarget != "docs/design/absent.md#OQ-9" {
		t.Fatalf("item-missing missing_target = %q", rMiss.MissingTarget)
	}

	rReady := ans.Rows[byID["item-ready"]]
	if rReady.Class != "ready" && rReady.Class != "moving" {
		t.Fatalf("item-ready class = %q, want ready/moving (notices must not hold)", rReady.Class)
	}
	if len(rReady.DependencyNotices) != 1 || rReady.DependencyNotices[0]["dependency_doc"] != "docs/design/base.md" {
		t.Fatalf("item-ready dependency_notices = %+v", rReady.DependencyNotices)
	}
	if len(ans.DependencyNotices) != 1 {
		t.Fatalf("top-level dependency_notices = %+v", ans.DependencyNotices)
	}

	// Plain output must render the exact why/mover strings and the advisory notice line.
	code, plainOut := invoke(t, "why", "--store", storePath, "--root", root, "--questions-cmd", idx, "--policy", pol, "--lanes", "lane-1,lane-2")
	if code != 0 {
		t.Fatalf("why plain exited %d: %s", code, plainOut)
	}
	plain := string(plainOut)
	for _, want := range []string{
		`docs/design/a.md#OQ-1 blocked on docs/design/b.md#OQ-2 ("B question") -> external: "owner-ready-to-run-a-round"`,
		`docs/design/c.md#OQ-3 blocked on external "owner-taking-out-of-icebox"`,
		`cycle: docs/design/cy1.md#OQ-C1 -> docs/design/cy2.md#OQ-C2 -> docs/design/cy1.md#OQ-C1`,
		`docs/design/miss.md references missing docs/design/absent.md#OQ-9`,
		`notice: dependency docs/design/base.md changed at abc1234`,
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("plain why output missing %q:\n%s", want, plain)
		}
	}
}

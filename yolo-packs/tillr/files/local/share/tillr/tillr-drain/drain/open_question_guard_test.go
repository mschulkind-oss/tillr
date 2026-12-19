package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const guardIndex = `printf '%s\n' '{"index":{"documents":[{"path":"docs/d.md","stage":"DESIGN","questions":[{"id":"OQ-1","state":"open","title":"Which store?","leaning":"sqlite"},{"id":"OQ-2","state":"answered","title":"Settled"}]}]}}'`

type guardSource struct {
	doc DocumentQuestions
	err error
}

func (g guardSource) Document(string) (DocumentQuestions, error) { return g.doc, g.err }

func guardStager(f refusalLoopFixture, src QuestionSource) *LaneStager {
	return &LaneStager{Root: f.root, Store: f.storePath, Questions: func(context.Context) QuestionSource { return src }}
}

func guardItem(id, doc string) stagedItem {
	r := refusalStagedItem(id)
	r.DesignDoc = doc
	return r
}

func TestWorkerBriefListsOpenQuestionsOfItsDesign(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	open := guardSource{doc: DocumentQuestions{Present: true, Questions: []Question{{ID: "OQ-1", State: "open", Title: "Which store?", Leaning: "sqlite"}, {ID: "OQ-2", State: QuestionAnswered, Title: "Settled"}}}}
	got, err := guardStager(f, open).openQuestionsSection(context.Background(), guardItem("item-a", "docs/d.md"), StageSpec{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Open questions in `docs/d.md` — do not guess", "`OQ-1` — Which store?", "sqlite", "stop with `OBSTACLE: owner`"} {
		if !strings.Contains(got, want) {
			t.Errorf("brief lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "OQ-2") {
		t.Errorf("answered question listed:\n%s", got)
	}
}

func TestWorkerBriefListsTheItemsRecordedProseQuestions(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_question_waits(item_id, ref_key, doc_path, heading_slug, quoted_question, section_sha256, source) VALUES('item-a','docs/d.md#open-points','docs/d.md','open-points','Should it page?','x','plan')`)
		return err
	})
	src := guardSource{doc: DocumentQuestions{Present: true}}
	got, err := guardStager(f, src).openQuestionsSection(context.Background(), guardItem("item-a", "docs/d.md"), StageSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "`open-points`") || !strings.Contains(got, "Should it page?") {
		t.Fatalf("prose question missing:\n%s", got)
	}
}

func TestWorkerBriefOmitsOrDisclosesTheSection(t *testing.T) {
	f, _ := passFixture(t, "item-a")
	none := guardSource{doc: DocumentQuestions{Present: true, Questions: []Question{{ID: "OQ-2", State: QuestionAnswered}}}}
	for name, c := range map[string]struct {
		src  QuestionSource
		item stagedItem
		spec StageSpec
		want string
	}{
		"nothing open":     {none, guardItem("item-a", "docs/d.md"), StageSpec{}, ""},
		"no design doc":    {none, guardItem("item-a", ""), StageSpec{}, ""},
		"design plan run":  {guardSource{doc: DocumentQuestions{Present: true, Questions: []Question{{ID: "OQ-1", State: "open"}}}}, guardItem("item-design-d", "docs/d.md"), StageSpec{}, ""},
		"no source wired":  {nil, guardItem("item-a", "docs/d.md"), StageSpec{}, ""},
		"unreadable index": {guardSource{err: errors.New("no index")}, guardItem("item-a", "docs/d.md"), StageSpec{}, "could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			st := &LaneStager{Root: f.root, Store: f.storePath}
			if c.src != nil {
				st = guardStager(f, c.src)
			}
			got, err := st.openQuestionsSection(context.Background(), c.item, c.spec)
			if err != nil {
				t.Fatal(err)
			}
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Fatalf("got %q, want substring %q", got, c.want)
			}
		})
	}
}

// ownerObstacleFixture is item-a naming docs/d.md, whose index reports OQ-1 open and OQ-2
// answered, with a loop that reads that index.
func ownerObstacleFixture(t *testing.T) (refusalLoopFixture, *Loop, Decision) {
	t.Helper()
	f, l := passFixture(t, "item-a")
	installQuestionGatedDefinition(t, f)
	if err := os.MkdirAll(filepath.Join(f.root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "docs/d.md"), "# D\n")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc='docs/d.md' WHERE item_id='item-a'`)
		return err
	})
	l.cfg.QuestionsCmd = []string{"sh", "-c", guardIndex}
	return f, l, Decision{ItemID: "item-a", RunRequest: &run.Request{RunID: "run-a"}}
}

func workerObstacleRows(t *testing.T, f refusalLoopFixture) (refs []string, sources []string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT ref_key, source FROM item_question_waits WHERE item_id='item-a' ORDER BY ref_key`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k, s string
			if err := rows.Scan(&k, &s); err != nil {
				return err
			}
			refs, sources = append(refs, k), append(sources, s)
		}
		return rows.Err()
	})
	return refs, sources
}

func TestOwnerObstacleCitingAnOpenQuestionHoldsOnThatQuestion(t *testing.T) {
	f, l, d := ownerObstacleFixture(t)
	report := "OBSTACLE: owner\nQUESTION: docs/d.md#OQ-1 — the criterion assumes the store choice\nRESULT: blocked\n"
	if err := l.reportedBlock(context.Background(), d, report); err != nil {
		t.Fatal(err)
	}
	refs, sources := workerObstacleRows(t, f)
	if len(refs) != 1 || refs[0] != "docs/d.md#OQ-1" || sources[0] != item.WorkerObstacleSource {
		t.Fatalf("rows = %v %v", refs, sources)
	}
	if c, ok := conflictOf(t, f, "item-a"); ok {
		t.Fatalf("a design-seat conflict was raised: %+v", c)
	}
	if got := itemStateOf(t, f.storePath, "item-a"); got != StateInQueue {
		t.Fatalf("state = %s, want the item left for the planner to hold", got)
	}
	var d2 Decision
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == "item-a" {
			d2 = p.decision
		}
	}
	if d2.Action != ActionHold || d2.Reason != ReasonQuestionOpen || len(d2.QuestionRefs) != 1 || d2.QuestionRefs[0] != "docs/d.md#OQ-1" {
		t.Fatalf("decision = %+v", d2)
	}
}

func TestOwnerObstacleNotCitingAnOpenQuestionKeepsTheOrdinaryPath(t *testing.T) {
	for name, question := range map[string]string{
		"free prose":       "Which store should this use?",
		"answered":         "docs/d.md#OQ-2 — already ruled",
		"unknown question": "docs/d.md#OQ-9 — not in the design",
		"other document":   "docs/other.md#OQ-1 — wrong design",
	} {
		t.Run(name, func(t *testing.T) {
			f, l, d := ownerObstacleFixture(t)
			if err := l.reportedBlock(context.Background(), d, "OBSTACLE: owner\nQUESTION: "+question+"\nRESULT: blocked\n"); err != nil {
				t.Fatal(err)
			}
			if refs, _ := workerObstacleRows(t, f); len(refs) != 0 {
				t.Fatalf("a wait was written: %v", refs)
			}
			if _, ok := conflictOf(t, f, "item-a"); !ok {
				t.Fatal("the ordinary owner-obstacle path recorded no conflict")
			}
		})
	}
}

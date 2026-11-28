package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr/vantage"
)

type rollupQuestions map[string]vantage.DocumentQuestions

func (q rollupQuestions) Document(path string) (vantage.DocumentQuestions, error) {
	return q[path], nil
}

const rollupDesign = "docs/design/gaps.md"

func rollupFixture() ([]storeItem, map[string][]questionWait, rollupQuestions) {
	mk := func(id, state string) storeItem { return storeItem{ItemID: id, State: state, DesignDoc: rollupDesign} }
	items := []storeItem{
		mk("item-design-design-gaps", "blocked"),
		mk("item-gaps-t1", "landed"), mk("item-gaps-t2", "landed"), mk("item-gaps-t3", "running"),
		mk("item-gaps-t4", "blocked"), mk("item-gaps-t5", "blocked"),
	}
	ref := func(id, reason string) questionWait {
		return questionWait{Key: rollupDesign + "#" + id, DocPath: rollupDesign, QuestionID: id, Reason: reason}
	}
	waits := map[string][]questionWait{
		"item-gaps-t3": nil,
		"item-gaps-t4": {ref("OQ-2", "needs the hook decision")},
		"item-gaps-t5": {ref("OQ-1", "")},
	}
	src := rollupQuestions{rollupDesign: {Present: true, Questions: []vantage.Question{
		{ID: "OQ-1", State: vantage.QuestionAnswered, Title: "OQ-1: answered already"},
		{ID: "OQ-2", State: "open", Title: "OQ-2: Should a charter gain a release-run hook?"},
	}}}
	return items, waits, src
}

func TestRollupsNameExactlyTheOpenQuestionsATaskWaitsOn(t *testing.T) {
	items, waits, src := rollupFixture()
	got := buildQuestionRollups(items, waits, src)
	qs := got.tasks["item-gaps-t4"]
	if len(qs) != 1 || qs[0].Ref != rollupDesign+"#OQ-2" || qs[0].Title != "Should a charter gain a release-run hook?" || qs[0].Reason != "needs the hook decision" {
		t.Fatalf("t4 questions = %+v", qs)
	}
	if _, held := got.tasks["item-gaps-t5"]; held {
		t.Fatalf("t5 waits only on an answered question and must not be held: %+v", got.tasks)
	}
	roll := got.designs[rollupDesign]
	want := "2/5 landed, 2 draining (t3, t5), 1 waiting on questions (t4 -> OQ-2)"
	if roll.Summary() != want {
		t.Fatalf("summary = %q, want %q", roll.Summary(), want)
	}
}

func TestRollupWithAnUnreadableIndexKeepsTheHold(t *testing.T) {
	items, waits, _ := rollupFixture()
	got := buildQuestionRollups(items, waits, nil)
	if len(got.tasks["item-gaps-t4"]) != 1 || len(got.tasks["item-gaps-t5"]) != 1 {
		t.Fatalf("unknown must not read as answered: %+v", got.tasks)
	}
}

func TestWaitingRowsCarryTheTaskQuestionsAndTheParentRollup(t *testing.T) {
	items, waits, src := rollupFixture()
	rollups := buildQuestionRollups(items, waits, src)
	rows := []waitingRow{
		{ItemID: "item-design-design-gaps", Class: "waits on work", Why: "waits-on-pieces"},
		{ItemID: "item-gaps-t4", Class: "needs you", Why: "question-open: OQ-1: the wrong first question", Mover: "owner; answer " + rollupDesign + "#OQ-1"},
	}
	decorateWaitingRollups(rows, rollups)
	decorateWaitingRollups(rows, rollups) // idempotent
	if !strings.HasPrefix(rows[0].Why, "waits-on-pieces: 2/5 landed, 2 draining (t3, t5), 1 waiting on questions (t4 -> OQ-2)") || rows[0].Rollup == nil || strings.Count(rows[0].Why, "landed") != 1 {
		t.Fatalf("parent row = %+v", rows[0])
	}
	if rows[1].Mover != "owner; answer "+rollupDesign+"#OQ-2" || !strings.Contains(rows[1].Why, rollupDesign+`#OQ-2 ("Should a charter gain a release-run hook?")`) || len(rows[1].QuestionRefs) != 1 {
		t.Fatalf("task row = %+v", rows[1])
	}
	// Once only question-held tasks remain, the parent rests on question-open and names every pair.
	for i := range items {
		if items[i].ItemID == "item-gaps-t3" {
			items[i].State = "landed"
		}
	}
	delete(waits, "item-gaps-t5")
	parent := []waitingRow{{ItemID: "item-design-design-gaps", Class: "needs you", Why: "question-open"}}
	decorateWaitingRollups(parent, buildQuestionRollups(items, waits, src))
	if !strings.Contains(parent[0].Why, "partly built (") || !strings.Contains(parent[0].Why, "t4 -> OQ-2") || parent[0].Mover != "owner; answer "+rollupDesign+"#OQ-2" {
		t.Fatalf("question-open parent = %+v", parent[0])
	}
}

func TestStatusItemsCarryRollupsAndText(t *testing.T) {
	items, waits, src := rollupFixture()
	d := &storeDomain{items: items, waits: waits}
	recs := []itemRecord{{ItemID: "item-design-design-gaps", DesignDoc: rollupDesign}, {ItemID: "item-gaps-t4", DesignDoc: rollupDesign}}
	d.decorateQuestionRollups(src, &recs[0], &recs[1])
	if recs[0].Rollup == nil || recs[0].Rollup.Waiting != 1 || len(recs[1].QuestionRefs) != 1 {
		t.Fatalf("records = %+v", recs)
	}
	text := statusText(statusPayload{Items: recs})
	if !strings.Contains(text, "partly built: 2/5 landed") || !strings.Contains(text, "waits on: "+rollupDesign+"#OQ-2") {
		t.Fatalf("status text:\n%s", text)
	}
}

func TestByRoadmapListsEntriesInOrderWithTheirWaitingTasks(t *testing.T) {
	items, waits, src := rollupFixture()
	entries := buildRoadmap([]string{"docs/design/other.md", rollupDesign}, buildQuestionRollups(items, waits, src))
	var out bytes.Buffer
	if err := printRoadmap(&out, entries); err != nil {
		t.Fatal(err)
	}
	want := "1. docs/design/other.md  [not planned]\n" +
		"2. " + rollupDesign + "  [partly built: 2/5 landed, 2 draining, 1 waiting]\n" +
		"    - item-gaps-t4  waits on " + rollupDesign + "#OQ-2 (\"Should a charter gain a release-run hook?\")\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
	if entries[1].Position != 2 || entries[1].Status != "partly built" || len(entries[1].Waiting) != 1 {
		t.Fatalf("entry = %+v", entries[1])
	}
}

func TestRoadmapDesignOrderFollowsSpineLinksAndSkipsTheIcebox(t *testing.T) {
	doc := func(p, c string) docshare.Document { return docshare.Document{Path: p, Content: []byte(c)} }
	docs := []docshare.Document{
		doc("docs/design/alpha.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/design/alpha-plan.md", "---\nstage: DECIDED\n---\n"),
		doc("docs/design/beta.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/design/shelf.md", "---\nstage: DESIGN\n---\n"),
		doc("docs/tillr/roadmap.md", "# Roadmap\n\n1. [Beta](../design/beta.md)\n2. [Alpha](../design/alpha.md) and [plan](../design/alpha-plan.md)\n3. [Beta again](../design/beta.md#x)\n\n## Icebox\n\n- [Shelf](../design/shelf.md)\n"),
	}
	got := roadmapDesignOrder(docs, nil)
	if len(got) != 2 || got[0] != "docs/design/beta.md" || got[1] != "docs/design/alpha.md" {
		t.Fatalf("order = %v", got)
	}
}

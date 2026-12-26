package main

import (
	"net/http"
	"testing"

	"github.com/mschulkind-oss/tillr/graphstore"
)

const gsSchema = `CREATE TABLE gs_items(item_id TEXT PRIMARY KEY,revision INTEGER NOT NULL,definition TEXT NOT NULL,graph TEXT NOT NULL);
CREATE TABLE gs_revisions(item_id TEXT NOT NULL,revision INTEGER NOT NULL,seq INTEGER NOT NULL,definition TEXT NOT NULL,graph TEXT NOT NULL,PRIMARY KEY(item_id,revision));`

// lifeFixtureGraph: plan -> {w1,w2} -> join -> judge, with w1 resumed by w1b, a fog gate
// added by a rule, one exception on w2, and an unanswered owner question.
const lifeFixtureGraph = `{"item_id":"item-seed-06","revision":2,"nodes":{
"plan":{"id":"plan","kind":"work","seat":"plan","state":"done","ending":{"cause":"done","next_actor":"drain"}},
"w1":{"id":"w1","kind":"work","seat":"build","write":true,"state":"done","claim":{"by":"drain","lane":"lane-a","chosen":{"seat":"build","backend":"claude","model":"m1"}},"notes":[{"kind":"segment"},{"kind":"segment"}],"ending":{"cause":"done"}},
"w1b":{"id":"w1b","kind":"resume","state":"fixed","claim":{"by":"drain","chosen":{"backend":"claude"}}},
"w2":{"id":"w2","kind":"work","seat":"build","write":true,"state":"done","notes":[{"kind":"exception","text":"lease lost once"}],"children":["c1"],"ending":{"cause":"done"}},
"c1":{"id":"c1","kind":"hoisted-child","dispatched":true,"state":"done"},
"j":{"id":"j","kind":"join"},
"g":{"id":"g","kind":"gate-run","rule":"row-8"},
"q":{"id":"q","kind":"owner-question"}},
"edges":[{"type":"after","from":"plan","to":"w1"},{"type":"after","from":"plan","to":"w2"},{"type":"resumes","from":"w1","to":"w1b"},{"type":"after","from":"w1b","to":"j"},{"type":"after","from":"w2","to":"j"},{"type":"after","from":"j","to":"g"},{"type":"within","from":"w2","to":"c1"}]}`

func seedLife(h *serveHarness) {
	h.exec(gsSchema)
	rev1 := `{"item_id":"item-seed-06","revision":1,"nodes":{"plan":{"id":"plan","kind":"work","state":"done"}}}`
	h.exec(`INSERT INTO gs_items VALUES('item-seed-06',2,'{"title":"branch title","by":"plan","trunk":{"title":"trunk title"}}','` + lifeFixtureGraph + `')`)
	h.exec(`INSERT INTO gs_revisions VALUES('item-seed-06',1,1,'{}','` + rev1 + `'),('item-seed-06',2,5,'{}','` + lifeFixtureGraph + `')`)
}

func TestItemLifeRendersCausalGraph(t *testing.T) {
	h := newServeHarness(t)
	seedLife(h)
	status, body, raw := h.get("/api/v1/items/item-seed-06")
	if status != http.StatusOK {
		t.Fatalf("%d: %s", status, raw)
	}
	life := body["data"].(map[string]any)["life"].(map[string]any)
	if life["source"] != "graphstore" || life["exception_count"] != float64(1) {
		t.Fatalf("life: %v", life)
	}
	nodes := map[string]map[string]any{}
	for _, n := range life["nodes"].([]any) {
		m := n.(map[string]any)
		nodes[m["id"].(string)] = m
	}
	if nodes["w1"]["layer"] != float64(1) || nodes["w2"]["layer"] != float64(1) || nodes["j"]["layer"] != float64(3) {
		t.Fatalf("layers: %v", life["layers"])
	}
	if nodes["w1"]["chain"] != nodes["w1b"]["chain"] || nodes["w1"]["chain"] == float64(-1) || nodes["w2"]["chain"] != float64(-1) {
		t.Fatalf("chains: %v", life["chains"])
	}
	join := life["joins"].([]any)[0].(map[string]any)
	if join["id"] != "j" || len(join["branches"].([]any)) != 2 {
		t.Fatalf("join: %v", join)
	}
	if g := nodes["g"]; g["fog"] != true || g["rule"] != "row-8" {
		t.Fatalf("fog: %v", g)
	}
	if w1 := nodes["w1"]; w1["segments"] != float64(2) || w1["claim"].(map[string]any)["model"] != "m1" {
		t.Fatalf("execution record: %v", w1)
	}
	if ex := nodes["w2"]["exceptions"].([]any); len(ex) != 1 || ex[0] != "lease lost once" {
		t.Fatalf("exceptions: %v", nodes["w2"])
	}
	if ch := nodes["w2"]["children"].([]any)[0].(map[string]any); ch["origin"] != "dispatched" {
		t.Fatalf("child: %v", ch)
	}
	def := life["definition"].(map[string]any)
	if def["differs"] != true || def["by"] != "plan" || def["trunk"].(map[string]any)["title"] != "trunk title" {
		t.Fatalf("definition: %v", def)
	}
	revs := life["revisions"].([]any)
	last := revs[1].(map[string]any)
	if len(revs) != 2 || last["rules"].(map[string]any)["g"] != "row-8" || len(last["added"].([]any)) != 7 {
		t.Fatalf("revisions: %v", revs)
	}
	waits := life["waits"].([]any)
	if len(waits) == 0 || waits[0].(map[string]any)["mover"] != "owner" {
		t.Fatalf("waits: %v", waits)
	}
}

func TestItemLifeMarksUnknownChildrenButRendersObservedWithinChildren(t *testing.T) {
	parent := graphstore.NodeID("parent")
	observedParent := graphstore.NodeID("observed-parent")
	child := graphstore.NodeID("child")
	g := graphstore.Graph{
		ItemID: "item-seed-06", Revision: 1,
		Nodes: map[graphstore.NodeID]graphstore.Node{
			parent:         {ID: parent, Kind: graphstore.KindWork},
			observedParent: {ID: observedParent, Kind: graphstore.KindWork, Children: []graphstore.NodeID{child}},
			child:          {ID: child, Kind: graphstore.KindHoistedChild, State: graphstore.StateDone},
		},
		Edges: []graphstore.Edge{{Type: graphstore.EdgeWithin, From: observedParent, To: child}},
	}
	in := lifeInput{
		Executions: map[string][]itemNodeExecution{
			"parent":          {{RunID: "run-no-child-report"}},
			"observed-parent": {{RunID: "run-observed"}},
		},
		ChildrenRecorded: map[string]bool{},
	}
	life := buildItemLife(graphstore.ItemView{ItemID: "item-seed-06", Graph: g}, nil, nil, in)
	nodes := map[string]lifeNode{}
	for _, n := range life.Nodes {
		nodes[n.ID] = n
	}
	if !nodes["parent"].ChildrenUnknown {
		t.Fatalf("agent node without child reporting must say children are unknown: %+v", nodes["parent"])
	}
	if nodes["observed-parent"].ChildrenUnknown || len(nodes["observed-parent"].Children) != 1 || nodes["observed-parent"].Children[0].Origin != "observed" {
		t.Fatalf("observed within-edge child must be shown instead of unknown: %+v", nodes["observed-parent"])
	}
	in.ChildrenRecorded["run-no-child-report"] = true
	life = buildItemLife(graphstore.ItemView{ItemID: "item-seed-06", Graph: g}, nil, nil, in)
	for _, n := range life.Nodes {
		if n.ID == "parent" && n.ChildrenUnknown {
			t.Fatalf("recorded empty children must not be presented as unknowable: %+v", n)
		}
	}
}

func TestItemWithoutStoredGraphIsOneNode(t *testing.T) {
	h := newServeHarness(t)
	status, body, raw := h.get("/api/v1/items/item-seed-02")
	if status != http.StatusOK {
		t.Fatalf("%d: %s", status, raw)
	}
	life := body["data"].(map[string]any)["life"].(map[string]any)
	if life["source"] != "single-node" || len(life["nodes"].([]any)) != 1 || len(life["layers"].([]any)) != 1 {
		t.Fatalf("one node expected: %v", life)
	}
}

func TestSnapshotSplitsNeedsYouFromDraining(t *testing.T) {
	h := newServeHarness(t)
	seedLife(h)
	_, body, raw := h.get("/api/v1/snapshot")
	data, _ := body["data"].(map[string]any)
	if data == nil {
		t.Fatalf("snapshot: %s", raw)
	}
	needs, draining := data["needs_you"].([]any), data["draining"].([]any)
	if len(needs) != 1 || needs[0].(map[string]any)["item_id"] != "item-seed-06" {
		t.Fatalf("needs_you: %s", raw)
	}
	for _, d := range draining {
		if d.(map[string]any)["item_id"] == "item-seed-06" {
			t.Fatalf("an item needing the owner is also draining: %s", raw)
		}
	}
	for _, d := range draining {
		if d.(map[string]any)["graph_source"] != "single-node" || d.(map[string]any)["nodes"] != float64(1) {
			t.Fatalf("single-node row: %v", d)
		}
	}
}

func TestDrainingOrderedBySpendDescending(t *testing.T) {
	cost := func(v float64) *float64 { return &v }
	_, draining := splitTopLevel([]lifeListRow{
		{ItemID: "a", CostUSD: cost(1)}, {ItemID: "b"}, {ItemID: "c", CostUSD: cost(9)}, {ItemID: "d", CostUSD: cost(1)},
		{ItemID: "q", CostUSD: cost(50), OpenQuestions: []string{"ask"}},
	})
	var got []string
	for _, r := range draining {
		got = append(got, r.ItemID)
	}
	if len(got) != 4 || got[0] != "c" || got[1] != "a" || got[2] != "d" || got[3] != "b" {
		t.Fatalf("order: %v", got)
	}
}

func TestAnsweredOwnerQuestionDoesNotNeedYou(t *testing.T) {
	g := graphstore.NewGraph("x")
	g.Nodes["q"] = graphstore.Node{ID: "q", Kind: graphstore.KindOwnerQuestion, Ending: &graphstore.Ending{Cause: "answered"}}
	if got := openOwnerQuestions(g); len(got) != 0 {
		t.Fatal(got)
	}
}

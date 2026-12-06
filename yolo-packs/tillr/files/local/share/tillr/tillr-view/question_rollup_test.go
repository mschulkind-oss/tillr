package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/record"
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

func TestWaitingAndQuestionsCarryStructuredBlockersAndNotices(t *testing.T) {
	index := `{"index":{"documents":[` +
		`{"path":"docs/design/a.md","questions":[{"id":"OQ-1","state":"blocked","title":"OQ-1: A question","blockedOn":[{"kind":"target","raw":"./b.md#OQ-2","target":"docs/design/b.md","fragment":"OQ-2"}]}]},` +
		`{"path":"docs/design/b.md","questions":[{"id":"OQ-2","state":"blocked","title":"OQ-2: B question","blockedOn":[{"kind":"external","name":"owner-ready-to-run-a-round"}]}]},` +
		`{"path":"docs/design/cy1.md","questions":[{"id":"OQ-C1","state":"blocked","title":"OQ-C1: Cycle 1","blockedOn":[{"kind":"target","raw":"./cy2.md#OQ-C2","target":"docs/design/cy2.md","fragment":"OQ-C2"}]}]},` +
		`{"path":"docs/design/cy2.md","questions":[{"id":"OQ-C2","state":"blocked","title":"OQ-C2: Cycle 2","blockedOn":[{"kind":"target","raw":"./cy1.md#OQ-C1","target":"docs/design/cy1.md","fragment":"OQ-C1"}]}]},` +
		`{"path":"docs/design/ready.md","questions":[]}` +
		`]}}`
	cmd := stubIndexCommand(t, index)
	h := newServeHarnessWithQuestions(t, "", cmd)

	if err := os.MkdirAll(filepath.Join(h.dir, "docs/design"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"docs/design/a.md", "docs/design/b.md", "docs/design/cy1.md", "docs/design/cy2.md", "docs/design/ready.md"} {
		if err := os.WriteFile(filepath.Join(h.dir, rel), []byte("# "+rel+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pointItemAt(t, h.store, "item-seed-02", "docs/design/a.md")
	pointItemAt(t, h.store, "item-seed-04", "docs/design/cy1.md")
	pointItemAt(t, h.store, "item-seed-06", "docs/design/ready.md")

	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS document_change_notices (
		notice_id TEXT PRIMARY KEY,
		dependent_doc TEXT NOT NULL,
		dependency_doc TEXT NOT NULL,
		trunk_sha TEXT NOT NULL,
		old_blob TEXT NOT NULL,
		new_blob TEXT NOT NULL,
		summary TEXT NOT NULL,
		created_at TEXT NOT NULL,
		delivered_run_id TEXT NOT NULL DEFAULT '',
		acknowledged_at TEXT NOT NULL DEFAULT '',
		UNIQUE (dependent_doc, dependency_doc, new_blob)
	)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO document_change_notices(notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at)
		VALUES ('n-1', 'docs/design/ready.md', 'docs/design/base.md', 'abc1234567890', '1111111', '2222222', 'updated §2', '2026-12-03T05:00:00Z')`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO items(item_id, title, state, rank, design_doc, allowed_paths, updated_at)
		VALUES ('item-cycle-1', 'Cycle item', 'in-queue', 'z', 'docs/design/cy1.md', '["docs/design/*"]', 0)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO dispatches(decision_id, item_id, action, reason, deferred_by, dispatched_at)
		VALUES ('dec-1', 'item-seed-02', 'hold', 'question-blocked', 'docs/design/b.md#OQ-2 -> external:owner-ready-to-run-a-round', 9999999999000),
		       ('dec-2', 'item-cycle-1', 'hold', 'dependency-cycle', 'docs/design/cy1.md#OQ-C1 -> docs/design/cy2.md#OQ-C2 -> docs/design/cy1.md#OQ-C1', 9999999999000)`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	// 1. /api/v1/questions carries structured blocked_on, hold, and dependency_notices.
	status, qBody, qRaw := h.get("/api/v1/questions")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/questions = %d: %s", status, qRaw)
	}
	qData := qBody["data"].(map[string]any)
	qNotices, _ := qData["dependency_notices"].([]any)
	if len(qNotices) != 1 {
		t.Fatalf("/api/v1/questions dependency_notices = %v", qData["dependency_notices"])
	}
	qItems := qData["items"].([]any)
	foundBlocked := false
	for _, entry := range qItems {
		em := entry.(map[string]any)
		if em["item_id"] == "item-seed-02" {
			foundBlocked = true
			if em["hold"] != "question-blocked" {
				t.Fatalf("item-seed-02 hold = %v, want question-blocked", em["hold"])
			}
			qs := em["questions"].([]any)
			q0 := qs[0].(map[string]any)
			bo := q0["blocked_on"].([]any)
			if len(bo) != 1 {
				t.Fatalf("blocked_on = %v", bo)
			}
			b0 := bo[0].(map[string]any)
			if b0["kind"] != "target" || b0["target"] != "docs/design/b.md" || b0["fragment"] != "OQ-2" || b0["display"] != "docs/design/b.md#OQ-2" {
				t.Fatalf("structured blocked_on = %+v", b0)
			}
		}
	}
	if !foundBlocked {
		t.Fatalf("item-seed-02 missing from /api/v1/questions: %s", qRaw)
	}

	// 2. /api/v1/waiting carries structured blocked_on, cycle_path, and dependency_notices.
	status, wBody, wRaw := h.get("/api/v1/waiting")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/waiting = %d: %s", status, wRaw)
	}
	wRows := wBody["data"].([]any)
	var sawWaitingBlocked, sawWaitingCycle, sawWaitingNotice bool
	for _, r := range wRows {
		rm := r.(map[string]any)
		switch rm["item_id"] {
		case "item-seed-02":
			if bo, ok := rm["blocked_on"].([]any); ok && len(bo) == 1 {
				sawWaitingBlocked = true
			}
		case "item-cycle-1":
			if cp, ok := rm["cycle_path"].([]any); ok && len(cp) == 3 {
				sawWaitingCycle = true
			}
		case "item-seed-06":
			if dn, ok := rm["dependency_notices"].([]any); ok && len(dn) == 1 {
				sawWaitingNotice = true
			}
		}
	}
	if !sawWaitingBlocked || !sawWaitingCycle || !sawWaitingNotice {
		t.Fatalf("waiting missing structured fields: blocked=%v cycle=%v notice=%v\n%s", sawWaitingBlocked, sawWaitingCycle, sawWaitingNotice, wRaw)
	}

	// 3. tillr view status carries structured blocked_on and dependency_notices.
	env, code := statusFace([]string{"--store", h.store, "--root", h.dir, "--item", "item-seed-02", "--questions-cmd", strings.Join(cmd, " ")})
	if code != record.ExitOK {
		t.Fatalf("statusFace item-seed-02 exited %d", code)
	}
	var sp statusPayload
	if err := json.Unmarshal(env.Payload, &sp); err != nil {
		t.Fatal(err)
	}
	if len(sp.Questions) != 1 || len(sp.Questions[0].BlockedOn) != 1 || sp.Questions[0].BlockedOn[0].Display != "docs/design/b.md#OQ-2" {
		t.Fatalf("status Questions = %+v", sp.Questions)
	}
	envNotice, code := statusFace([]string{"--store", h.store, "--root", h.dir, "--item", "item-seed-06", "--questions-cmd", strings.Join(cmd, " ")})
	if code != record.ExitOK {
		t.Fatalf("statusFace item-seed-06 exited %d", code)
	}
	var spNotice statusPayload
	if err := json.Unmarshal(envNotice.Payload, &spNotice); err != nil {
		t.Fatal(err)
	}
	if len(spNotice.DependencyNotices) != 1 || spNotice.DependencyNotices[0].DependencyDoc != "docs/design/base.md" {
		t.Fatalf("status DependencyNotices = %+v", spNotice.DependencyNotices)
	}
	if txt := statusText(spNotice); !strings.Contains(txt, "notice: dependency docs/design/base.md changed at abc1234") {
		t.Fatalf("statusText missing notice:\n%s", txt)
	}

	// 4. /api/v1/why (backed by tillr-drain why) carries structured blocked_on, cycle_path, and dependency_notices.
	whyPath := filepath.Join(h.dir, "why.db")
	currentStore(t, whyPath)
	wdb, err := sql.Open("sqlite", "file:"+whyPath)
	if err != nil {
		t.Fatal(err)
	}
	seedItems(t, wdb,
		item.SeedItem{ItemID: "item-seed-02", Title: "Blocked", State: "in-queue", Rank: "a", AllowedPaths: []string{"docs/design/*"}},
		item.SeedItem{ItemID: "item-cycle-1", Title: "Cycle", State: "in-queue", Rank: "b", AllowedPaths: []string{"docs/design/*"}},
		item.SeedItem{ItemID: "item-seed-06", Title: "Ready", State: "in-queue", Rank: "c", AllowedPaths: []string{"docs/design/*"}},
	)
	for id, doc := range map[string]string{
		"item-seed-02": "docs/design/a.md",
		"item-cycle-1": "docs/design/cy1.md",
		"item-seed-06": "docs/design/ready.md",
	} {
		if _, err := wdb.Exec(`UPDATE items SET design_doc = ? WHERE item_id = ?`, doc, id); err != nil {
			wdb.Close()
			t.Fatal(err)
		}
	}
	if _, err := wdb.Exec(`CREATE TABLE IF NOT EXISTS request_words (item_id TEXT PRIMARY KEY, words BLOB NOT NULL, filed_by TEXT NOT NULL DEFAULT '', dedup_key TEXT NOT NULL DEFAULT '')`); err != nil {
		wdb.Close()
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`CREATE TABLE IF NOT EXISTS drain_sessions (session_id TEXT PRIMARY KEY, started_at INTEGER NOT NULL, refreshed_at INTEGER NOT NULL, next_pass_at INTEGER NOT NULL, loop_owner BLOB, lanes TEXT, process_priority TEXT, stop_requested INTEGER, ended_at INTEGER)`); err != nil {
		wdb.Close()
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`CREATE TABLE IF NOT EXISTS document_change_notices (
		notice_id TEXT PRIMARY KEY,
		dependent_doc TEXT NOT NULL,
		dependency_doc TEXT NOT NULL,
		trunk_sha TEXT NOT NULL,
		old_blob TEXT NOT NULL,
		new_blob TEXT NOT NULL,
		summary TEXT NOT NULL,
		created_at TEXT NOT NULL,
		delivered_run_id TEXT NOT NULL DEFAULT '',
		acknowledged_at TEXT NOT NULL DEFAULT '',
		UNIQUE (dependent_doc, dependency_doc, new_blob)
	)`); err != nil {
		wdb.Close()
		t.Fatal(err)
	}
	if _, err := wdb.Exec(`INSERT INTO document_change_notices(notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at)
		VALUES ('n-1', 'docs/design/ready.md', 'docs/design/base.md', 'abc1234567890', '1111111', '2222222', 'updated §2', '2026-12-03T05:00:00Z')`); err != nil {
		wdb.Close()
		t.Fatal(err)
	}
	wdb.Close()

	// The planner is a stub answering with the drain's contracted why-answer shape, rows
	// edited to carry the three structured fields this test reads through /api/v1/why.
	drainBin := contractPlanner(t, h.dir, "full-queue", func(a map[string]any) {
		a["rows"] = []any{
			map[string]any{"place": 1, "item_id": "item-seed-02", "reason": "question-blocked", "why": "question-blocked", "class": "needs you", "where": "queue", "mover": "owner", "since": "current plan", "class_source": "planner", "blocked_on": []any{map[string]any{"kind": "question", "ref": "docs/design/ready.md#OQ-1"}}},
			map[string]any{"place": 2, "item_id": "item-cycle-1", "reason": "dependency-cycle", "why": "dependency-cycle", "class": "waits on work", "where": "queue", "mover": "drain", "since": "current plan", "class_source": "planner", "cycle_path": []any{"item-cycle-1", "item-cycle-2", "item-cycle-1"}},
			map[string]any{"place": 3, "item_id": "item-seed-06", "reason": "blocked", "why": "blocked", "class": "waits on work", "where": "queue", "mover": "drain", "since": "current plan", "class_source": "planner", "dependency_notices": []any{map[string]any{"dependency_doc": "docs/design/base.md"}}},
		}
	})
	srv := newServer(context.Background(), whyPath, "", "", filepath.Join(h.dir, "no-trace"), h.dir, "", cmd)
	srv.plannerFlag = drainBin
	defer srv.close()
	whySrv := httptest.NewServer(srv.routes())
	defer whySrv.Close()
	wh := &serveHarness{t: t, http: whySrv}
	status, whyBody, whyRaw := wh.get("/api/v1/why")
	if status != http.StatusOK {
		t.Fatalf("GET /api/v1/why = %d: %s", status, whyRaw)
	}
	whyData := whyBody["data"].(map[string]any)
	whyRows := whyData["rows"].([]any)
	var sawWhyBlocked, sawWhyCycle, sawWhyNotice bool
	for _, r := range whyRows {
		rm := r.(map[string]any)
		switch rm["item_id"] {
		case "item-seed-02":
			if bo, ok := rm["blocked_on"].([]any); ok && len(bo) == 1 && rm["reason"] == "question-blocked" {
				sawWhyBlocked = true
			}
		case "item-cycle-1":
			if cp, ok := rm["cycle_path"].([]any); ok && len(cp) == 3 && rm["reason"] == "dependency-cycle" {
				sawWhyCycle = true
			}
		case "item-seed-06":
			if dn, ok := rm["dependency_notices"].([]any); ok && len(dn) == 1 {
				sawWhyNotice = true
			}
		}
	}
	if !sawWhyBlocked || !sawWhyCycle || !sawWhyNotice {
		t.Fatalf("/api/v1/why missing structured fields: blocked=%v cycle=%v notice=%v\n%s", sawWhyBlocked, sawWhyCycle, sawWhyNotice, whyRaw)
	}
}

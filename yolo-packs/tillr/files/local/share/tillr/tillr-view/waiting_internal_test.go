package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

// The CLI and API must answer the same moment without modifying any table or
// the database bytes. The fixture breaks both the reason and the action streak.
func TestWaitingCLIAndAPI(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedItems(t, db,
		item.SeedItem{ItemID: "item-closed", Title: "closed", State: "closed", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-resolved", Title: "resolved", State: "resolved-elsewhere", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-unknown", Title: "unknown", State: "in-queue", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-moving", Title: "moving", State: "in-queue", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-land", Title: "landing conflict", State: "in-queue", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-fence", Title: "fence refusal", State: "in-queue", UpdatedAt: 1000},
	)
	statements := []string{
		`UPDATE items SET rank = 'a' WHERE item_id = 'item-seed-02'`,
		`DELETE FROM dispatches`,
		`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at) VALUES
   ('d1','item-seed-02','hold','gate-failed',1000),
   ('d2','item-seed-02','hold','blocked',2000),
   ('d3','item-seed-02','hold','gate-failed',3000),
   ('d4','item-seed-02','dispatch','gate-failed',4000),
   ('d5','item-seed-02','hold','gate-failed',5000),
   ('d6','item-seed-02','hold','gate-failed',6000),
   ('u1','item-unknown','hold','future-reason',7000),
   ('m1','item-moving','dispatch','ready',8000),
   ('l1','item-land','hold','retry-stale',9000),
   ('f1','item-fence','hold','not-ready',9000)`,
		`INSERT INTO runs (run_id,item_id,lane_id,backend,state,started_at,finished_at,artifact_refs,event_seq)
   VALUES ('run-moving','item-moving','lane-b','pi','running',8000,0,'[]',10),
   ('run-unknown','item-unknown','lane-b','pi','finished',8000,8500,'[]',11),
   ('run-land','item-land','lane-b','pi','finished',8000,8500,'[]',12),
   ('run-fence','item-fence','lane-b','pi','finished',8000,8500,'[]',13)`,
		`INSERT INTO events (ts,kind,object_type,object_id,payload) VALUES
   (8500,'gate.verdict','run','run-unknown','{"run_id":"run-unknown","result":"pass"}'),
   (8500,'drain.refusal','run','run-fence','{"run_id":"run-fence","item_id":"item-fence","step":"fence"}')`,
		`CREATE TABLE landings (landing_id TEXT PRIMARY KEY,item_id TEXT NOT NULL,run_id TEXT NOT NULL,result TEXT NOT NULL,event_seq INTEGER NOT NULL)`,
		`INSERT INTO landings VALUES ('landing-1','item-land','run-land','squash-conflict',14)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	beforeCounts := waitingTableCounts(t, db)
	before := storeFingerprint(t, h.store)
	bin := builtViewBinary(t)
	cmd := exec.Command(bin, "waiting", "--history", "--store", h.store, "--json")
	cli, err := cmd.Output()
	if err != nil {
		t.Fatalf("waiting CLI: %v: %s", err, cli)
	}
	var want []map[string]any
	if err := json.Unmarshal(cli, &want); err != nil {
		t.Fatalf("CLI JSON: %v: %s", err, cli)
	}
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("waiting API status %d: %s", status, raw)
	}
	api, _ := json.Marshal(body["data"])
	var got []map[string]any
	if err := json.Unmarshal(api, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("API %s differs from CLI %s", api, cli)
	}
	if len(got) != 6 {
		t.Fatalf("unlanded rows: %s", api)
	}
	if got[0]["item_id"] != "item-seed-02" {
		t.Fatalf("rank order: %s", api)
	}
	byID := map[string]map[string]any{}
	for _, row := range got {
		columns := len(row)
		if _, ok := row["cause_note"]; ok {
			columns-- // a post-run hold without a cause statement says so
		}
		if columns != 10 || row["document"] != "" {
			t.Fatalf("want seven columns plus class_source, waited and an empty document on item rows: %v", row)
		}
		if row["class_source"] != "rule" {
			t.Fatalf("unrecorded class: %v", row)
		}
		byID[row["item_id"].(string)] = row
	}
	for id, fields := range map[string]map[string]any{
		"item-seed-02": {"class": "needs a cause", "where": "gate", "why": "gate-failed", "mover": "drain; inspect the gate verdict; the item's worker repairs the failing check; end cause not recorded", "since": "1970-01-01T00:00:05Z"},
		"item-seed-06": {"since": "no pass yet", "why": "waiter not recorded", "mover": "drain; waiter not recorded"},
		"item-unknown": {"class": "needs a cause", "where": "gate", "why": "future-reason", "mover": "drain; add a history rule for this recorded reason; end cause not recorded"},
		"item-land":    {"where": "land", "why": "retry-stale"},
		"item-fence":   {"where": "fence", "why": "not-ready"},
		"item-moving":  {"class": "moving", "where": "lane", "why": "ready", "mover": "run-moving"},
	} {
		for key, value := range fields {
			if byID[id][key] != value {
				t.Errorf("%s %s = %v, want %v", id, key, byID[id][key], value)
			}
		}
	}
	table, err := exec.Command(bin, "waiting", "--history", "--store", h.store).Output()
	if err != nil {
		t.Fatalf("table: %v: %s", err, table)
	}
	lines := strings.Split(strings.TrimSpace(string(table)), "\n")
	if len(lines) != 11 || !strings.HasPrefix(lines[0], "definition: ") || lines[1] != "spend, last 24h: $0.00 over 0 runs" || lines[2] != "1 of 1 running, 0 of 0 express" || !strings.HasPrefix(lines[3], "summary: owner-waiting ") || strings.Join(strings.Fields(lines[4]), " ") != "# item_id class where why mover since" {
		t.Fatalf("table columns/rows: %s", table)
	}
	if storeFingerprint(t, h.store) != before {
		t.Fatal("waiting changed the store's content")
	}
	if !reflect.DeepEqual(beforeCounts, waitingTableCounts(t, db)) {
		t.Fatal("waiting changed a table's row count")
	}
}

func waitingTableCounts(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	counts := map[string]int{}
	for _, table := range tables {
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM "%s"`, strings.ReplaceAll(table, `"`, `""`))).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts[table] = n
	}
	return counts
}

func TestWaitingMoversAndLeaseOnlyRun(t *testing.T) {
	index := `{"index":{"documents":[{"path":"docs/design.md","questions":[{"id":"OQ-1","state":"open","title":"OQ-1: proceed?"}]}]}}`
	h := newServeHarnessWithQuestions(t, "", stubIndexCommand(t, index))
	if err := os.MkdirAll(filepath.Join(h.dir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.dir, "docs/design.md"), []byte("# Design\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT`)
	h.exec(`UPDATE items SET design_doc = 'docs/design.md' WHERE item_id = 'item-seed-02'`)
	h.exec(`DELETE FROM dispatches`)
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at,deferred_by) VALUES
  ('q','item-seed-02','hold','question-open',1000,NULL),
  ('b','item-seed-06','hold','blocked',1000,NULL)`)
	status, body, raw := h.get("/api/v1/waiting")
	if status != 200 {
		t.Fatalf("status %d: %s", status, raw)
	}
	data := body["data"].([]any)
	if data[0].(map[string]any)["mover"] != "owner; answer docs/design.md#OQ-1; end cause not recorded" || data[1].(map[string]any)["mover"] != "drain; item-seed-02" {
		t.Fatalf("question and blocker movers: %s", raw)
	}
	// A deferred mover is the recorded item, not an invented cause.
	h.exec(`UPDATE dispatches SET reason = 'fork-held', deferred_by = 'item-fork' WHERE decision_id = 'b'`)
	// Running work has no terminal runs row yet: allocation plus lease is enough.
	h.exec(`INSERT INTO lanes (lane_id,state,run_id,leased_until) VALUES ('lane-live','leased','run-live',99999)`)
	h.exec(`INSERT INTO events (ts,kind,payload) VALUES (2000,'run.allocate',
  '{"run_id":"run-live","item_id":"item-seed-02","lane_id":"lane-live","backend":"pi","started_at":"1970-01-01T00:00:02Z"}')`)
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Class != "moving" || rows[0].Mover != "run-live" || rows[0].Why != "question-open" || rows[0].Since != "1970-01-01T00:00:01Z" {
		t.Fatalf("lease-only live run: %+v", rows[0])
	}
	if rows[1].Mover != "drain; item-fork" {
		t.Fatalf("deferred mover: %+v", rows[1])
	}
}

func TestWaitingStreakIsNotTruncated(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`DELETE FROM dispatches`)
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at) VALUES
 ('a','item-seed-02','hold','gate-failed',1000),
 ('b','item-seed-02','hold','blocked',5000),
 ('c','item-seed-02','hold','gate-failed',5000)`)
	// More than any route's page size, spread across more than its default seven
	// days. The same-time b/c interruption uses the stable decision-id tiebreak.
	h.exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x < 1001)
 INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at)
 SELECT printf('tail-%04d',x),'item-seed-02','hold','gate-failed',5000+x*86400000 FROM n`)
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Since != "1970-01-01T00:00:05Z" {
		t.Fatalf("truncated or unbroken streak: %+v", rows[0])
	}
}

func TestWaitingIgnoresExcludedDecisionHistory(t *testing.T) {
	h := newServeHarness(t)
	// The terminal item's history is not part of this answer, even when its old
	// timestamp cannot be decoded. Scoping happens in SQL, not after materializing.
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at)
 VALUES ('terminal-history','item-seed-04','hold','blocked','old-format')`)
	if _, err := readWaiting(context.Background(), h.store, nil); err != nil {
		t.Fatalf("read excluded history: %v", err)
	}
}

func TestWaitingAbsenceAndReadFailures(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`DELETE FROM items`)
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty store must answer []: %v, %v", rows, err)
	}
	h.exec(`DROP TABLE dispatches`)
	h.seed(item.SeedItem{ItemID: "fresh", Title: "fresh", State: "in-queue", UpdatedAt: 1})
	rows, err = readWaiting(context.Background(), h.store, nil)
	if err != nil || len(rows) != 1 || rows[0].Since != "no pass yet" {
		t.Fatalf("no decision table: %v, %v", rows, err)
	}
	h.exec(`ALTER TABLE runs RENAME COLUMN backend TO unreadable_backend`)
	if _, err := readWaiting(context.Background(), h.store, nil); err == nil {
		t.Fatal("malformed run table must refuse, not answer no live runs")
	}
	status, _, raw := h.get("/api/v1/waiting")
	if status != 503 {
		t.Fatalf("unreadable waiting status %d: %s", status, raw)
	}
	if got := waitingRuleFor(`seat-degraded: seat "design" fell back to backend "pi"`).class; got != "ready" {
		t.Fatalf("declared decorated reason: %q", got)
	}
	if got := waitingRuleFor("seat-degraded-new").class; got != "needs a cause" {
		t.Fatalf("unknown similar reason: %q", got)
	}
}

// A replacement loop holds an item on `run-live` while a run from the earlier loop is still
// alive. The row must say what is waited on and name the operator's one option.
func TestWaitingRunLiveNamesTheSurvivingRun(t *testing.T) {
	rule := waitingRuleFor("run-live")
	if rule.class != "waits on work" || rule.where != "lane" {
		t.Fatalf("run-live rule = %+v, want waits on work in the lane", rule)
	}
	for _, want := range []string{"earlier loop", "finish", "tillr drain stop --end-runs"} {
		if !strings.Contains(rule.mover, want) {
			t.Errorf("run-live mover %q does not mention %q", rule.mover, want)
		}
	}
}

func TestWaitingExclusiveRulesNameRunningWork(t *testing.T) {
	for _, reason := range []string{"exclusive-busy", "exclusive-active", "exclusive-waiting"} {
		rule := waitingRuleFor(reason)
		if rule.class != "waits on work" || rule.where != "queue" || rule.mover == "" {
			t.Fatalf("%s rule = %+v, want non-empty queue rule", reason, rule)
		}
	}
	h := newServeHarness(t)
	h.exec(`DELETE FROM dispatches`)
	h.exec(`ALTER TABLE dispatches ADD COLUMN deferred_by TEXT`)
	h.seed(item.SeedItem{ItemID: "item-excl", Title: "solo item", State: "in-queue", UpdatedAt: 1000})
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,deferred_by,dispatched_at) VALUES ('d-excl','item-excl','hold','exclusive-busy','run-active-a1',2000)`)

	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, row := range rows {
		if row.ItemID == "item-excl" {
			found = true
			if row.Class != "waits on work" || row.Why != "exclusive-busy" || !strings.Contains(row.Mover, "run-active-a1") {
				t.Fatalf("item-excl waiting row = %+v, want exclusive-busy naming run-active-a1", row)
			}
		}
	}
	if !found {
		t.Fatalf("item-excl missing from waiting rows: %+v", rows)
	}
}

func TestWaitingClosedBlockerNamesItemAndMover(t *testing.T) {
	h := newServeHarness(t)
	h.exec(`DELETE FROM dispatches`)
	h.seed(
		item.SeedItem{ItemID: "dep-closed", Title: "closed dep", State: "closed", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-unplanned", Title: "unplanned blocked", State: "in-queue", UpdatedAt: 1000, BlockedBy: []string{"dep-closed"}},
	)
	h.exec(`INSERT INTO item_edges (item_id,blocked_by) VALUES ('item-seed-06','dep-closed')`)
	h.exec(`INSERT INTO dispatches (decision_id,item_id,action,reason,dispatched_at) VALUES
  ('b1','item-seed-06','hold','blocked',1000)`)

	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]waitingRow{}
	for _, row := range rows {
		byID[row.ItemID] = row
	}
	for _, id := range []string{"item-seed-06", "item-unplanned"} {
		row, ok := byID[id]
		if !ok {
			t.Fatalf("%s missing from waiting rows: %+v", id, rows)
		}
		if row.Class != "needs you" {
			t.Errorf("%s class = %q, want needs you", id, row.Class)
		}
		if !strings.Contains(row.Why, "dep-closed") || !strings.Contains(row.Why, "closed without landing") {
			t.Errorf("%s why = %q, want dep-closed and closed without landing", id, row.Why)
		}
		if !strings.HasPrefix(row.Mover, "drain;") || !strings.Contains(row.Mover, "remove the dependency or reopen") || !strings.Contains(row.Mover, "dep-closed") {
			t.Errorf("%s mover = %q, want drain; remove the dependency or reopen dep-closed", id, row.Mover)
		}
	}
	if !strings.Contains(byID["item-seed-06"].Why, "item-seed-02") {
		t.Errorf("item-seed-06 why = %q, want open blocker item-seed-02 named too", byID["item-seed-06"].Why)
	}
	states := map[string]string{"dep-closed": "closed", "dep-landed": "landed", "dep-resolved": "resolved-elsewhere"}
	waiting := map[string][]storeEdge{
		"wait-closed": {{ItemID: "wait-closed", BlockedBy: "dep-closed", Kind: edgeKindBlockedBy}},
		"wait-done": {
			{ItemID: "wait-done", BlockedBy: "dep-landed", Kind: edgeKindBlockedBy},
			{ItemID: "wait-done", BlockedBy: "dep-resolved", Kind: edgeKindBlockedBy},
		},
		"wait-after-closed": {{ItemID: "wait-after-closed", BlockedBy: "dep-closed", Kind: edgeKindAfter}},
	}
	if !unmetBlocker(states, waiting, "wait-closed") {
		t.Errorf("unmetBlocker treated closed dependency as met")
	}
	if unmetBlocker(states, waiting, "wait-done") {
		t.Errorf("unmetBlocker treated landed/resolved-elsewhere dependencies as unmet")
	}
	if unmetBlocker(states, waiting, "wait-after-closed") {
		t.Errorf("unmetBlocker treated closed after dependency as unmet")
	}
}

func TestWaitingBlockedWaiterParity(t *testing.T) {
	dir := plannerFixtureDir(t)
	gitRoot(t, dir)
	viewBin, drainBin := viewWithPlanner(t, dir, "obstacle-owner", func(a map[string]any) {
		base := exampleRows(a)[0]
		clone := func(id, class, where, reason, mover string) map[string]any {
			m := make(map[string]any, len(base))
			for k, v := range base {
				m[k] = v
			}
			m["item_id"] = id
			m["class"] = class
			m["where"] = where
			m["reason"] = reason
			m["why"] = reason
			m["mover"] = mover
			return m
		}
		a["rows"] = []any{
			clone("item-wait-owner", "needs you", "queue", "blocked", "operator; blocked"),
			clone("item-wait-design", "waits on work", "queue", "blocked", "drain; blocked"),
			clone("item-wait-item", "waits on work", "queue", "blocked", "drain; blocked"),
		}
	})
	storePath := filepath.Join(dir, "state.db")
	currentStore(t, storePath)
	db, err := sql.Open("sqlite", "file:"+storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedItems(t, db,
		item.SeedItem{ItemID: "item-dep-open", Title: "open dep", State: "in-queue", Rank: "a", AllowedPaths: []string{"tools/a/"}, UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-wait-owner", Title: "owner wait", State: "blocked", Rank: "b", AllowedPaths: []string{}, WaitingOn: &item.WaitingOn{Waiter: "owner", Reason: "owner ruling needed"}, UpdatedAt: 2000},
		item.SeedItem{ItemID: "item-wait-design", Title: "design wait", State: "blocked", Rank: "c", AllowedPaths: []string{}, WaitingOn: &item.WaitingOn{Waiter: "design", Reason: "design answer needed"}, UpdatedAt: 3000},
		item.SeedItem{ItemID: "item-wait-item", Title: "item wait", State: "blocked", Rank: "d", AllowedPaths: []string{}, WaitingOn: &item.WaitingOn{Waiter: "item:item-dep-open", Reason: "waits on item-dep-open"}, UpdatedAt: 4000},
	)
	statements := []string{
		`INSERT INTO lanes(lane_id,state) VALUES ('lane-1','idle')`,
		`INSERT INTO dispatches(decision_id,item_id,action,reason,dispatched_at) VALUES
			('d-owner','item-wait-owner','hold','blocked',2000),
			('d-design','item-wait-design','hold','blocked',3000),
			('d-item','item-wait-item','hold','blocked',4000)`,
		`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
			(1000,'item.record','item','item-dep-open','{"state":"in-queue"}'),
			(2000,'item.record','item','item-wait-owner','{"state":"blocked","waiting_on":{"waiter":"owner","reason":"owner ruling needed"}}'),
			(3000,'item.record','item','item-wait-design','{"state":"blocked","waiting_on":{"waiter":"design","reason":"design answer needed"}}'),
			(4000,'item.record','item','item-wait-item','{"state":"blocked","waiting_on":{"waiter":"item:item-dep-open","reason":"waits on item-dep-open"}}')`,
	}
	for _, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %s: %v", stmt, err)
		}
	}

	srv := newServer(context.Background(), storePath, "", "", filepath.Join(dir, "no-tillr-trace"), dir, "", nil)
	defer srv.close()
	httpServer := httptest.NewServer(srv.routes())
	defer httpServer.Close()

	resp, err := httpServer.Client().Get(httpServer.URL + "/api/v1/waiting")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/v1/waiting status = %d", resp.StatusCode)
	}
	var apiEnv struct {
		Data []waitingRow `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&apiEnv); err != nil {
		t.Fatal(err)
	}

	histOut, err := exec.Command(viewBin, "waiting", "--history", "--store", storePath, "--root", dir, "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("waiting --history: %v: %s", err, histOut)
	}
	var histRows []waitingRow
	if err := json.Unmarshal(histOut, &histRows); err != nil {
		t.Fatalf("history JSON: %v: %s", err, histOut)
	}

	liveOut, err := exec.Command(viewBin, "waiting", "--store", storePath, "--root", dir, "--tillr-drain", drainBin, "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("waiting live: %v: %s", err, liveOut)
	}
	var liveRows []waitingRow
	if err := json.Unmarshal(liveOut, &liveRows); err != nil {
		t.Fatalf("live JSON: %v: %s", err, liveOut)
	}

	indexByID := func(rows []waitingRow) map[string]waitingRow {
		m := make(map[string]waitingRow, len(rows))
		for _, r := range rows {
			m[r.ItemID] = r
		}
		return m
	}
	apiByID := indexByID(apiEnv.Data)
	histByID := indexByID(histRows)
	liveByID := indexByID(liveRows)

	want := map[string]struct {
		class, where, why, mover, source string
	}{
		"item-wait-owner":  {"needs you", "queue", "owner ruling needed", "drain; resolve the recorded hold", "store"},
		"item-wait-design": {"waits on work", "queue", "design answer needed", "design seat; resolve the recorded planning hold", "store"},
		"item-wait-item":   {"waits on work", "queue", "waits on item-dep-open", "drain; item:item-dep-open", "store"},
	}

	for _, id := range []string{"item-wait-owner", "item-wait-design", "item-wait-item"} {
		w := want[id]
		apiRow, ok := apiByID[id]
		if !ok {
			t.Fatalf("%s missing from GET /api/v1/waiting: %+v", id, apiEnv.Data)
		}
		histRow, ok := histByID[id]
		if !ok {
			t.Fatalf("%s missing from tillr view waiting --history: %+v", id, histRows)
		}
		liveRow, ok := liveByID[id]
		if !ok {
			t.Fatalf("%s missing from tillr view waiting: %+v", id, liveRows)
		}
		for _, pair := range []struct {
			name string
			row  waitingRow
		}{
			{"api", apiRow},
			{"cli-history", histRow},
			{"cli-live", liveRow},
		} {
			if pair.row.Class != w.class {
				t.Errorf("%s %s class = %q, want %q", id, pair.name, pair.row.Class, w.class)
			}
			if pair.row.Where != w.where {
				t.Errorf("%s %s where = %q, want %q", id, pair.name, pair.row.Where, w.where)
			}
			if pair.name == "cli-live" {
				assertContractedHold(t, pair.row.Why, pair.row.Class, pair.row.Mover)
				if pair.row.ClassSource != "planner" {
					t.Errorf("%s %s class_source = %q, want planner", id, pair.name, pair.row.ClassSource)
				}
				continue
			}
			if pair.row.Why != w.why {
				t.Errorf("%s %s why = %q, want %q", id, pair.name, pair.row.Why, w.why)
			}
			if pair.row.Mover != w.mover {
				t.Errorf("%s %s mover = %q, want %q", id, pair.name, pair.row.Mover, w.mover)
			}
			if pair.row.ClassSource != w.source {
				t.Errorf("%s %s class_source = %q, want %q", id, pair.name, pair.row.ClassSource, w.source)
			}
		}
	}
}

// Every reason the drain records has a complete display rule; the diagnosis ticket
// reasons are named so a missing row fails here, in the module that renders them.
func TestWaitingEveryDrainReasonHasARule(t *testing.T) {
	for reason, rule := range holdrules.Rules {
		got := waitingRuleFor(reason)
		if got.class == "" || got.where == "" || got.mover == "" || got.class != rule.Class {
			t.Errorf("reason %q renders an incomplete rule %+v", reason, got)
		}
	}
	for _, reason := range []string{"diagnosis-ticket-held", "diagnosis-fleet-suspended"} {
		if _, ok := holdrules.Rules[reason]; !ok {
			t.Errorf("diagnosis reason %q has no rule", reason)
		}
	}
}

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func landingFixture(t *testing.T, h *serveHarness) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE landings (
 landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
 verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
 base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
 trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
 conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0);
 INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES
 (101,1234,'land.landing','item','item-a','{}'),
 (102,1300,'drain.refusal','run','run-a','{"step":"conflict","item_id":"item-a","tick_id":"pass-a","fix_run_id":"run-fix"}'),
 (103,1400,'land.landing','item','item-a','{}'),
 (104,1500,'drain.refusal','run','run-b','{"step":"trunk-already-red","item_id":"item-b","tick_id":"pass-b","fixer_item":"fix-red","red_sha":"red-commit"}'),
 (105,1,'land.landing','item','item-c','{}'),
 (106,1700,'gate.verdict','run','run-c','{"tick_id":"pass-c"}');
 INSERT INTO dispatches(decision_id,item_id,run_id,action,reason,dispatched_at) VALUES
 ('decision-a','item-a','run-a','dispatch','ready',1000),
 ('decision-b','item-b','run-b','dispatch','ready',2000),
 ('decision-c','item-c','run-c','dispatch','ready',3000);
 INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq,conflict_paths) VALUES
 ('landing-a','item-a','run-a','v-a','squash-conflict','base','head','aaa','aaa',101,'["file.go"]'),
 ('landing-fix','item-a','run-fix','v-fix','landed','base','head','aaa','bbb',103,'[]'),
 ('landing-c','item-c','run-c','v-c','landed','base','head','ccc','ddd',105,'[]'),
 ('landing-unknown','item-c','run-unknown','v-u','refused','base','head','ddd','ddd',0,'[]');`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestLandingsHistory(t *testing.T) {
	h := newServeHarness(t)
	landingFixture(t, h)
	status, body, raw := h.get("/api/v1/landings")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	var response struct {
		Data struct {
			Rows []landingRow `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	rows := response.Data.Rows
	if len(rows) != 6 {
		t.Fatalf("rows: %s", raw)
	}
	if rows[0].LandingID != "landing-a" || rows[0].AtMS == nil || *rows[0].AtMS != 1234 || rows[0].FixRunID != "run-fix" || rows[0].PassID != "19700101T000001Z" {
		t.Fatalf("conflict: %+v", rows[0])
	}
	if rows[1].PassID != "19700101T000001Z" {
		t.Fatalf("conflict repair lost its original pass: %+v", rows[1])
	}
	if rows[2].Kind != "acquittal" || rows[2].FixerItem != "fix-red" || rows[2].RedSHA != "red-commit" || rows[2].RunID != "run-b" || *rows[2].AtMS != 1500 {
		t.Fatalf("acquittal: %+v", rows[2])
	}
	if rows[3].Kind != "gap" || rows[3].TrunkBefore != "bbb" || rows[3].TrunkAfter != "ccc" || rows[3].AtMS != nil {
		t.Fatalf("gap: %+v", rows[3])
	}
	if rows[4].PassID != "19700101T000003Z" {
		t.Fatalf("pass: %+v", rows[4])
	}
	if rows[5].AtMS != nil || rows[5].EpistemicState != stateUnobservedSeam {
		t.Fatalf("missing clock: %+v", rows[5])
	}
	if body["snapshot"].(map[string]any)["event_head_seq"] != float64(106) {
		t.Fatal("no transaction cursor")
	}
	status, _, raw = h.get("/api/v1/landings/landing-a")
	if status != http.StatusOK {
		t.Fatalf("detail: %d %s", status, raw)
	}
	var detail struct {
		Data landingRow `json:"data"`
	}
	json.Unmarshal(raw, &detail)
	if detail.Data.ItemID != "item-a" || detail.Data.RunID != "run-a" || detail.Data.PassID != "19700101T000001Z" {
		t.Fatalf("detail: %s", raw)
	}
	status, _, raw = h.get("/api/v1/landings/missing")
	if status != http.StatusNotFound {
		t.Fatalf("missing: %d %s", status, raw)
	}
}

func TestLandingsClockAndGapSeams(t *testing.T) {
	h := newServeHarness(t)
	landingFixture(t, h)
	// Wall-clock skew must not reorder the sequence; and an absent clock must
	// not turn a measured commit mismatch into an apparently continuous trunk.
	h.exec(`UPDATE landings SET trunk_before = 'external-head' WHERE landing_id = 'landing-unknown'`)
	status, _, raw := h.get("/api/v1/landings")
	if status != http.StatusOK {
		t.Fatalf("%d: %s", status, raw)
	}
	var response struct {
		Data struct {
			Rows []landingRow `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	rows := response.Data.Rows
	if len(rows) != 7 || rows[4].LandingID != "landing-c" || *rows[4].AtMS != 1 || rows[5].Kind != "gap" || rows[5].TrunkAfter != "external-head" {
		t.Fatalf("history: %s", raw)
	}
}

func TestLandingInvalidationIncludesRepairEvents(t *testing.T) {
	id := "run-a"
	for _, kind := range []string{"land.landing", "drain.refusal"} {
		resources := eventResources([]event.Event{{Kind: kind, ObjectType: "run", ObjectID: &id}})
		if len(resources) != 2 || resources[0] != "landings" || resources[1] != "runs:run-a" {
			t.Fatalf("%s: %v", kind, resources)
		}
	}
}

func TestLandingsMalformedPathsRefuse(t *testing.T) {
	h := newServeHarness(t)
	landingFixture(t, h)
	h.exec(`UPDATE landings SET conflict_paths = 'broken-json' WHERE landing_id = 'landing-a'`)
	status, _, raw := h.get("/api/v1/landings")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("%d: %s", status, raw)
	}
}

func TestLandingsMissingTableIsNotEmptyHistory(t *testing.T) {
	h := newServeHarness(t)
	status, _, raw := h.get("/api/v1/landings")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status %d: %s", status, raw)
	}
}

// An automatic revert reads as its own row: the reverted landing, the revert that took
// it out (or why it was not possible), and the checks that proved it broke the trunk.
func TestLandingsHistoryShowsAnAutomaticRevert(t *testing.T) {
	h := newServeHarness(t)
	landingFixture(t, h)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES
 (107,1800,'drain.revert','landing','ddd','{"landing":"ddd","item_id":"item-c","run_id":"run-c","tip":"ddd","checks":["unit"],"result":"reverted","revert":"eee"}'),
 (108,1900,'drain.revert','landing','fff','{"landing":"fff","item_id":"item-d","tip":"fff","checks":["unit"],"result":"not-possible","reason":"does not apply cleanly"}')`); err != nil {
		t.Fatal(err)
	}
	status, _, raw := h.get("/api/v1/landings")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}
	var response struct {
		Data struct {
			Rows []landingRow `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	var reverts []landingRow
	for _, row := range response.Data.Rows {
		if row.Kind == "revert" {
			reverts = append(reverts, row)
		}
	}
	if len(reverts) != 2 || reverts[0].Result != "reverted" || reverts[0].RedSHA != "ddd" || reverts[0].TrunkAfter != "eee" || reverts[0].ItemID != "item-c" || len(reverts[0].FailingChecks) != 1 ||
		reverts[1].Result != "not-possible" || reverts[1].Reason != "does not apply cleanly" {
		t.Fatalf("reverts: %+v", reverts)
	}
}

func TestLandingKindAndEarlyLandings(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE landings (
 landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
 verdict_id TEXT NOT NULL, result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '',
 base_sha TEXT NOT NULL, head_sha TEXT NOT NULL, trunk_before TEXT NOT NULL,
 trunk_after TEXT NOT NULL, gated_tree TEXT NOT NULL DEFAULT '', landed_tree TEXT NOT NULL DEFAULT '',
 conflict_paths TEXT NOT NULL DEFAULT '[]', gate_skipped_reason TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL DEFAULT 0, kind TEXT);
 INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq,kind) VALUES
 ('land-early','item-a','run-d','v1','landed','b','h','aaa','bbb',3,'early'),
 ('land-final','item-a','run-f','v2','landed','b','h','bbb','ccc',2,NULL);
 INSERT INTO events(seq,ts,kind,object_type,object_id,payload) VALUES
 (201,10,'drain.early-cut-repair-queued','item','item-a','{"kind":"revert","run_id":"run-d","pulled_paths":["docs/design/a.md"]}'),
 (202,11,'drain.early-cut-repair-cleared','item','item-a','{"item_id":"item-a","repairs":1}'),
 (203,12,'drain.early-cut-repair-queued','item','item-a','{"kind":"conflict","run_id":"run-d","conflict_paths":["x.md"]}');`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	_, _, raw := h.get("/api/v1/landings")
	var response struct {
		Data struct {
			Rows []landingRow `json:"rows"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, row := range response.Data.Rows {
		if row.LandingID != "" {
			kinds[row.LandingID] = row.LandingKind
			if row.Kind != "landing" {
				t.Fatalf("stream entry type changed: %+v", row)
			}
		}
	}
	if kinds["land-early"] != "early" || kinds["land-final"] != "final" {
		t.Fatalf("landing kinds = %v: %s", kinds, raw)
	}

	s, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		landed, err := readLandedCommits(r)
		if err != nil {
			return err
		}
		if landed["item-a"].landingID != "land-final" {
			t.Fatalf("part completion read %+v, want the final landing despite a later early one", landed["item-a"])
		}
		early, repairs, err := readItemEarly(r, "", "item-a")
		if err != nil {
			return err
		}
		if len(early) != 1 || early[0].LandingID != "land-early" || early[0].TrunkAfter != "bbb" || early[0].CutPathsState != "unknown" {
			t.Fatalf("early landings = %+v", early)
		}
		fillCutPaths("repo", early, func(root string, args ...string) (string, int) {
			if root != "repo" || args[len(args)-2] != "aaa" || args[len(args)-1] != "bbb" {
				t.Fatalf("git %s %v", root, args)
			}
			return "docs/design/b.md\ndocs/design/a.md\n", 0
		})
		if early[0].CutPathsState != "observed" || len(early[0].CutPaths) != 2 || early[0].CutPaths[0] != "docs/design/a.md" {
			t.Fatalf("cut paths = %+v", early[0])
		}
		if len(repairs) != 1 || repairs[0].Seq != 203 || repairs[0].Kind != "conflict" || repairs[0].ConflictPaths[0] != "x.md" {
			t.Fatalf("waiting repairs = %+v (only a queued event after the latest cleared one waits)", repairs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// An item whose only landing so far is an early cut has not reached the trunk: the waiting stage
// reads final landings only.
func TestWaitingStageIgnoresEarlyLandings(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
 result TEXT NOT NULL, event_seq INTEGER NOT NULL, kind TEXT);
 INSERT INTO landings VALUES ('land-early','item-a','run-cut','landed',3,'early')`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		stage, err := waitingRecordedStage(r, "item-a", nil)
		if err != nil {
			return err
		}
		if stage == "trunk" {
			t.Fatalf("an early landing reported stage %q", stage)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFinalLandingReadAndStatusText(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
 result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', head_sha TEXT NOT NULL DEFAULT '', trunk_before TEXT NOT NULL DEFAULT '', trunk_after TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL, kind TEXT);
 INSERT INTO landings(landing_id,item_id,run_id,result,trunk_after,event_seq,kind) VALUES ('land-early','item-a','run-cut','landed','bbb',3,'early'),
 ('land-final','item-a','run-b','landed','ccc',4,'final')`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		final, err := readFinalLanding(r, "item-a")
		if err != nil {
			return err
		}
		if final == nil || final.LandingID != "land-final" || final.TrunkAfter != "ccc" {
			t.Fatalf("final landing = %+v", final)
		}
		early, _, err := readItemEarly(r, "", "item-a")
		if err != nil {
			return err
		}
		var b strings.Builder
		writeLandingsText(&b, statusPayload{EarlyLandings: early, FinalLanding: final})
		text := b.String()
		e, f := strings.Index(text, "early landing land-early"), strings.Index(text, "final landing land-final")
		if e < 0 || f < 0 || e > f {
			t.Fatalf("early landing must print above the final landing:\n%s", text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestItemPayloadCarriesEarlyAndFinalLandings(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE landings (landing_id TEXT PRIMARY KEY, item_id TEXT NOT NULL, run_id TEXT NOT NULL,
 result TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', head_sha TEXT NOT NULL DEFAULT '', trunk_before TEXT NOT NULL DEFAULT '',
 trunk_after TEXT NOT NULL DEFAULT '', event_seq INTEGER NOT NULL, kind TEXT);
 INSERT INTO landings(landing_id,item_id,run_id,result,trunk_after,event_seq,kind) VALUES
 ('land-early','item-seed-06','run-cut','landed','bbb',3,'early'),
 ('land-final','item-seed-06','run-b','landed','ccc',4,'final')`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	status, body, raw := h.get("/api/v1/items/item-seed-06")
	if status != 200 {
		t.Fatalf("status %d: %s", status, raw)
	}
	data, _ := body["data"].(map[string]any)
	early, _ := data["early_landings"].([]any)
	final, _ := data["final_landing"].(map[string]any)
	if len(early) != 1 || final["landing_id"] != "land-final" || final["trunk_after"] != "ccc" {
		t.Fatalf("item payload early=%v final=%v", early, final)
	}
}

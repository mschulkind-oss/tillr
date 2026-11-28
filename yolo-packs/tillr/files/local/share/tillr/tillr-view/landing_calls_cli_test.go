package main_test

import (
	"database/sql"
	"encoding/json"
	"testing"

	_ "modernc.org/sqlite"
)

func cliCall(db *sql.DB, t *testing.T, ts int64, kind, id, payload string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'call', ?, ?)`, ts, kind, id, payload); err != nil {
		t.Fatal(err)
	}
}

func TestLandingCallStatusCLI(t *testing.T) {
	path := countsStore(t)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	offer := func(ts int64, id, item string) {
		cliCall(db, t, ts, "call.offered", id, `{"item_id":"`+item+`","tool":"land"}`)
	}
	offer(6000, "a1", "item-a")
	cliCall(db, t, 6100, "call.landed", "a1", `{"commit":"m"}`)
	offer(6200, "a2", "item-a")
	cliCall(db, t, 6300, "call.answered", "a2", `{"call_id":"a2","kind":"refused"}`)
	offer(6400, "b1", "item-b")
	cliCall(db, t, 6500, "call.closed", "b1", `{"reason":"withdrawn"}`)
	code, out := runView(t, "status", "--store", path)
	if code != 0 {
		t.Fatalf("status exited %d: %s", code, out)
	}
	var board struct {
		Payload struct {
			Counts struct {
				OpenLandingCalls int `json:"open_landing_calls"`
			} `json:"counts"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &board); err != nil {
		t.Fatal(err)
	}
	if board.Payload.Counts.OpenLandingCalls != 1 {
		t.Fatalf("open_landing_calls = %d; want 1 (a1 landed, proof pending): %s", board.Payload.Counts.OpenLandingCalls, out)
	}
	code, out = runView(t, "status", "--store", path, "--item", "item-a")
	if code != 0 {
		t.Fatalf("subject exited %d: %s", code, out)
	}
	var subject struct {
		Payload struct {
			LandingCalls []struct {
				CallID string `json:"call_id"`
				State  string `json:"state"`
			} `json:"landing_calls"`
			ParkedOnCall bool `json:"parked_on_call"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &subject); err != nil {
		t.Fatal(err)
	}
	p := subject.Payload
	if len(p.LandingCalls) != 2 || p.LandingCalls[0].State != "landed, proof pending" || p.LandingCalls[1].State != "answered" || !p.ParkedOnCall {
		t.Fatalf("subject calls: %s", out)
	}
}

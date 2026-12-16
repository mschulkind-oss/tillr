package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
)

// Planner fallback rows carry raw hold codes; the served rows must carry the
// holdrules plain-English phrase for each code.
func TestPlannerWhyPopulatesHumanPhrase(t *testing.T) {
	h := newServeHarness(t)
	script := filepath.Join(t.TempDir(), "planner")
	writeScript(t, script, `printf '%s' '{"event_head_seq":1,"summary":{"held":{}},"rows":[{"item_id":"item-a","place":1,"why":"settling"},{"item_id":"item-b","place":2,"why":"definition-sync-failed"}]}'`)
	raw, _, err := plannerWhy(context.Background(), plannerProgram{Path: script}, buildStamp{}, h.store, ".", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Rows) != 2 {
		t.Fatalf("rows: %s", raw)
	}
	for i, why := range []string{"settling", "definition-sync-failed"} {
		if holdrules.For(why) == holdrules.Unknown {
			if _, ok := answer.Rows[i]["human_phrase"]; ok {
				t.Fatalf("row %d unrecognized %q carries human_phrase: %s", i, why, answer.Rows[i]["human_phrase"])
			}
			continue
		}
		want, err := json.Marshal(holdrules.For(why).HumanPhrase)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(answer.Rows[i]["human_phrase"]); got != string(want) || got == `""` {
			t.Fatalf("row %d human_phrase = %s, want %s", i, got, want)
		}
	}
}

// Decorated why text must still resolve from the raw reason, unrecognized
// codes must omit human_phrase, and a planner-supplied phrase must survive.
func TestPlannerWhyHumanPhraseResolution(t *testing.T) {
	h := newServeHarness(t)
	script := filepath.Join(t.TempDir(), "planner")
	writeScript(t, script, `printf '%s' '{"event_head_seq":1,"summary":{"held":{}},"rows":[{"item_id":"item-a","place":1,"reason":"agent-limit","why":"agent-limit: 2/2 ordinary agents"},{"item_id":"item-b","place":2,"reason":"filing-read","why":"being read"},{"item_id":"item-c","place":3,"reason":"definition-sync-failed","why":"definition-sync-failed: bad schema"},{"item_id":"item-d","place":4,"reason":"no-such-code","why":"no such thing"},{"item_id":"item-e","place":5,"reason":"settling","why":"settling","human_phrase":"Kept by planner"}]}'`)
	raw, _, err := plannerWhy(context.Background(), plannerProgram{Path: script}, buildStamp{}, h.store, ".", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Rows) != 5 {
		t.Fatalf("rows: %s", raw)
	}
	wantReason := []string{"agent-limit", "filing-read", "definition-sync-failed"}
	for i, reason := range wantReason {
		want, err := json.Marshal(holdrules.For(reason).HumanPhrase)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(answer.Rows[i]["human_phrase"]); got != string(want) {
			t.Fatalf("row %d human_phrase = %s, want %s", i, got, want)
		}
	}
	if _, ok := answer.Rows[3]["human_phrase"]; ok {
		t.Fatalf("unrecognized row carries human_phrase: %s", answer.Rows[3]["human_phrase"])
	}
	if got := string(answer.Rows[4]["human_phrase"]); got != `"Kept by planner"` {
		t.Fatalf("planner phrase overwritten: %s", got)
	}
}

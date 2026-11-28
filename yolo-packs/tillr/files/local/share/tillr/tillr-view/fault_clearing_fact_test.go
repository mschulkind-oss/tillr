package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestItemPageFaultClearingFact(t *testing.T) {
	cases := []struct{ name, extra, want string }{
		{"check-and-commit", `"clear_kind":"check-and-commit","clear_checks":"go-test,lint","clear_commit":"abc123"`, "check-and-commit: go-test,lint green at a commit containing abc123"},
		{"item", `"clear_kind":"item","clear_item":"item-defect-1"`, "item: item-defect-1 landed"},
		{"none", `"clear_kind":"none"`, "none: the cause is not known when raised; the design seat diagnoses it"},
		{"unrecorded", `"x":0`, "no clearing fact is recorded; diagnosis is needed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newServeHarness(t)
			h.exec(fmt.Sprintf(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(3000,'drain.item-fault','item','item-seed-02','{"item_id":"item-seed-02","reason":"gate-failed","detail":"d",%s}')`, c.extra))
			status, body, raw := h.get("/api/v1/items/item-seed-02")
			if status != 200 {
				t.Fatalf("%d %s", status, raw)
			}
			f, _ := body["data"].(map[string]any)["item_fault"].(map[string]any)
			if f == nil || !strings.Contains(fmt.Sprint(f["clearing_fact"]), c.want) {
				t.Fatalf("want %q in %v", c.want, f)
			}
		})
	}
}

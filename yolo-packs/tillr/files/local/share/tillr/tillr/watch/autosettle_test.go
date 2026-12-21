package watch

import (
	"context"
	"testing"
	"time"
)

func TestAutoSettleInvestigatedResolvedOnLanding(t *testing.T) {
	cases := []struct {
		name        string
		investigate bool
		itemState   string
		relation    string
		link        bool
		wantSettled bool
		wantOutcome string
	}{
		{"landed fix-fault", true, "landed", "fix-fault", true, true, "fix-fault"},
		{"landed filed", true, "landed", "filed", true, true, "fix-fault"},
		{"resolved-elsewhere fix-rule", true, "resolved-elsewhere", "fix-rule", true, true, "external-fix"},
		{"closed item", true, "closed", "fix-fault", true, false, ""},
		{"item still queued", true, "in-queue", "fix-fault", true, false, ""},
		{"uninvestigated", false, "landed", "fix-fault", true, false, ""},
		{"no linked item", true, "landed", "", false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			register(t, "watch-test.fact")
			register(t, "watch-test.clear")
			ctx := context.Background()
			now := time.Unix(1700000000, 0)
			s := watchStore(t)
			seedItemsTable(t, s)
			watchSQL(t, s, `INSERT INTO items(item_id, state, event_seq) VALUES ('item-x', ?, 77)`, tc.itemState)
			r := Rule{
				ID: "auto-settle", Scope: "core", Enabled: true, Severity: "warning",
				Reads:    Reads{Events: []string{"watch-test.fact", "watch-test.clear"}},
				When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour, ClearWhen: mustExpr(t, `event.kind == "watch-test.clear"`)},
				Delivery: Delivery{Receiver: "foreground"},
			}
			e := Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
			evaluateLifecycle(t, &e)
			watchFact(t, s, now, `{}`)
			evaluateLifecycle(t, &e)
			var id string
			lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE state='open'`, &id)
			now = now.Add(time.Minute)
			watchFactKind(t, s, now, "watch-test.clear", `{}`)
			evaluateLifecycle(t, &e)
			if tc.investigate {
				if err := e.Investigate(ctx, id, "op", "stale cache key", "seq 2"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.link {
				watchSQL(t, s, `INSERT INTO alert_item_links(alert_id, item_id, relation, linked_at, event_seq) VALUES (?, 'item-x', ?, 1, 1)`, id, tc.relation)
			}
			now = now.Add(time.Minute)
			evaluateLifecycle(t, &e)

			var sst, outcome, by string
			var seq int64
			lifecycleRead(t, s, `SELECT settlement_state, COALESCE(outcome,''), COALESCE(settled_by,''), COALESCE(settled_seq,0) FROM alert_episodes WHERE alert_id='`+id+`'`, &sst, &outcome, &by, &seq)
			var events int
			lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.settled' AND object_id='`+id+`'`, &events)
			if !tc.wantSettled {
				if sst == "settled" || events != 0 {
					t.Fatalf("settled=%q events=%d, want untouched", sst, events)
				}
				return
			}
			if sst != "settled" || outcome != tc.wantOutcome || by != "evaluator" || events != 1 || seq < 77 {
				t.Fatalf("sst=%q outcome=%q by=%q seq=%d events=%d", sst, outcome, by, seq, events)
			}
			// A second pass appends nothing more.
			evaluateLifecycle(t, &e)
			lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE kind='watch.alert.settled' AND object_id='`+id+`'`, &events)
			if events != 1 {
				t.Fatalf("events after second pass = %d", events)
			}
		})
	}
}

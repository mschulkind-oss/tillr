package watch

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestEvalCacheBoundsWindowlessLookbackAndEvictsExpired(t *testing.T) {
	register(t, "watch-test.bounded", "watch-test.bounded-clear")
	ctx := t.Context()
	now := time.Unix(1700000000, 0)
	s := watchStore(t)

	doc := `[[rule]]
id = "windowless-clear"
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.bounded", "watch-test.bounded-clear"]
[rule.when]
group_by = "item_id"
pattern = "predicate_match"
match = 'event.kind == "watch-test.bounded" and event.failed == true'
clear_when = 'event.kind == "watch-test.bounded-clear"'
[rule.guidance]
summary = "{{subject}} failed: {{event.reason}}"
check = ["check {{subject}}"]
do = ["fix {{subject}}"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	rules := watchRules(t, doc)
	if _, err := (&Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}).EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Seed 50 historical events older than defaultWindowlessLookback (7d).
	for i := 0; i < 50; i++ {
		watchEventOfKind(t, s, "watch-test.bounded", now.Add(-10*24*time.Hour), fmt.Sprintf(`{"item_id":"old-%d","failed":false}`, i))
	}
	// Seed 3 in-window events, including 1 matching alert subject.
	watchEventOfKind(t, s, "watch-test.bounded", now.Add(-2*time.Hour), `{"item_id":"recent-1","failed":false}`)
	watchEventOfKind(t, s, "watch-test.bounded", now.Add(-1*time.Hour), `{"item_id":"recent-2","failed":false}`)
	watchEventOfKind(t, s, "watch-test.bounded", now.Add(-30*time.Minute), `{"item_id":"subj-active","failed":true,"reason":"disk-full"}`)

	queriedRows := map[string]int{}
	e := Evaluator{
		Store: s,
		Rules: rules,
		Clock: func() time.Time { return now },
		onEventQuery: func(kind string, _ int64, rows int) {
			queriedRows[kind] += rows
		},
	}

	// Cold pass must load only the 3 in-window events, not the 50 10d-old events.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if got := queriedRows["watch-test.bounded"]; got != 3 {
		t.Fatalf("cold pass loaded %d rows for watch-test.bounded, want 3 (old 10d rows must be excluded)", got)
	}
	if kc := e.cache.kinds["watch-test.bounded"]; kc == nil || len(kc.events) != 3 {
		t.Fatalf("cached events = %d, want 3", len(kc.events))
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 || notices[0].Bundle.Subject != "subj-active" {
		t.Fatalf("pending after cold pass = %+v, err=%v; want 1 alert for subj-active", notices, err)
	}

	// Advance clock past defaultWindowlessLookback (8d): all 3 cached events must
	// be evicted and the backing slice released, while subj-active remains open.
	now = now.Add(8 * 24 * time.Hour)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if kc := e.cache.kinds["watch-test.bounded"]; kc == nil || len(kc.events) != 0 || cap(kc.events) != 0 {
		t.Fatalf("after expiry: len=%d cap=%d, want 0/0", len(kc.events), cap(kc.events))
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 || notices[0].Bundle.Subject != "subj-active" {
		t.Fatalf("active subject lost after lookback eviction: notices=%+v err=%v", notices, err)
	}
	if len(e.cache.activeSeedEvents) != 1 {
		t.Fatalf("activeSeedEvents = %d, want 1 for out-of-window active alert", len(e.cache.activeSeedEvents))
	}

	// Clearing event arrives: alert resolves and activeSeedEvents is pruned.
	watchEventOfKind(t, s, "watch-test.bounded-clear", now, `{"item_id":"subj-active"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err = e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 0 {
		t.Fatalf("pending after clear = %+v, err=%v; want 0", notices, err)
	}
	// Run one more pass after resolution so activeSnap no longer includes the resolved episode.
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.cache.activeSeedEvents) != 0 {
		t.Fatalf("activeSeedEvents after resolve = %d, want 0", len(e.cache.activeSeedEvents))
	}
}

func TestEvalCacheStripsUnreferencedPayloadFields(t *testing.T) {
	register(t, "watch-test.blob")
	ctx := t.Context()
	now := time.Unix(1700000000, 0)
	s := watchStore(t)

	doc := `[[rule]]
id = "blob-rule"
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.blob"]
[rule.when]
group_by = "item_id"
pattern = "predicate_match"
window = "1h"
match = 'event.state == "failed"'
[rule.guidance]
summary = "{{subject}} failed: {{event.reason}}"
check = ["check"]
do = ["do"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	rules := watchRules(t, doc)
	if _, err := (&Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}).EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	bigBlob := strings.Repeat("x", 128*1024)
	payload := fmt.Sprintf(`{"item_id":"item-1","state":"failed","reason":"oom","transcript":%q,"diff":%q}`, bigBlob, bigBlob)
	watchEventOfKind(t, s, "watch-test.blob", now, payload)

	e := Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 || notices[0].Bundle.Guidance.Summary != "item-1 failed: oom" {
		t.Fatalf("pending = %+v, err=%v; want alert with rendered summary", notices, err)
	}
	kc := e.cache.kinds["watch-test.blob"]
	if kc == nil || len(kc.events) != 1 {
		t.Fatalf("cached events = %v, want 1", kc)
	}
	fields := kc.events[0].Fields
	if _, leaked := fields["transcript"]; leaked {
		t.Fatalf("unreferenced field 'transcript' was retained in evalCache")
	}
	if _, leaked := fields["diff"]; leaked {
		t.Fatalf("unreferenced field 'diff' was retained in evalCache")
	}
	if fields["item_id"] != "item-1" || fields["state"] != "failed" || fields["reason"] != "oom" {
		t.Fatalf("referenced fields missing or corrupted: %+v", fields)
	}
}

func TestEvalCacheEvictsExpiredWindowedEventsAndShrinksCapacity(t *testing.T) {
	register(t, "watch-test.burst")
	ctx := t.Context()
	now := time.Unix(1700000000, 0)
	s := watchStore(t)

	doc := `[[rule]]
id = "burst-1h"
scope = "core"
severity = "warning"
[rule.reads]
events = ["watch-test.burst"]
[rule.when]
group_by = "item_id"
pattern = "count_in_window"
threshold = 5000
window = "1h"
[rule.guidance]
summary = "{{subject}} hit {{count}}"
check = ["check"]
do = ["do"]
[rule.delivery]
remediation = "auto-item"
receiver = "foreground"
`
	rules := watchRules(t, doc)
	if _, err := (&Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}).EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	// Insert 1500 events within the 1h window in a single write tx so the test stays fast.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 1500; i++ {
			if _, err := tx.Append(event.Event{
				Kind:    "watch-test.burst",
				At:      now.Add(-30 * time.Minute),
				Payload: []byte(`{"item_id":"item-burst"}`),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	e := Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	kc := e.cache.kinds["watch-test.burst"]
	if kc == nil || len(kc.events) != 1500 {
		t.Fatalf("initial cached events = %d, want 1500", len(kc.events))
	}

	// Advance clock by 2h and add 1 fresh event; all 1500 old events must be evicted
	// and the backing slice capacity must shrink.
	now = now.Add(2 * time.Hour)
	watchEventOfKind(t, s, "watch-test.burst", now, `{"item_id":"item-burst"}`)
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	if len(kc.events) != 1 {
		t.Fatalf("cached events after expiry = %d, want 1", len(kc.events))
	}
	if cap(kc.events) > 64 {
		t.Fatalf("backing slice cap after eviction = %d, want <= 64 (must shrink)", cap(kc.events))
	}
}

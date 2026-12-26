package watch

import (
	"context"
	"testing"
	"time"
)

// A duplicate notice for an episode that is already open, resolved, or settled
// is absorbed by that episode: a watcher restart and a replay add no wake. Only
// a distinct fact after the episode is settled opens one new episode.
func TestDSTBugClass_AlertEpisodeIdentityAcrossResolutionAndRestart(t *testing.T) {
	register(t, "watch-test.fact")
	register(t, "watch-test.clear")
	ctx := context.Background()
	now := time.Unix(1700000000, 0)
	s := watchStore(t)
	seedItemsTable(t, s)
	watchSQL(t, s, `INSERT INTO items(item_id, state, event_seq) VALUES ('item-open', 'in-queue', 0)`)

	r := Rule{
		ID:       "episode-identity",
		Scope:    "core",
		Enabled:  true,
		Severity: "warning",
		Reads:    Reads{Events: []string{"watch-test.fact", "watch-test.clear"}},
		When:     When{Pattern: PredicateMatch, GroupBy: "global", Threshold: 1, Window: time.Hour, ClearWhen: mustExpr(t, `event.kind == "watch-test.clear"`)},
		Delivery: Delivery{Receiver: "foreground"},
	}
	// restart builds a fresh evaluator over the same store, as a watcher restart does.
	restart := func() *Evaluator {
		return &Evaluator{Store: s, Rules: []Rule{r}, Clock: func() time.Time { return now }}
	}
	e := restart()
	evaluateLifecycle(t, e)

	episodes := func() (int64, string) {
		var n int64
		var id string
		lifecycleRead(t, s, `SELECT COUNT(*) FROM alert_episodes WHERE rule_id='episode-identity'`, &n)
		if n > 0 {
			lifecycleRead(t, s, `SELECT alert_id FROM alert_episodes WHERE rule_id='episode-identity' ORDER BY episode_num DESC LIMIT 1`, &id)
		}
		return n, id
	}
	wakes := func(alertID string) int64 {
		var n int64
		lifecycleRead(t, s, `SELECT COUNT(*) FROM events WHERE object_id='`+alertID+`' AND kind IN ('watch.alert.opened','watch.alert.reopened')`, &n)
		return n
	}

	watchFact(t, s, now, `{"n":1}`)
	evaluateLifecycle(t, e)
	count, first := episodes()
	if count != 1 || wakes(first) != 1 {
		t.Fatalf("first notice: episodes=%d wakes=%d, want 1 and 1", count, wakes(first))
	}

	// Duplicate notice replays across a restart while the episode is open add no wake.
	evaluateLifecycle(t, restart())
	evaluateLifecycle(t, restart())
	if _, id := episodes(); id != first || wakes(first) != 1 {
		t.Fatalf("open duplicate replay: alert %s wakes=%d, want %s and 1", id, wakes(first), first)
	}

	// Resolve, then replay the same clear notice after a restart: still one episode, no wake.
	now = now.Add(time.Minute)
	watchFactKind(t, s, now, "watch-test.clear", `{}`)
	evaluateLifecycle(t, restart())
	evaluateLifecycle(t, restart())
	if count, id := episodes(); count != 1 || id != first || wakes(first) != 1 {
		t.Fatalf("resolved duplicate replay: episodes=%d alert %s wakes=%d", count, id, wakes(first))
	}

	// Investigated and settled, the episode is closed for identity purposes.
	if err := restart().Investigate(ctx, first, "op", "transient", "log seq 1"); err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	if err := restart().Settle(ctx, first, SettleOptions{By: "op", Outcome: "fix-fault", ItemID: "item-open"}); err != nil {
		t.Fatalf("Settle: %v", err)
	}

	// A distinct fact after settlement opens exactly one new episode, and its replay after a restart adds nothing.
	now = now.Add(time.Minute)
	watchFact(t, s, now, `{"n":2}`)
	evaluateLifecycle(t, restart())
	evaluateLifecycle(t, restart())
	count, second := episodes()
	if count != 2 || second == first {
		t.Fatalf("distinct run after settlement: episodes=%d second=%s first=%s, want 2 distinct", count, second, first)
	}
	if wakes(second) != 1 || wakes(first) != 1 {
		t.Fatalf("wakes second=%d first=%d, want 1 and 1", wakes(second), wakes(first))
	}
	var episodeNum int64
	lifecycleRead(t, s, `SELECT episode_num FROM alert_episodes WHERE alert_id='`+second+`'`, &episodeNum)
	if episodeNum != 2 {
		t.Fatalf("second episode_num = %d, want 2", episodeNum)
	}
}

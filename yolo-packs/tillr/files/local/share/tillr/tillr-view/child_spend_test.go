package main

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// Both modules classify a parent shell call the same way: a call is a check only when
// every part of it is a document check, a git status/diff/add/commit, or a `cd`.
// tools/tillr-run/extract pins the same table in its own tests.
func TestSearchShellCommandClassification(t *testing.T) {
	for command, want := range map[string]bool{
		"uvx vantage-check docs/design/x.md":                false,
		"git status --short":                                false,
		"cd tools && git diff --stat":                       false,
		"git add -A && git commit -m x":                     false,
		"rg 'foo' tools":                                    true,
		"go test ./...":                                     true,
		"git status && rg foo":                              true,
		"git log --oneline":                                 true,
		"":                                                  false,
		"uvx vantage-check a.md | tail -3":                  true,
		"cd tools/tillr-gate && go run . check docs":        true,
		"tools/gate/repo-gate docs/x.md":                    false,
		"go run -C tools/tillr ./cmd/tillr-docs-check docs": false,
		"just fast-checks":                                  false,
		"just format":                                       false,
		"just pack-sync":                                    false,
		"git hash-object -w x":                              false,
		"just format && rg foo":                             true,
		"git hash-object x && go test ./...":                true,
		"tools/gate/repo-gate && git status":                false,
		"just fast-checks; cd tools && git diff":            false,
		"just pack-sync-extra":                              true,
	} {
		if got := isSearchShellCommand(command); got != want {
			t.Errorf("isSearchShellCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestLiveSpendCountsParentReadAndSearchCallsAndRollsChildren(t *testing.T) {
	stream := `{"type":"turn_end","message":{"usage":{"totalTokens":10,"cost":{"total":0.5}},"content":[{"type":"toolCall","name":"read","arguments":{"path":"a"}},{"type":"toolCall","name":"bash","arguments":{"command":"rg x ."}},{"type":"toolCall","name":"bash","arguments":{"command":"git status"}}]}}
{"type":"message_update","message":{"content":[{"type":"toolCall","name":"read"}]}}
{"type":"turn_end","message":{"usage":{"totalTokens":5},"content":[{"type":"toolCall","name":"read"},{"type":"text","text":"x"}]}}
`
	live := sumLiveSpend(strings.NewReader(stream))
	if live.ParentReadCalls == nil || *live.ParentReadCalls != 2 || live.ParentSearchBashCalls == nil || *live.ParentSearchBashCalls != 1 {
		t.Fatalf("parent calls: %+v", live)
	}
	if live.ChildRuns != nil || live.ChildTokens != nil {
		t.Fatalf("no child is known without a record: %+v", live)
	}
	tokens, cost := int64(7), 0.25
	rolled := live.withChildren([]childSessionView{{Tokens: &tokens, CostUSD: &cost}, {}})
	if *rolled.ChildRuns != 2 || *rolled.ChildTokens != 7 || *rolled.ChildCostUSD != 0.25 {
		t.Fatalf("children: %+v", rolled)
	}
	if *rolled.Tokens != 15 {
		t.Fatalf("the parent's own total is untouched: %+v", rolled)
	}
}

func TestRunSpendRollupsSplitParentAndChildAndTolerateMinimalRuns(t *testing.T) {
	h := newServeHarness(t)
	perfExec(t, h, `DROP TABLE runs`)
	perfExec(t, h, `CREATE TABLE runs(run_id TEXT PRIMARY KEY, usage_tokens INTEGER)`)
	perfExec(t, h, `INSERT INTO runs VALUES('minimal',90)`)
	s, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		got, err := readRunSpendRollups(r, map[string]bool{"minimal": true, "absent": true})
		if err != nil {
			return err
		}
		m := got["minimal"]
		if m == nil || *m.Tokens != 90 || *m.ParentTokens != 90 || m.CostUSD != nil || m.ChildRuns != nil || m.ParentReadCalls != nil {
			t.Fatalf("minimal runs table: %+v", m)
		}
		if got["absent"] != nil {
			t.Fatal("an absent run has no rollup")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunSpendRollupsAndPassSpendCarryChildShares(t *testing.T) {
	h := newServeHarness(t)
	perfExec(t, h, `INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,usage_tokens,usage_cost_usd,child_runs,child_tokens,child_cost_usd,parent_read_calls,parent_search_bash_calls)
 VALUES('split','item-seed-02','lane-1','claude','exited',1,2,1000,2.0,2,300,0.5,4,7)`)
	perfExec(t, h, `CREATE TABLE IF NOT EXISTS drain_pass_spend(pass_id TEXT NOT NULL,run_id TEXT NOT NULL,carried_over INTEGER NOT NULL,settled_loop TEXT NOT NULL DEFAULT '',usage_tokens INTEGER,usage_cost_usd REAL,PRIMARY KEY(pass_id,run_id))`)
	perfExec(t, h, `DELETE FROM drain_pass_spend`)
	perfExec(t, h, `INSERT INTO drain_pass_spend(pass_id,run_id,carried_over,settled_loop,usage_tokens,usage_cost_usd) VALUES('pass-s','split',0,'',1000,2.0),('pass-s','legacy',0,'',50,.01)`)
	s, err := store.OpenRead(context.Background(), h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		got, err := readRunSpendRollups(r, map[string]bool{"split": true})
		if err != nil {
			return err
		}
		v := got["split"]
		if v == nil || *v.ParentTokens != 700 || *v.ParentCostUSD != 1.5 || *v.ChildRuns != 2 || *v.ChildTokens != 300 || *v.ChildCostUSD != 0.5 || *v.ParentReadCalls != 4 || *v.ParentSearchBashCalls != 7 {
			t.Fatalf("rollup: %+v", v)
		}
		started, _, err := readPassSpend(r, []passDecision{{passID: "pass-s"}})
		if err != nil {
			return err
		}
		if started == nil || started.Tokens != 1050 || started.ParentTokens != 750 || started.ChildRuns != 2 || started.ChildTokens != 300 || started.ChildCostUSD != 0.5 || started.ParentReadCalls != 4 || started.ParentSearchBashCalls != 7 {
			t.Fatalf("pass spend: %+v", started)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

package drain

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// rollTrunk makes a linear three-commit trunk in a fresh repository and returns its root
// and the commits oldest first.
func rollTrunk(t *testing.T) (string, []string) {
	t.Helper()
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	var commits []string
	for _, name := range []string{"c0", "c1", "c2"} {
		run("commit", "-q", "--allow-empty", "-m", name)
		commits = append(commits, run("rev-parse", "HEAD"))
	}
	return root, commits
}

func appendRollEvent(tx *store.Tx, kind, object string, payload any) (int64, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	var id *string
	if object != "" {
		id = &object
	}
	if _, err := tx.Append(event.Event{Kind: kind, ObjectType: "landing", ObjectID: id, Payload: body, At: time.Now().UTC()}); err != nil {
		return 0, err
	}
	var seq int64
	err = tx.QueryRow(`SELECT max(seq) FROM events`).Scan(&seq)
	return seq, err
}

func landRollBlocker(tx *store.Tx, blocker, trunkAfter string, seq int64) error {
	_, err := tx.Exec(`INSERT INTO landings (landing_id, item_id, run_id, verdict_id, result, base_sha, head_sha, trunk_before, trunk_after, event_seq) VALUES (?, ?, 'r', 'v', 'landed', ?, ?, ?, ?, ?)`,
		"landing-"+blocker, blocker, trunkAfter, trunkAfter, trunkAfter, trunkAfter, seq)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE items SET state = 'landed' WHERE item_id = ?`, blocker)
	return err
}

// TestFaultWaitingOnLandedBlockerHoldsUntilRolledBuildContainsIt pins the item-fault
// clearing rule: a fault whose blocker landed a commit that needs a binary roll is not
// cleared while the running drain build lags that commit, and clears once it contains it.
func TestFaultWaitingOnLandedBlockerHoldsUntilRolledBuildContainsIt(t *testing.T) {
	type step func(c []string, tx *store.Tx) error
	build := func(rev string) step {
		return func(_ []string, tx *store.Tx) error {
			_, err := appendRollEvent(tx, "drain.build-started", "drain", map[string]any{"role": "drain", "revision": rev})
			return err
		}
	}
	roll := func(tip int) step {
		return func(c []string, tx *store.Tx) error {
			_, err := appendRollEvent(tx, "drain.roll-pending", c[tip], map[string]any{"commit": c[tip]})
			return err
		}
	}
	landing := func(blocker string, at int) step {
		return func(c []string, tx *store.Tx) error {
			seq, err := appendRollEvent(tx, "drain.post-landing-action", c[at], map[string]any{"landing": c[at]})
			if err != nil {
				return err
			}
			return landRollBlocker(tx, blocker, c[at], seq)
		}
	}
	for _, tc := range []struct {
		name  string
		steps func(c []string) []step
		clear bool
	}{
		{"lagging build holds", func(c []string) []step {
			return []step{build(c[0]), landing("item-b", 1), roll(1)}
		}, false},
		{"exact rolled build clears", func(c []string) []step {
			return []step{build(c[0]), landing("item-b", 1), roll(1), build(c[1])}
		}, true},
		{"descendant rolled build clears", func(c []string) []step {
			return []step{build(c[0]), landing("item-b", 1), roll(1), build(c[2])}
		}, true},
		{"active roll from before the landing holds", func(c []string) []step {
			return []step{build(c[0]), roll(1), landing("item-b", 2)}
		}, false},
		{"landing that needs no roll clears", func(c []string) []step {
			return []step{build(c[0]), landing("item-b", 1)}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, commits := rollTrunk(t)
			f, l := passFixture(t, "item-a", "item-b")
			l.cfg.Root = root
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return l.recordItemFaultTx(tx, ItemFault{ItemID: "item-a", Reason: ReasonStageFailed, Detail: "boom", ClearKind: "item", ClearItem: "item-b"})
			})
			for _, s := range tc.steps(commits) {
				fixtureWrite(t, f, func(tx *store.Tx) error { return s(commits, tx) })
			}
			if err := l.clearLandedItemFaults(context.Background()); err != nil {
				t.Fatal(err)
			}
			if held := itemFaultActive(t, f, "item-a"); held == tc.clear {
				t.Fatalf("fault held = %v, want cleared = %v", held, tc.clear)
			}
		})
	}
}

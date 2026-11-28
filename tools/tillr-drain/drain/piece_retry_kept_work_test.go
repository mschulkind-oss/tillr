package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func pieceRetryFixture(t *testing.T) (refusalLoopFixture, *Loop, *scopedWorkflowSteps) {
	t.Helper()
	f, l, old := workflowLoopFixture(t, "")
	steps := &scopedWorkflowSteps{workflowSteps: old, escapeLast: true}
	l.cfg.Steps = steps
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`)
		return err
	})
	raw := `{"name":"scout-then-build","version":1,"stages":[{"id":"one","kind":"agent","seat":"build","access":"write","write_scope":["tools/item-a/one/"]},{"id":"two","kind":"agent","seat":"build","access":"write","write_scope":["tools/item-a/two/"]}],"edges":[{"from_node":"one","to_node":"two"}]}`
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), raw)
	runGit(t, f.root, "add", "config")
	runGit(t, f.root, "commit", "-qm", "writing graph")
	return f, l, steps
}

func passUntil(t *testing.T, l *Loop, n int, done func(*LoopResult) bool) *LoopResult {
	t.Helper()
	result := &LoopResult{}
	for i := 0; i < n; i++ {
		if _, err := l.pass(context.Background(), result); err != nil {
			t.Fatal(err)
		}
		drainOwned(t, l, result)
		if done(result) {
			break
		}
	}
	return result
}

func TestRetriedLastPieceStartsFromKeptPieces(t *testing.T) {
	for _, mode := range []string{"same-base", "moved-base", "item-worktree", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			f, l, steps := pieceRetryFixture(t)
			l.cfg.ItemWorktrees = mode == "item-worktree"
			passUntil(t, l, 8, func(r *LoopResult) bool { return r.Rejected > 0 })
			if len(steps.runs) < 2 || steps.lands != 0 {
				t.Fatalf("setup: runs=%d lands=%d", len(steps.runs), steps.lands)
			}
			first := steps.heads[0]
			refused := steps.runs[len(steps.runs)-1].RunID
			var tip string
			switch mode {
			case "conflict":
				// The trunk wrote the first piece's file another way: the kept work cannot replay.
				if err := os.MkdirAll(filepath.Join(f.root, "tools/item-a/one"), 0o755); err != nil {
					t.Fatal(err)
				}
				tip = conflictTestCommit(t, f.root, "tools/item-a/one/result.txt", "trunk's own\n", "advance trunk")
				steps.firstHead = tip
			case "moved-base", "item-worktree":
				tip = conflictTestCommit(t, f.root, "trunk-only.txt", "later trunk\n", "advance trunk")
				// The replayed candidate is offered against the moved trunk.
				steps.firstHead = tip
			}
			// The authorization row is written directly, as seedRetry does: it was recorded
			// before this change, and must be honored with no further command.
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO retries(retry_id,item_id,supersedes_run_id,requested_by,reason,requested_at) VALUES(?,?,?,?,?,?)`,
					"retry-item-a-"+refused, "item-a", refused, "operator", "scope rule fixed", l.cfg.Now().UnixMilli())
				return err
			})
			steps.escapeLast, steps.retried = false, true
			// A loop started after the retry was recorded picks it up with no further command.
			l = f.loop(t, steps, l.cfg.Stage)
			l.cfg.Lanes = []string{"lane-1"}
			l.cfg.Policy.Seats = map[string]string{"scout": "fixture", "build": "fixture"}
			l.cfg.ItemWorktrees = mode == "item-worktree"
			before := len(steps.runs)
			result := passUntil(t, l, 6, func(r *LoopResult) bool { return r.Landed > 0 })
			if len(steps.runs) <= before {
				t.Fatalf("retry not dispatched: %+v", result)
			}
			if mode == "conflict" {
				// The item goes back to its first step on the moved trunk, never the last
				// piece alone on the bare trunk, and the conflict is recorded with the decision.
				if got := steps.runs[before].RunID; !strings.HasSuffix(got, "-n1") {
					t.Fatalf("conflicting retry dispatched %s, want the workflow's first step", got)
				}
				if steps.bases[before] != tip {
					t.Fatalf("conflicting retry started at %s, want the trunk %s", steps.bases[before], tip)
				}
				var payload string
				fixtureRead(t, f, func(r *store.Reader) error {
					return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, inputRecordedKind, steps.runs[before].RunID).Scan(&payload)
				})
				var d Decision
				if err := json.Unmarshal([]byte(payload), &d); err != nil {
					t.Fatal(err)
				}
				if c := d.RetryCandidate; c == nil || c.Available || len(c.ReplayConflict) != 1 || c.ReplayConflict[0] != "tools/item-a/one/result.txt" || c.ReplayedFrom == "" {
					t.Fatalf("recorded retry candidate %+v, want the replay conflict on the first piece's file", c)
				}
				return
			}
			// The retried piece is the last one, alone, and it starts on the kept pieces.
			if got := steps.runs[before].RunID; !strings.HasSuffix(got, "-n2") {
				t.Fatalf("retry dispatched %s, want the refused second piece", got)
			}
			retryBase := steps.bases[before]
			if err := gitRun(f.root, "cat-file", "-e", retryBase+":tools/item-a/one/result.txt"); err != nil {
				t.Fatalf("retried piece base %s lacks the first piece's change", retryBase)
			}
			if tip == "" {
				if err := gitRun(f.root, "merge-base", "--is-ancestor", first, retryBase); err != nil {
					t.Fatalf("retried piece base %s does not hold the kept first piece %s", retryBase, first)
				}
			} else if err := gitRun(f.root, "merge-base", "--is-ancestor", tip, retryBase); err != nil {
				t.Fatalf("retried piece base %s is not replayed onto the moved trunk %s", retryBase, tip)
			}
			if result.Landed != 1 {
				t.Fatalf("the retried item did not land: %+v", result)
			}
		})
	}
}

func gitRun(dir string, args ...string) error {
	return exec.Command("git", append([]string{"-C", dir}, args...)...).Run()
}

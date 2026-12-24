package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// An item's timeout_ms bounds its own write stage, whatever the stage, policy and drain
// default say, and leaves its evaluator and every other item alone (TILLR-364). The lane
// lease expires on the request's timeout_ms, so the request is what both walls follow.
func TestItemTimeoutOverridesWriteStage(t *testing.T) {
	const threeHours = 3 * 60 * 60 * 1000
	for name, stageTimeout := range map[string]string{
		"stage names no timeout":        "",
		"stage names a shorter timeout": `, "timeout_ms": 900000`,
	} {
		t.Run(name, func(t *testing.T) {
			f, l := passFixture(t, "item-a", "item-b")
			dir := filepath.Join(f.root, "config", "tillr", "workflows")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeForkFile(t, filepath.Join(dir, "bench@v1.json"), `{
  "name": "bench",
  "version": 1,
  "stages": [
    { "id": "work", "kind": "agent", "seat": "build", "access": "write"`+stageTimeout+` },
    { "id": "check", "kind": "agent", "seat": "review", "access": "read_only" }
  ],
  "edges": [ { "from_node": "work", "to_node": "check" } ]
}
`)
			runGit(t, f.root, "add", "config/tillr/workflows/bench@v1.json")
			runGit(t, f.root, "commit", "-m", "add bench workflow")
			l.cfg.Policy.Backends = map[string]Backend{
				"agy": {Adapter: "/path/run-agy", Model: "gemini-flash-low", TimeoutSeconds: 600},
			}
			l.cfg.Policy.DefaultBackend = "agy"
			l.cfg.Policy.Seats = map[string]string{"build": "agy", "review": "agy"}
			l.cfg.DefaultNodeTimeoutMS = DefaultNodeTimeoutMS
			fixtureWrite(t, f, func(tx *store.Tx) error {
				if _, err := tx.Exec(`UPDATE items SET seat = 'build', workflow = 'bench@v1'`); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE items SET timeout_ms = ? WHERE item_id = 'item-a'`, threeHours)
				return err
			})

			seen := map[string]bool{}
			for _, plan := range mustPlan(t, l) {
				d := plan.decision
				if d.RunRequest == nil || d.Workflow == nil {
					t.Fatalf("%s: %s (%s), want a workflow dispatch", d.ItemID, d.Action, d.Reason)
				}
				seen[d.ItemID] = true
				if d.ItemID != "item-a" {
					if d.RunRequest.TimeoutMS >= threeHours {
						t.Errorf("%s took item-a's timeout: %d", d.ItemID, d.RunRequest.TimeoutMS)
					}
					continue
				}
				if d.RunRequest.TimeoutMS != threeHours {
					t.Errorf("item-a timeout_ms = %d, want %d", d.RunRequest.TimeoutMS, threeHours)
				}
				if i := slices.Index(d.RunRequest.Command, "--timeout"); i < 0 || d.RunRequest.Command[i+1] != "10800" {
					t.Errorf("item-a command = %v, want --timeout 10800", d.RunRequest.Command)
				}
				// Later stages, restarts and failovers resolve through the decision.
				for _, stage := range d.Workflow.Stages {
					if stage.TimeoutMS == threeHours {
						t.Errorf("item-a's timeout is stored in the graph's %s stage", stage.ID)
					}
					got := resolveStageTimeoutMS(d.WithItemTimeout(stage), 0, l.cfg.DefaultNodeTimeoutMS)
					want := DefaultNodeTimeoutMS
					if stage.Access == "write" {
						want = threeHours
					}
					if got != want {
						t.Errorf("item-a stage %s resolves %d, want %d", stage.ID, got, want)
					}
				}
			}
			if !seen["item-a"] || !seen["item-b"] {
				t.Fatalf("planned %v, want both items", seen)
			}
		})
	}
}

// A returned item runs its stored graph again but follows its current timeout: 0 restores the
// workflow's own, whether the worker's session resumes or a fresh one starts (TILLR-364).
func TestItemTimeoutChangeReachesReturnedItem(t *testing.T) {
	const threeHours, fourHours = 3 * 60 * 60 * 1000, 4 * 60 * 60 * 1000
	for name, tc := range map[string]struct {
		resume bool
		next   int
	}{
		"cleared with session resume":    {resume: true},
		"cleared without session resume": {},
		"raised with session resume":     {resume: true, next: fourHours},
		"raised without session resume":  {next: fourHours},
	} {
		t.Run(name, func(t *testing.T) {
			f, l, _ := gitLeanCharterFixture(t, "work-then-judge@v1.json")
			declareWorkerResumeFixture(t, l)
			setTimeout := func(ms int) {
				t.Helper()
				fixtureWrite(t, f, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET timeout_ms = ? WHERE item_id = 'item-a'`, ms)
					return err
				})
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET allowed_paths='["candidate.txt"]', body_ref='', seat='build', workflow='work-then-judge@v1' WHERE item_id='item-a'`)
				return err
			})
			own := mustPlan(t, l)[0].decision.RunRequest.TimeoutMS
			setTimeout(threeHours)
			first := mustPlan(t, l)[0]
			if got := first.decision.RunRequest.TimeoutMS; got != threeHours || own == threeHours {
				t.Fatalf("attempt 1 timeout_ms = %d (workflow's own %d), want %d", got, own, threeHours)
			}

			base := runGit(t, f.root, "rev-parse", TrunkRef)
			dir := l.laneDirPath(first.decision.LaneID)
			writeForkFile(t, filepath.Join(dir, SessionIDFile), "11111111-1111-4111-8111-111111111111\n")
			writeForkFile(t, filepath.Join(dir, BaseSHAFile), base+"\n")
			writeForkFile(t, filepath.Join(dir, ItemBaseSHAFile), base+"\n")
			writeForkFile(t, filepath.Join(dir, FenceFile), "candidate.txt\n")
			seedRunRecordFiles(t, f.root, dir, first.decision.RunRequest.RunID, "", base)
			target := l.laneTarget(first.decision.LaneID)
			writeForkFile(t, filepath.Join(target, "candidate.txt"), "first\n")
			runGit(t, target, "add", "candidate.txt")
			runGit(t, target, "commit", "-qm", "first")
			finishRefused(t, f, l, first, RefusalGate, "fixture refusal", "documents", "dead anchor")
			if stop := l.abandon(context.Background(), first.decision.LaneID, first.decision.RunRequest.RunID, runGit(t, target, "rev-parse", "HEAD")); stop != "" {
				t.Fatal(stop)
			}

			if !tc.resume {
				if err := os.Remove(filepath.Join(dir, SessionIDFile)); err != nil {
					t.Fatal(err)
				}
			}
			setTimeout(tc.next)
			d := mustPlan(t, l)[0].decision
			if d.RunRequest == nil || d.RunRequest.NodeID != "work" || d.Returned == nil || d.Returned.WorkerSession == nil || d.Returned.WorkerSession.Workflow == nil {
				t.Fatalf("retry decision = %+v, want the returned work stage with its stored graph", d)
			}
			if d.RunRequest.SessionTurn != tc.resume {
				t.Fatalf("retry session turn = %v, want %v", d.RunRequest.SessionTurn, tc.resume)
			}
			want := own
			if tc.next > 0 {
				want = tc.next
			}
			if got := d.RunRequest.TimeoutMS; got != want {
				t.Fatalf("retry timeout_ms = %d, want %d", got, want)
			}
		})
	}
}

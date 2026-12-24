package drain

import (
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
		"stage names no timeout": "",
		// A dispatched graph stores its resolved timeout, so a stage value must not win.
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
				// Later stages, restarts and failovers resolve from the decision's workflow.
				for _, stage := range d.Workflow.Stages {
					got := resolveStageTimeoutMS(stage, 0, l.cfg.DefaultNodeTimeoutMS)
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

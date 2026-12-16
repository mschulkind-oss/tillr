package run_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A second finish of a run already settled succeeded must not attempt the undeclared
// succeeded -> failed transition: Apply answers with the stored succeeded record and
// writes nothing.
func TestSucceededRunRefinishKeepsStoredRecord(t *testing.T) {
	s, root := leaseFixture(t)
	ctx := context.Background()
	env, err := run.Exec(ctx, s, run.Request{RunID: "run-succeeded", Backend: "fixture", Command: []string{"/bin/true"}, WorkingDir: "."}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes")})
	if err != nil {
		t.Fatal(err)
	}
	var settled map[string]any
	if err := json.Unmarshal(env.Payload, &settled); err != nil {
		t.Fatal(err)
	}
	if settled["state"] != run.StateExited {
		t.Fatalf("fixture run did not settle exited: %v", settled["state"])
	}
	// The later finish says the run failed to start: succeeded -> failed is undeclared.
	later := map[string]any{}
	for k, v := range settled {
		later[k] = v
	}
	later["state"] = run.StateFailedToStart
	later["exit_code"] = nil
	later["end_cause"] = run.EndFailedToStart
	body, _ := json.Marshal(later)
	again := env
	again.Payload = body
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := run.Apply(ctx, tx, again)
		return err
	}); err != nil {
		t.Fatalf("re-finish of a succeeded run was refused: %v", err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var machine, state string
		if err := r.QueryRow(`SELECT machine_state, state FROM runs WHERE run_id = ?`, "run-succeeded").Scan(&machine, &state); err != nil {
			return err
		}
		if machine != run.RunMachineSucceeded || state != run.StateExited {
			t.Fatalf("succeeded run moved: machine=%s state=%s", machine, state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

package run_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestClaudeDeferredLandOfferStopsSubprocessAsNormalDelivery(t *testing.T) {
	s, root := leaseFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	script := `trap 'exit 0' TERM; printf '{"tool":"land","call_id":"call-land"}' > "$YOLO_DURABLE_DIR/landing-offer.json"; sleep 30`
	env, err := run.Exec(ctx, s, run.Request{
		RunID: "run-deferred-land", LaneID: "lane-deferred-land", Backend: "claude-build",
		WorkingDir: ".", Command: []string{"/bin/sh", "-c", script},
	}, run.ExecOptions{LaneRoot: filepath.Join(root, "lanes"), Now: time.Now().UTC()})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	rec := recordOf(t, env)
	if rec.State != run.StateExited || rec.EndCause != run.EndNormalExit || rec.ExitCode == nil || *rec.ExitCode != 4 {
		t.Fatalf("deferred delivery record = %+v, want normal exit code 4", rec)
	}
	offerPath := filepath.Join(root, "lanes", "lane-deferred-land", "scratch", "run-deferred-land", "landing-offer.json")
	if _, err := os.Stat(offerPath); err != nil {
		t.Fatalf("deferred land offer missing after teardown: %v", err)
	}
}

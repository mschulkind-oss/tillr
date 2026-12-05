package drain

import (
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-run/run"
)

// S13 and S14: an orphaned workflow node or parallel reader whose resumable session was
// not confirmed holds as run-lost, naming the failed confirmation, instead of restarting.
func TestOrphanedRunWithUnconfirmedSessionHoldsAsRunLost(t *testing.T) {
	t.Parallel()
	single := Decision{ItemID: "item-a", LaneID: "lane-1", Workflow: &Workflow{}, RunRequest: &run.Request{RunID: "run-item-a-a1-n1"}}
	parallel := single
	parallel.Parallel = []Decision{{ItemID: "item-a", LaneID: "lane-1", RunRequest: &run.Request{RunID: "run-item-a-a1-n2"}}}
	for name, d := range map[string]Decision{"single node (S13)": single, "parallel readers (S14)": parallel} {
		t.Run(name, func(t *testing.T) {
			work := &pendingWork{Decision: d, Orphaned: true, RunLost: "log: the run's log is missing or empty"}
			got, err := pendingDecisionExcept(nil, work, time.Unix(0, 0), nil, nil, nil, nil, 0, "", "", false)
			if err != nil {
				t.Fatal(err)
			}
			if got.Action != ActionHold || !strings.HasPrefix(got.Reason, ReasonRunLost+": log:") || got.WorkflowRestart || got.RunRequest.RunID != d.RunRequest.RunID {
				t.Fatalf("decision = %+v", got)
			}
			if rule := holdrules.For(got.Reason); rule.Class != "waits on work" || !strings.Contains(rule.Mover, "drain") {
				t.Fatalf("rule = %+v", rule)
			}
		})
	}
}

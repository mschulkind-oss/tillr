package drain

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/workflow"
)

func TestPlanForwardsNodeTimeoutToRunAgyCommand(t *testing.T) {
	t.Run("explicit workflow timeout_ms forwards --timeout", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr", "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config", "tillr", "workflows", "single-worker@v1.json"), `{
  "name": "single-worker",
  "version": 1,
  "stages": [
    { "id": "work", "kind": "agent", "seat": "build", "access": "write", "timeout_ms": 900000 }
  ],
  "edges": []
}
`)
		runGit(t, f.root, "add", "config/tillr/workflows/single-worker@v1.json")
		runGit(t, f.root, "commit", "-m", "add single-worker workflow")

		l.cfg.Policy.Backends = map[string]Backend{
			"agy": {Adapter: "/path/run-agy", Model: "gemini-flash-low"},
		}
		l.cfg.Policy.DefaultBackend = "agy"
		l.cfg.Policy.Seats = map[string]string{"build": "agy"}

		plans := mustPlan(t, l)
		if len(plans) != 1 || plans[0].decision.RunRequest == nil {
			t.Fatalf("plans = %+v, want 1 dispatch with RunRequest", plans)
		}
		req := plans[0].decision.RunRequest
		if req.TimeoutMS != 900000 {
			t.Fatalf("TimeoutMS = %d, want 900000", req.TimeoutMS)
		}
		idx := slices.Index(req.Command, "--timeout")
		if idx < 0 || idx+1 >= len(req.Command) || req.Command[idx+1] != "900" {
			t.Fatalf("Command = %v, want --timeout 900", req.Command)
		}
	})

	t.Run("configurable DefaultNodeTimeoutMS applies when stage omits timeout_ms", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr", "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config", "tillr", "workflows", "single-worker@v1.json"), `{
  "name": "single-worker",
  "version": 1,
  "stages": [
    { "id": "work", "kind": "agent", "seat": "build", "access": "write" }
  ],
  "edges": []
}
`)
		runGit(t, f.root, "add", "config/tillr/workflows/single-worker@v1.json")
		runGit(t, f.root, "commit", "-m", "add single-worker workflow without timeout")

		l.cfg.DefaultNodeTimeoutMS = 420000
		l.cfg.Policy.Backends = map[string]Backend{
			"agy": {Adapter: "/path/run-agy", Model: "gemini-flash-low"},
		}
		l.cfg.Policy.DefaultBackend = "agy"
		l.cfg.Policy.Seats = map[string]string{"build": "agy"}

		plans := mustPlan(t, l)
		if len(plans) != 1 || plans[0].decision.RunRequest == nil {
			t.Fatalf("plans = %+v, want 1 dispatch with RunRequest", plans)
		}
		req := plans[0].decision.RunRequest
		if req.TimeoutMS != 420000 {
			t.Fatalf("TimeoutMS = %d, want 420000 (workflow=%q source=%q)", req.TimeoutMS, plans[0].decision.SelectedWorkflow, plans[0].decision.WorkflowSource)
		}
		idx := slices.Index(req.Command, "--timeout")
		if idx < 0 || idx+1 >= len(req.Command) || req.Command[idx+1] != "420" {
			t.Fatalf("Command = %v, want --timeout 420", req.Command)
		}
	})
}

func TestSingleWorkerAndConflictAnswerWorkflowTimeoutDefaults(t *testing.T) {
	t.Parallel()
	root := filepath.Clean(filepath.Join("..", "..", ".."))

	sw, err := workflow.LoadWorkflow(root, "single-worker@v1", nil)
	if err != nil {
		t.Fatalf("load single-worker@v1.json: %v", err)
	}
	if len(sw.Stages) != 1 || sw.Stages[0].TimeoutMS != DefaultNodeTimeoutMS {
		t.Fatalf("single-worker stages = %+v, want work stage timeout_ms=%d", sw.Stages, DefaultNodeTimeoutMS)
	}

	ca, err := workflow.LoadWorkflow(root, "conflict-answer@v1", nil)
	if err != nil {
		t.Fatalf("load conflict-answer@v1.json: %v", err)
	}
	if len(ca.Stages) != 2 || ca.Stages[0].Seat != "design" || ca.Stages[0].TimeoutMS != DefaultNodeTimeoutMS {
		t.Fatalf("conflict-answer answer stage = %+v, want timeout_ms=%d", ca.Stages[0], DefaultNodeTimeoutMS)
	}
	if ca.Stages[1].Seat != "review" || ca.Stages[1].TimeoutMS != 0 {
		t.Fatalf("conflict-answer check stage = %+v, want timeout_ms=0", ca.Stages[1])
	}
}

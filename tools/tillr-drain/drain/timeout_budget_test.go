package drain

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-run/run"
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

func TestBuiltinWorkThenJudgeTimeoutResolution(t *testing.T) {
	isolateExplicitWorkflowInstall(t)
	root := explicitGitLeanRepo(t)

	builtIn, err := workflow.LoadWorkflow(root, "work-then-judge@v1", nil)
	if err != nil {
		t.Fatalf("load built-in work-then-judge@v1: %v", err)
	}
	if len(builtIn.Stages) != 2 {
		t.Fatalf("built-in stages = %+v, want work and judge", builtIn.Stages)
	}
	for _, stage := range builtIn.Stages {
		if stage.TimeoutMS != 0 {
			t.Fatalf("built-in stage %q timeout_ms = %d, want omitted", stage.ID, stage.TimeoutMS)
		}
		if got := resolveStageTimeoutMS(stage, 0, 0); got != DefaultNodeTimeoutMS {
			t.Errorf("stage %q without --default-node-timeout = %d, want %d", stage.ID, got, DefaultNodeTimeoutMS)
		}
		if got := resolveStageTimeoutMS(stage, 0, 4*60*60*1000); got != 4*60*60*1000 {
			t.Errorf("stage %q with --default-node-timeout 4h = %d, want %d", stage.ID, got, 4*60*60*1000)
		}
	}

	workflowsDir := filepath.Join(root, "config", "tillr", "workflows")
	if err := os.MkdirAll(workflowsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	custom := `{
  "name": "custom-timeout",
  "version": 1,
  "stages": [
    { "id": "work", "kind": "agent", "seat": "build", "access": "write", "timeout_ms": 900000 }
  ],
  "edges": []
}`
	writeForkFile(t, filepath.Join(workflowsDir, "custom-timeout@v1.json"), custom)
	customWorkflow, err := workflow.LoadWorkflow(root, "custom-timeout@v1", nil)
	if err != nil {
		t.Fatalf("load custom workflow: %v", err)
	}
	if got := resolveStageTimeoutMS(customWorkflow.Stages[0], 0, 4*60*60*1000); got != 900000 {
		t.Fatalf("custom explicit stage timeout with --default-node-timeout 4h = %d, want 900000", got)
	}
}

func TestSingleWorkerAndConflictAnswerWorkflowTimeoutDefaults(t *testing.T) {
	t.Parallel()
	root := filepath.Clean(filepath.Join("..", "..", ".."))

	sw, err := workflow.LoadWorkflow(root, "single-worker@v1", nil)
	if err != nil {
		t.Fatalf("load single-worker@v1.json: %v", err)
	}
	if len(sw.Stages) != 1 || sw.Stages[0].TimeoutMS != 0 {
		t.Fatalf("single-worker stages = %+v, want omitted work stage timeout_ms", sw.Stages)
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

func TestEvalSeatTimeoutsAreTightenedToDefaultCeiling(t *testing.T) {
	t.Run("plan stage tightens 80m policy timeout to DefaultNodeTimeoutMS", func(t *testing.T) {
		f, l := passFixture(t, "item-a")
		if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr", "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config", "tillr", "workflows", "single-worker@v1.json"), `{
  "name": "single-worker",
  "version": 1,
  "stages": [
    { "id": "plan", "kind": "agent", "seat": "plan", "access": "read_only" }
  ],
  "edges": []
}
`)
		runGit(t, f.root, "add", "config/tillr/workflows/single-worker@v1.json")
		runGit(t, f.root, "commit", "-m", "add plan-only workflow")

		l.cfg.DefaultNodeTimeoutMS = DefaultNodeTimeoutMS
		l.cfg.Policy.Backends = map[string]Backend{
			"agy": {Adapter: "/path/run-agy", Model: "gemini-flash-low", TimeoutSeconds: 4800},
		}
		l.cfg.Policy.DefaultBackend = "agy"
		l.cfg.Policy.Seats = map[string]string{"plan": "agy", "build": "agy"}

		plans := mustPlan(t, l)
		if len(plans) != 1 || plans[0].decision.RunRequest == nil {
			t.Fatalf("plans = %+v, want 1 dispatch with RunRequest", plans)
		}
		req := plans[0].decision.RunRequest
		if req.TimeoutMS != DefaultNodeTimeoutMS {
			t.Fatalf("plan TimeoutMS = %d, want tightened %d", req.TimeoutMS, DefaultNodeTimeoutMS)
		}
		wantSec := strconv.Itoa(DefaultNodeTimeoutMS / 1000)
		idx := slices.Index(req.Command, "--timeout")
		if idx < 0 || idx+1 >= len(req.Command) || req.Command[idx+1] != wantSec {
			t.Fatalf("Command = %v, want --timeout %s", req.Command, wantSec)
		}
	})

	t.Run("implicit review dispatch tightens 80m policy timeout", func(t *testing.T) {
		_, l := passFixture(t, "item-a")
		l.cfg.DefaultNodeTimeoutMS = DefaultNodeTimeoutMS
		l.cfg.Policy.Backends = map[string]Backend{
			"agy": {Adapter: "/path/run-agy", Model: "gemini-flash-low", TimeoutSeconds: 4800},
		}
		l.cfg.Policy.DefaultBackend = "agy"
		l.cfg.Policy.Seats = map[string]string{"review": "agy"}

		got, open, err := l.selectReviewDispatch(context.Background(), run.Request{
			ItemID: "item-a",
			LaneID: "lane-1",
			RunID:  "run-review-1",
			Seat:   "review",
		})
		if err != nil {
			t.Fatalf("selectReviewDispatch: %v", err)
		}
		if !open {
			t.Fatal("selectReviewDispatch returned open=false, want true")
		}
		if got.TimeoutMS != DefaultNodeTimeoutMS {
			t.Fatalf("review TimeoutMS = %d, want tightened %d", got.TimeoutMS, DefaultNodeTimeoutMS)
		}
	})
}

func TestScoutSeatFiniteTimeout(t *testing.T) {
	setupScout := func(t *testing.T, defaultNodeTimeoutMS, backendTimeoutSeconds int) *run.Request {
		t.Helper()
		f, l := passFixture(t, "item-a")
		if err := os.MkdirAll(filepath.Join(f.root, "config", "tillr", "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "config", "tillr", "workflows", "single-worker@v1.json"), `{
  "name": "single-worker",
  "version": 1,
  "stages": [
    { "id": "scout", "kind": "agent", "seat": "scout", "access": "read_only" }
  ],
  "edges": []
}
`)
		runGit(t, f.root, "add", "config/tillr/workflows/single-worker@v1.json")
		runGit(t, f.root, "commit", "-m", "add scout-only workflow")

		l.cfg.DefaultNodeTimeoutMS = defaultNodeTimeoutMS
		l.cfg.Policy.Backends = map[string]Backend{
			"agy": {Adapter: "/path/run-agy", Model: "gemini-flash-low", TimeoutSeconds: backendTimeoutSeconds},
		}
		l.cfg.Policy.DefaultBackend = "agy"
		l.cfg.Policy.Seats = map[string]string{"scout": "agy", "build": "agy"}

		plans := mustPlan(t, l)
		if len(plans) != 1 || plans[0].decision.RunRequest == nil {
			t.Fatalf("plans = %+v, want 1 dispatch with RunRequest", plans)
		}
		return plans[0].decision.RunRequest
	}

	t.Run("scout with zero default and zero policy timeout gets finite default", func(t *testing.T) {
		req := setupScout(t, 0, 0)
		if req.TimeoutMS != DefaultNodeTimeoutMS {
			t.Fatalf("scout TimeoutMS = %d, want finite default %d", req.TimeoutMS, DefaultNodeTimeoutMS)
		}
		wantSec := strconv.Itoa(DefaultNodeTimeoutMS / 1000)
		idx := slices.Index(req.Command, "--timeout")
		if idx < 0 || idx+1 >= len(req.Command) || req.Command[idx+1] != wantSec {
			t.Fatalf("Command = %v, want --timeout %s", req.Command, wantSec)
		}
	})

	t.Run("scout tightens 80m policy timeout to DefaultNodeTimeoutMS", func(t *testing.T) {
		req := setupScout(t, DefaultNodeTimeoutMS, 4800)
		if req.TimeoutMS != DefaultNodeTimeoutMS {
			t.Fatalf("scout TimeoutMS = %d, want tightened %d", req.TimeoutMS, DefaultNodeTimeoutMS)
		}
	})

	t.Run("scout preserves stricter 5m policy timeout", func(t *testing.T) {
		req := setupScout(t, DefaultNodeTimeoutMS, 300)
		if req.TimeoutMS != 300000 {
			t.Fatalf("scout TimeoutMS = %d, want preserved 300000", req.TimeoutMS)
		}
	})
}

func TestWorkerBriefTemplatesForbidTillrGrep(t *testing.T) {
	t.Parallel()
	root := filepath.Clean(filepath.Join("..", "..", ".."))
	for _, rel := range []string{
		filepath.Join("tools", "tillr-run", "backends", "brief-template.md"),
		filepath.Join("config", "tillr", "brief-template.md"),
		filepath.Join("tools", "tillr-run", "backends", "brief-template-non-landing.md"),
	} {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		text := string(raw)
		if !strings.Contains(text, "Never grep, search, or read `.tillr/`") {
			t.Errorf("%s missing explicit .tillr/ grep prohibition", rel)
		}
		if !strings.Contains(text, ".tillr/state.db") || !strings.Contains(text, ".tillr/lanes/") {
			t.Errorf("%s missing concrete .tillr/ path examples", rel)
		}
	}
}

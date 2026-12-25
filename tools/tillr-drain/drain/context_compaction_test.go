package drain

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-run/run"
)

// stubCompactionScout is a read-only ScoutRunner double for drain-level compaction tests.
type stubCompactionScout struct {
	body  string
	err   error
	calls int
}

func (s *stubCompactionScout) RunScout(_ context.Context, _ contextdag.ScoutRequest) (string, error) {
	s.calls++
	return s.body, s.err
}

func TestScoutReportBodyUnwrapsRunReportAndStripsFooter(t *testing.T) {
	raw := "# run report\n\nheader\n---\nthe digest\nRESULT: ok\n"
	if got := scoutReportBody(raw); got != "the digest" {
		t.Fatalf("scoutReportBody = %q, want the digest body", got)
	}
	if got := scoutReportBody("   \n"); got != "" {
		t.Fatalf("empty report = %q, want empty", got)
	}
}

func TestDrainCompactionRequestsSkipsWhenScoutUnmapped(t *testing.T) {
	root := t.TempDir()
	l := &Loop{cfg: LoopConfig{ContextDAG: true, Root: root, LaneRoot: t.TempDir(), Policy: &Policy{Seats: map[string]string{}}}}
	scout := &stubCompactionScout{body: "x"}
	l.cfg.CompactionScout = scout
	l.drainCompactionRequests(context.Background())
	if scout.calls != 0 {
		t.Fatalf("scout calls = %d, want skip when scout seat is unmapped", scout.calls)
	}
}

func TestDrainCompactionRequestsDrainsQueueWithStubbedScout(t *testing.T) {
	root := t.TempDir()
	store := contextdag.NewStore(root)
	params := map[string]string{"topic": "ops"}
	if _, err := store.EnqueueCompaction(contextdag.CompactionRequest{NodeID: "topic-overview", Params: params, ParamsHash: "h", HeadSHA: "deadbeef", Question: "What changed in ops?", MaxBytes: 4096}); err != nil {
		t.Fatal(err)
	}
	scout := &stubCompactionScout{err: errors.New("scout down")}
	l := &Loop{cfg: LoopConfig{ContextDAG: true, Root: root, LaneRoot: t.TempDir(), Policy: &Policy{Seats: map[string]string{"scout": "fixture"}}, CompactionScout: scout}}
	l.drainCompactionRequests(context.Background())
	if scout.calls == 0 {
		t.Fatal("stubbed scout was not invoked for a queued request")
	}
	if pending, _ := store.PendingCompactions(); len(pending) != 0 {
		t.Fatalf("pending = %+v, want the attempted request removed", pending)
	}
}

func TestCompactionStepIsSingleFlight(t *testing.T) {
	l := &Loop{cfg: LoopConfig{ContextDAG: true}}
	l.actors.CompactionActive.Store(true)
	l.startCompactionStep(context.Background())
	if !l.actors.CompactionActive.Load() {
		t.Fatal("startCompactionStep cleared an in-flight guard")
	}
}

type compactionRunnerSteps struct{ stubSteps }

func (compactionRunnerSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	zero := 0
	return run.Record{RunID: req.RunID, LaneID: req.LaneID, ExitCode: &zero}, "", nil
}

func TestCompactionScoutRunnerStagesBespokeBriefAcceptedByRunClaude(t *testing.T) {
	laneRoot := t.TempDir()
	l := &Loop{cfg: LoopConfig{
		LaneRoot: laneRoot,
		Now:      time.Now,
		Steps:    compactionRunnerSteps{},
	}}
	pol := &Policy{
		Backends: map[string]Backend{
			"claude-scout": {Adapter: "run-claude", Model: "claude-haiku"},
		},
	}
	runner := &compactionScoutRunner{loop: l, policy: pol, backend: "claude-scout"}
	_, _ = runner.RunScout(context.Background(), contextdag.ScoutRequest{
		Brief: "# Compaction\n\nSummarize.\n",
	})

	slotDir := filepath.Join(laneRoot, "compaction-scout-1")
	gotKind, err := os.ReadFile(filepath.Join(slotDir, "brief-kind"))
	if err != nil {
		t.Fatalf("read brief-kind: %v", err)
	}
	if string(gotKind) != "bespoke\n" {
		t.Fatalf("brief-kind = %q, want %q", string(gotKind), "bespoke\\n")
	}
	for _, name := range []string{"brief.md", braceLiteralsFile, endingCapabilityFile} {
		if _, err := os.Stat(filepath.Join(slotDir, name)); err != nil {
			t.Fatalf("expected %s to exist: %v", name, err)
		}
	}

	preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(slotDir, "brief.md")
	cmd := exec.Command("sh", "-c", `. "$1"; PROG=run-claude; preflight_brief "$2"`, "preflight", preflight, brief)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run-claude preflight refused compaction scout brief: %v: %s", err, out)
	}
}

// TestCompactionScoutRunnerWritesSessionID covers a compaction scout run: the native adapter
// refuses a run whose lane carries no UUID-shaped session-id, so RunScout must mint and write one.
func TestCompactionScoutRunnerWritesSessionID(t *testing.T) {
	laneRoot := t.TempDir()
	l := &Loop{cfg: LoopConfig{
		LaneRoot: laneRoot,
		Now:      time.Now,
		Steps:    compactionRunnerSteps{},
	}}
	pol := &Policy{
		Backends: map[string]Backend{
			"native-scout": {Adapter: "native", Model: "fake"},
		},
	}
	runner := &compactionScoutRunner{loop: l, policy: pol, backend: "native-scout"}
	_, _ = runner.RunScout(context.Background(), contextdag.ScoutRequest{
		Brief: "Generate a concise topic-overview digest.\n",
	})

	raw, err := os.ReadFile(filepath.Join(laneRoot, "compaction-scout-1", SessionIDFile))
	if err != nil {
		t.Fatalf("read session-id: %v", err)
	}
	got := strings.TrimSpace(string(raw))
	if _, err := ReadSessionID(filepath.Join(laneRoot, "compaction-scout-1")); err != nil {
		t.Fatalf("session-id %q refused: %v", got, err)
	}
	if got == "" {
		t.Fatal("session-id is empty")
	}
}

// A compaction scout slot is a staging writer for the whole scout run: ended-lane collection
// must not delete its brief or session while the run reads them.
func TestReclaimSkipsCompactionScoutSlotWhileRunning(t *testing.T) {
	f := newRefusalLoopFixtureWithLanes(t, 1, "lane-1")
	l := &Loop{cfg: LoopConfig{
		Root:     f.root,
		Store:    f.storePath,
		LaneRoot: f.laneRoot,
		Lanes:    []string{"lane-1"},
		Now:      time.Now,
	}}
	slot := filepath.Join(f.laneRoot, compactionScoutSlotPrefix+"1")
	if err := os.MkdirAll(filepath.Join(slot, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(slot, "brief.md")
	if err := os.WriteFile(marker, []byte("brief\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(slot, "durable"), 0o755); err != nil {
		t.Fatal(err)
	}
	release := l.beginLaneStaging(compactionScoutSlotPrefix + "1")
	if err := l.reclaimEndedItemLanes(context.Background()); err != nil {
		t.Fatalf("reclaimEndedItemLanes: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("reclaim removed a running scout slot's brief: %v", err)
	}
	release()
	if !isCompactionScoutSlot(compactionScoutSlotPrefix+"1") || isCompactionScoutSlot("lane-1") {
		t.Fatal("slot predicate misclassifies lanes")
	}
}

// RunScout holds its slot as a staging writer while the run executes, and releases it after.
func TestCompactionScoutRunHoldsSlotStaging(t *testing.T) {
	laneRoot := t.TempDir()
	slot := compactionScoutSlotPrefix + "1"
	var held bool
	var l *Loop
	steps := heldProbeSteps{probe: func() { held = l.stagingLanes[slot] > 0 }}
	l = &Loop{cfg: LoopConfig{LaneRoot: laneRoot, Now: time.Now, Steps: steps}}
	pol := &Policy{Backends: map[string]Backend{"native-scout": {Adapter: "native", Model: "fake"}}}
	runner := &compactionScoutRunner{loop: l, policy: pol, backend: "native-scout"}
	_, _ = runner.RunScout(context.Background(), contextdag.ScoutRequest{Brief: "Generate a concise topic-overview digest.\n"})
	if !held {
		t.Fatal("scout slot was not held as a staging writer during its run")
	}
	if l.stagingLanes[slot] != 0 {
		t.Fatalf("scout slot still held after its run: %d", l.stagingLanes[slot])
	}
}

// heldProbeSteps runs probe before answering a clean scout run.
type heldProbeSteps struct {
	stubSteps
	probe func()
}

func (h heldProbeSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	h.probe()
	zero := 0
	return run.Record{RunID: req.RunID, LaneID: req.LaneID, ExitCode: &zero}, "", nil
}

// A scout run that fails must surface its error rather than report a digest, so a genuine
// side-duty failure (a non-zero run, a failed run, or a run with no extracted report) stays
// visible to the caller and the worker keeps the prior snapshot.
// scoutOutcomeSteps answers a scout run with a fixed error or exit code, for side-duty failures.
type scoutOutcomeSteps struct {
	stubSteps
	err  error
	code *int
}

func (s scoutOutcomeSteps) Run(_ context.Context, req run.Request) (run.Record, string, error) {
	if s.err != nil {
		return run.Record{}, "", s.err
	}
	return run.Record{RunID: req.RunID, LaneID: req.LaneID, ExitCode: s.code}, "", nil
}

func TestCompactionScoutRunnerSurfacesSideDutyFailures(t *testing.T) {
	nonzero, zero := 2, 0
	cases := map[string]struct {
		steps scoutOutcomeSteps
		want  string
	}{
		"run-error": {steps: scoutOutcomeSteps{err: errors.New("spend-extract: exit status 4")}, want: "compaction scout run"},
		"exit-code": {steps: scoutOutcomeSteps{code: &nonzero}, want: "exited non-zero"},
		"no-report": {steps: scoutOutcomeSteps{code: &zero}, want: "produced no report body"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := &compactionScoutRunner{
				loop:    &Loop{cfg: LoopConfig{LaneRoot: t.TempDir(), Now: time.Now, Steps: tc.steps}},
				policy:  &Policy{Backends: map[string]Backend{"native-scout": {Adapter: "native", Model: "fake"}}},
				backend: "native-scout",
			}
			_, err := r.RunScout(context.Background(), contextdag.ScoutRequest{Brief: "Generate a concise topic-overview digest.\n"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("RunScout err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestContextDAGDefaultSkipsClassifyQueueAndCompactionScout(t *testing.T) {
	f, _ := generatedFixture(t)
	head := runGit(t, f.root, "rev-parse", TrunkRef)
	store := contextdag.NewStore(f.root)
	stager := &LaneStager{Root: f.root, Store: f.storePath}
	values := briefValues{{Placeholder: "BASE_SHA", Text: head}}
	spec := StageSpec{RunID: "run-context-off", Node: &WorkflowStage{
		ID: "classify", Seat: "classify", Access: "read", Prompt: "Classify delivery.",
	}}
	recorded := stagedItem{Title: "A test item", Topics: []string{"docs:design-pair:compaction-fixture"}}
	brief, err := stager.classifyBrief(spec, recorded, values, nil, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(brief, "## Precomputed context") {
		t.Fatal("default classify brief included context DAG content")
	}
	if pending, err := store.PendingCompactions(); err != nil || len(pending) != 0 {
		t.Fatalf("default classify brief queued compactions: %+v, err=%v", pending, err)
	}
	if _, err := os.Stat(filepath.Join(f.root, contextdag.DefaultCacheDir)); !os.IsNotExist(err) {
		t.Fatalf("default classify brief touched the context cache: %v", err)
	}

	// A request persisted by an earlier enabled loop must survive without taking a scout seat.
	req, err := store.EnqueueCompaction(contextdag.CompactionRequest{
		NodeID: "topic-overview", Params: map[string]string{"topic": "ops"}, ParamsHash: "h",
		HeadSHA: head, Question: "What changed in ops?", MaxBytes: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	scout := &stubCompactionScout{body: "should not run"}
	l := &Loop{cfg: LoopConfig{Root: f.root, Policy: &Policy{Seats: map[string]string{"scout": "fixture"}}, CompactionScout: scout}}
	l.drainCompactionRequests(t.Context())
	if scout.calls != 0 {
		t.Fatalf("default loop called the scout %d times", scout.calls)
	}
	if pending, err := store.PendingCompactions(); err != nil || len(pending) != 1 || pending[0].Path != req.Path || !pending[0].RequestedAt.Equal(req.RequestedAt) {
		t.Fatalf("default loop changed the existing request: %+v, err=%v", pending, err)
	}
}

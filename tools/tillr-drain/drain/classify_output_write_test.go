package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// classifyFaultRun is a blocked read-only classify node, first in its workflow, ready to settle.
type classifyFaultRun struct {
	f      refusalLoopFixture
	l      *Loop
	parent string
	runID  string
	base   string
	dec    Decision
	rec    run.Record
}

func newClassifyFaultRun(t *testing.T, stages []WorkflowStage, retried bool, prepare func(root, runID string)) classifyFaultRun {
	t.Helper()
	f, l, parent := splitFixture(t)
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	runID := "run-classify-fault-1"
	if prepare != nil {
		prepare(f.root, runID)
	}
	req := run.Request{ItemID: parent, RunID: runID, LaneID: "lane-1", Backend: "builder", NodeID: "classify"}
	stamp := l.cfg.Now().Format(time.RFC3339)
	rec := run.Record{RunID: runID, ItemID: parent, LaneID: "lane-1", Backend: "builder", State: run.StateExited, ExitCode: intPtr(0), StartedAt: stamp, FinishedAt: stamp, EndCause: run.EndNormalExit}
	dec := Decision{
		ItemID: parent, LaneID: "lane-1", Action: ActionDispatch, Seat: "classify",
		Workflow: &Workflow{Name: "classify-fault", Version: 1, Stages: stages}, NodeIndex: 0, NodeBaseSHA: base, Attempt: 1, RunRequest: &req,
		ClassifyRetried: retried,
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		// "blocked" is the start state: a restart sets running, a hold sets fault.
		_, err := tx.Exec(`INSERT INTO node_runs(item_id, attempt, node_id, run_id, outcome) VALUES(?, 1, 'classify', ?, 'blocked')`, parent, runID)
		return err
	})
	return classifyFaultRun{f: f, l: l, parent: parent, runID: runID, base: base, dec: dec, rec: rec}
}

func classifySingleStage() []WorkflowStage {
	return []WorkflowStage{{
		ID: "classify", Kind: "agent", Seat: "classify", Access: "read_only",
		Outputs: map[string]string{boundary.DeliveryOutput: "json"},
	}}
}

func classifyMultiStage() []WorkflowStage {
	return append(classifySingleStage(), WorkflowStage{ID: "build", Kind: "agent", Seat: "build", Access: "write"})
}

func (c classifyFaultRun) settle(t *testing.T, log string) bool {
	t.Helper()
	var res LoopResult
	var prompt string
	handled, err := c.l.settleNodeFormat(context.Background(), c.dec, c.rec, log, c.base, &res, false, &prompt)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want (true, nil)", handled, err)
	}
	return handled
}

func (c classifyFaultRun) outcome(t *testing.T) string {
	t.Helper()
	var out string
	fixtureWrite(t, c.f, func(tx *store.Tx) error {
		return tx.Reader().QueryRow(`SELECT outcome FROM node_runs WHERE run_id=?`, c.runID).Scan(&out)
	})
	return out
}

// itemFaultReasons answers the reasons of holds recorded against this item.
func (c classifyFaultRun) itemFaultReasons(t *testing.T) []string {
	t.Helper()
	var reasons []string
	fixtureRead(t, c.f, func(r *store.Reader) error {
		faults, err := ReadItemFaults(r)
		if err != nil {
			return err
		}
		for _, fault := range faults {
			if fault.ItemID == c.parent {
				reasons = append(reasons, string(fault.Reason))
			}
		}
		return nil
	})
	return reasons
}

const (
	classifyInventedKindLog = "OBSTACLE: delivery-output-read-only\nEVIDENCE: TILLR_OUTPUTS_DIR is read-only\nRESULT: blocked\n"
	classifyOwnerWriteLog   = "OBSTACLE: owner\nEVIDENCE: cannot write the delivery file under TILLR_OUTPUTS_DIR: EROFS\nRESULT: blocked\n"
	classifyMalformedLog    = "OBSTACLE: bogus\nRESULT: blocked\n"
)

func TestClassifyOutputWriteDetectsDeclaredOutputFaults(t *testing.T) {
	cases := []struct {
		name string
		log  string
		want bool
	}{
		{"invented kind", classifyInventedKindLog, true},
		{"owner misroute with EROFS on delivery", classifyOwnerWriteLog, true},
		{"tooling write failure on the output directory", "OBSTACLE: tooling\nEVIDENCE: the output directory is not writable: permission denied\nRESULT: blocked\n", true},
		{"valid definition about read-only vendored output", "OBSTACLE: definition\nCRITERIA: plan\nEVIDENCE: output formatting in a read-only vendored directory\nRESULT: blocked\n", false},
		{"valid owner question about read-only output format", "OBSTACLE: owner\nQUESTION: should CLI output go to a read-only report or a table?\nRESULT: blocked\n", false},
		{"valid owner question", "OBSTACLE: owner\nQUESTION: which branch to target?\nRESULT: blocked\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := triage.IsClassifyOutputWrite(parseObstacle(tc.log)); got != tc.want {
				t.Fatalf("IsClassifyOutputWrite = %v, want %v for:\n%s", got, tc.want, tc.log)
			}
		})
	}
}

func TestClassifyOutputFaultNodeOnlyClassifySeat(t *testing.T) {
	classify := WorkflowStage{Seat: "classify", Access: "read_only", Outputs: map[string]string{boundary.DeliveryOutput: "json"}}
	if !classifyOutputFaultNode(classify) {
		t.Fatal("read-only classify stage with a delivery output should take the output-fault path")
	}
	plan := WorkflowStage{Seat: "plan", Access: "read_only", Outputs: map[string]string{boundary.DeliveryOutput: "json"}}
	if classifyOutputFaultNode(plan) {
		t.Fatal("read-only plan-seat stage must keep its existing blocked routing")
	}
}

func TestClassifyOutputFaultFirstOccurrenceRestartsSingleWorker(t *testing.T) {
	c := newClassifyFaultRun(t, classifySingleStage(), false, nil)
	c.settle(t, classifyInventedKindLog)
	if got := c.outcome(t); got != "running" {
		t.Fatalf("node outcome = %q, want running (one verified restart)", got)
	}
	if reasons := c.itemFaultReasons(t); len(reasons) != 0 {
		t.Fatalf("first occurrence recorded item holds %v, want none", reasons)
	}
}

func TestClassifyOutputFaultFirstOccurrenceRestartsMultiStage(t *testing.T) {
	c := newClassifyFaultRun(t, classifyMultiStage(), false, nil)
	c.settle(t, classifyOwnerWriteLog)
	if got := c.outcome(t); got != "running" {
		t.Fatalf("multi-stage node outcome = %q, want running (one verified restart)", got)
	}
	if reasons := c.itemFaultReasons(t); len(reasons) != 0 {
		t.Fatalf("multi-stage first occurrence recorded item holds %v, want none", reasons)
	}
}

func TestClassifyOutputFaultRepeatHoldsForWhale(t *testing.T) {
	c := newClassifyFaultRun(t, classifySingleStage(), true, nil)
	c.settle(t, classifyOwnerWriteLog)
	if got := c.outcome(t); got != "fault" {
		t.Fatalf("repeated node outcome = %q, want fault", got)
	}
	reasons := c.itemFaultReasons(t)
	if len(reasons) != 1 || reasons[0] != string(ReasonInfrastructureRepeat) {
		t.Fatalf("repeat recorded holds %v, want one %s for whale (never an owner hold)", reasons, ReasonInfrastructureRepeat)
	}
}

func TestClassifyOutputFaultUnwritableProbeHoldsWithoutRetry(t *testing.T) {
	c := newClassifyFaultRun(t, classifyMultiStage(), false, func(root, runID string) {
		// A regular file where the output directory must be makes the probe fail.
		dir := RunDir(root, runID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "artifacts"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	})
	c.settle(t, classifyInventedKindLog)
	if got := c.outcome(t); got != "fault" {
		t.Fatalf("unwritable-probe outcome = %q, want fault (no retry)", got)
	}
	if reasons := c.itemFaultReasons(t); len(reasons) != 1 || reasons[0] != string(ReasonInfrastructureRepeat) {
		t.Fatalf("unwritable probe recorded holds %v, want one %s", reasons, ReasonInfrastructureRepeat)
	}
}

func TestClassifyOutputFaultMalformedRestartsOnceThenHolds(t *testing.T) {
	c := newClassifyFaultRun(t, classifySingleStage(), false, nil)
	c.settle(t, classifyMalformedLog)
	if got := c.outcome(t); got != "running" {
		t.Fatalf("first malformed obstacle outcome = %q, want running (one restart naming the closed kinds)", got)
	}
	c2 := newClassifyFaultRun(t, classifySingleStage(), true, nil)
	c2.settle(t, classifyMalformedLog)
	if got := c2.outcome(t); got != "fault" {
		t.Fatalf("repeated malformed obstacle outcome = %q, want fault", got)
	}
}

func TestClassifyOutputFaultLeavesValidNonOutputObstacleRouted(t *testing.T) {
	c := newClassifyFaultRun(t, classifySingleStage(), false, nil)
	// Make the directory writable so only the report decides; a valid definition obstacle keeps its route.
	if err := probeOutputDirWritable(nodeOutputsDir(c.l.cfg.Root, c.runID)); err != nil {
		t.Fatal(err)
	}
	log := "OBSTACLE: definition\nCRITERIA: plan\nEVIDENCE: the plan is unclear\nRESULT: blocked\n"
	handled, err := c.l.settleClassifyFault(context.Background(), c.dec, c.base, c.rec, log, &LoopResult{})
	if err != nil || handled {
		t.Fatalf("valid definition obstacle settleClassifyFault = (%v, %v), want (false, nil)", handled, err)
	}
	if got := c.outcome(t); got != "blocked" {
		t.Fatalf("valid obstacle changed node outcome to %q", got)
	}
}

func TestClassifyRetryNoticeNamesRunOutputsAndClosedKinds(t *testing.T) {
	root := t.TempDir()
	dir := nodeOutputsDir(root, "run-x")
	notice := classifyRetryNotice(root, "run-x", classifyRetryOutputWrite)
	if !strings.Contains(notice, dir) || !strings.Contains(notice, filepath.Join(dir, boundary.DeliveryOutput)) {
		t.Fatalf("output-write notice must name this run's TILLR_OUTPUTS_DIR and delivery path:\n%s", notice)
	}
	invalid := classifyRetryNotice(root, "run-x", classifyRetryInvalidPrefix+"the owner obstacle is missing `QUESTION:`")
	for _, kind := range triage.ObstacleKinds() {
		if !strings.Contains(invalid, "`"+kind+"`") {
			t.Fatalf("invalid-obstacle notice omits closed kind %q:\n%s", kind, invalid)
		}
	}
	if !strings.Contains(invalid, "missing `QUESTION:`") {
		t.Fatalf("invalid-obstacle notice must carry the validation problem:\n%s", invalid)
	}
}

func TestClassifyBriefRendersClosedObstacleContract(t *testing.T) {
	f, _ := generatedFixture(t)
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot}
	values := briefValues{
		{Placeholder: "ITEM_ID", Text: "item-stop"}, {Placeholder: "TITLE", Text: "Stop conditions"},
		{Placeholder: "TASK", Text: "classify"}, {Placeholder: "RUN_ID", Text: "run-stop"},
		{Placeholder: "BACKEND", Text: "fixture"}, {Placeholder: "BASE_SHA", Text: "deadbeef"},
		{Placeholder: "TARGET", Text: f.root}, {Placeholder: "TARGET_KIND", Text: "trunk"},
		{Placeholder: "DATE", Text: "2026-01-02"}, {Placeholder: "TIMEOUT_SECONDS", Text: "60"},
	}
	brief, err := stager.classifyBrief(StageSpec{
		RunID: "run-stop", Node: &WorkflowStage{ID: "classify", Seat: "classify", Access: "read", Prompt: "Classify delivery."},
	}, stagedItem{ItemID: "item-stop", Title: "Stop conditions"}, values, nil, nil, filepath.Join(f.laneRoot, "lane-1", "scratch", "run-stop"))
	if err != nil {
		t.Fatal(err)
	}
	stop := strings.SplitN(strings.SplitN(brief, "## Stop conditions\n\n", 2)[1], "\n\n", 2)[0]
	for _, kind := range triage.ObstacleKinds() {
		if !strings.Contains(stop, "`"+kind+"`") {
			t.Fatalf("stop conditions omit closed kind %q:\n%s", kind, stop)
		}
	}
	if !strings.Contains(stop, "is rejected") || !strings.Contains(stop, "`tooling` obstacle, never `owner`") {
		t.Fatalf("stop conditions must reject custom kinds and route write failures to tooling:\n%s", stop)
	}
}

// TestClassifyBriefCarriesRetryNoticeIntoFacts renders the classify brief for a restarted node and
// checks that the retry reason reaches the Facts carried section, for both restart reasons.
func TestClassifyBriefCarriesRetryNoticeIntoFacts(t *testing.T) {
	f, _ := generatedFixture(t)
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot}
	values := briefValues{
		{Placeholder: "ITEM_ID", Text: "item-retry"}, {Placeholder: "TITLE", Text: "Retry notice"},
		{Placeholder: "TASK", Text: "classify"}, {Placeholder: "RUN_ID", Text: "run-retry"},
		{Placeholder: "BACKEND", Text: "fixture"}, {Placeholder: "BASE_SHA", Text: "deadbeef"},
		{Placeholder: "TARGET", Text: f.root}, {Placeholder: "TARGET_KIND", Text: "trunk"},
		{Placeholder: "DATE", Text: "2026-01-02"}, {Placeholder: "TIMEOUT_SECONDS", Text: "60"},
	}
	cases := map[string]string{
		"output-write": classifyRetryOutputWrite,
		"invalid-kind": classifyRetryInvalidPrefix + "the owner obstacle is missing `QUESTION:`",
	}
	for name, reason := range cases {
		t.Run(name, func(t *testing.T) {
			brief, err := stager.classifyBrief(StageSpec{
				RunID: "run-retry", ClassifyRetry: reason,
				Node: &WorkflowStage{ID: "classify", Seat: "classify", Access: "read", Prompt: "Classify delivery."},
			}, stagedItem{ItemID: "item-retry", Title: "Retry notice"}, values, nil, nil, filepath.Join(f.laneRoot, "lane-1", "scratch", "run-retry"))
			if err != nil {
				t.Fatal(err)
			}
			facts := strings.SplitN(strings.SplitN(brief, "## Facts carried\n\n", 2)[1], "\n\n## ", 2)[0]
			want := classifyRetryNotice(f.root, "run-retry", reason)
			if !strings.Contains(facts, want) {
				t.Fatalf("Facts carried omits the retry notice %q:\n%s", want, facts)
			}
		})
	}
}

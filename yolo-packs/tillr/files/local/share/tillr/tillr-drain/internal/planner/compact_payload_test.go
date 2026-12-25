package planner

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/diagnosis"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	_ "github.com/mschulkind-oss/tillr-drain/schema"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestCompactPayloadsSlimDrainStartedStagedAndInputs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	planPrompt := strings.Repeat("Read the item and the design documents under docs/ carefully. ", 50)
	workPrompt := strings.Repeat("Commit your change and run the targeted checks for your change. ", 40)
	verifyPrompt := strings.Repeat("Judge the joined candidate against the item's words and criteria. ", 45)
	groupPrompt := strings.Repeat("Original work group prompt retained for graph replacement. ", 30)

	wf := &flowgraph.Workflow{
		Name:    "planned-build",
		Version: 1,
		SHA256:  "deadbeef",
		Stages: []flowgraph.WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only", Prompt: planPrompt},
			{ID: "work", Kind: "agent", Seat: "build", Access: "write", Prompt: workPrompt},
			{ID: "verify", Kind: "agent", Seat: "verify", Access: "read_only", Prompt: verifyPrompt},
		},
		Edges: []flowgraph.WorkflowEdge{
			{From: "plan", To: "work"},
			{From: "work", To: "verify"},
		},
		Groups: map[string]flowgraph.WorkflowGroup{
			"work": {
				Stage: flowgraph.WorkflowStage{
					ID: "work", Kind: "agent", Seat: "build", Access: "write", Prompt: groupPrompt,
				},
			},
		},
	}

	sibling := Decision{
		ItemID:     "item-compact-1",
		Attempt:    1,
		NodeIndex:  0,
		Seat:       "plan",
		LaneID:     "lane-1",
		Workflow:   wf,
		RunRequest: &run.Request{RunID: "run-compact-1-sib", ItemID: "item-compact-1", LaneID: "lane-1", Backend: "pi"},
	}
	primary := Decision{
		Action:     "dispatch",
		Reason:     "ready",
		ItemID:     "item-compact-1",
		Attempt:    1,
		NodeIndex:  0,
		Seat:       "plan",
		LaneID:     "lane-1",
		Workflow:   wf,
		RunRequest: &run.Request{RunID: "run-compact-1", ItemID: "item-compact-1", LaneID: "lane-1", Backend: "pi"},
		Returned: &ReturnedEnding{
			RunID: "run-prev",
			Cause: "gate-failed",
			WorkerSession: &flowgraph.WorkerSession{
				RunID:    "run-prev",
				Workflow: wf,
			},
		},
		Parallel: []Decision{sibling},
		Inputs:   &runhistory.RunInputs{ItemBlock: "h1", AllowedPaths: "h2", BackendPolicy: "h3", TillrBuild: "h4"},
	}
	work := PendingWork{
		Decision: primary,
		BaseSHA:  "abc1234",
	}
	staged := DispatchStaged{
		RunID:        primary.RunRequest.RunID,
		ItemID:       primary.ItemID,
		LaneID:       primary.LaneID,
		WorktreePath: "/tmp/wt/lane-1",
		BaseSHA:      "abc1234",
		RequestPath:  "/tmp/wt/.requests/run-compact-1.request.json",
		Decision:     primary,
	}

	uncompactedStarted, err := json.Marshal(work)
	if err != nil {
		t.Fatalf("marshal uncompacted started: %v", err)
	}
	uncompactedStaged, err := json.Marshal(staged)
	if err != nil {
		t.Fatalf("marshal uncompacted staged: %v", err)
	}
	uncompactedInputs, err := json.Marshal(primary)
	if err != nil {
		t.Fatalf("marshal uncompacted inputs: %v", err)
	}

	now := time.Now().UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		compactWork, err := CompactEventPayloadForStore(tx, &work)
		if err != nil {
			return err
		}
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, primary.RunRequest.RunID, compactWork, now); err != nil {
			return err
		}
		compactStaged, err := CompactEventPayloadForStore(tx, staged)
		if err != nil {
			return err
		}
		if err := runhistory.AppendEffect(tx, runhistory.DispatchStagedKind, primary.RunRequest.RunID, compactStaged, now.Add(time.Second)); err != nil {
			return err
		}
		compactInputs, err := CompactEventPayloadForStore(tx, primary)
		if err != nil {
			return err
		}
		return runhistory.AppendEffect(tx, runhistory.InputRecordedKind, primary.RunRequest.RunID, compactInputs, now.Add(2*time.Second))
	}); err != nil {
		t.Fatalf("write compacted events: %v", err)
	}

	// Caller's in-memory structs must not be mutated.
	if work.Decision.Workflow.Stages[0].Prompt != planPrompt {
		t.Fatal("compaction mutated caller's in-memory workflow prompt")
	}
	if work.Decision.Parallel[0].Workflow == nil {
		t.Fatal("compaction mutated caller's in-memory parallel sibling workflow")
	}

	// Clear in-process cache to force real SQLite hydration on read.
	promptBlobCache.Range(func(k, _ any) bool {
		promptBlobCache.Delete(k)
		return true
	})

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var blobCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM workflow_prompt_blobs`).Scan(&blobCount); err != nil {
			return err
		}
		if blobCount != 4 {
			t.Errorf("workflow_prompt_blobs count = %d, want 4 unique prompts", blobCount)
		}

		checkPayloadSize := func(kind string, uncompactedLen int) []byte {
			var raw []byte
			if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, kind).Scan(&raw); err != nil {
				t.Fatalf("read %s payload: %v", kind, err)
			}
			if len(raw) >= uncompactedLen/3 {
				t.Errorf("%s payload size = %d bytes, uncompacted = %d bytes (expected >66%% reduction)", kind, len(raw), uncompactedLen)
			}
			if strings.Contains(string(raw), planPrompt) || strings.Contains(string(raw), workPrompt) || strings.Contains(string(raw), verifyPrompt) {
				t.Errorf("%s payload still embeds raw stage prompt text", kind)
			}
			return raw
		}

		rawStarted := checkPayloadSize(runhistory.DispatchStartedKind, len(uncompactedStarted))
		_ = checkPayloadSize(runhistory.DispatchStagedKind, len(uncompactedStaged))
		_ = checkPayloadSize(runhistory.InputRecordedKind, len(uncompactedInputs))

		// Verify tillr-view's itemGraph projection fields remain directly readable from raw drain.started JSON.
		var viewProjection struct {
			Decision struct {
				ItemID    string `json:"item_id"`
				Attempt   int    `json:"attempt"`
				NodeIndex int    `json:"node_index"`
				Workflow  struct {
					Stages []struct {
						ID     string `json:"id"`
						Kind   string `json:"kind"`
						Seat   string `json:"seat"`
						Access string `json:"access"`
					} `json:"stages"`
					Edges []struct {
						From string `json:"from_node"`
						To   string `json:"to_node"`
					} `json:"edges"`
				} `json:"workflow"`
			} `json:"decision"`
		}
		if err := json.Unmarshal(rawStarted, &viewProjection); err != nil {
			t.Fatalf("unmarshal view projection: %v", err)
		}
		if viewProjection.Decision.ItemID != "item-compact-1" || len(viewProjection.Decision.Workflow.Stages) != 3 || len(viewProjection.Decision.Workflow.Edges) != 2 {
			t.Fatalf("view projection missing workflow metadata: %+v", viewProjection)
		}

		// Verify lossless hydration through ReadPending (which folds drain.started + drain.staged).
		works, err := ReadPending(r)
		if err != nil {
			return err
		}
		got := works["item-compact-1"]
		if got == nil || got.Decision.Workflow == nil {
			t.Fatalf("ReadPending did not return hydrated work: %+v", got)
		}
		if got.Decision.Workflow.Stages[0].Prompt != planPrompt ||
			got.Decision.Workflow.Stages[1].Prompt != workPrompt ||
			got.Decision.Workflow.Stages[2].Prompt != verifyPrompt {
			t.Fatal("ReadPending did not restore all workflow stage prompts")
		}
		if got.Decision.Workflow.Groups["work"].Stage.Prompt != groupPrompt {
			t.Fatal("ReadPending did not restore workflow group stage prompt")
		}
		if got.Decision.Returned == nil || got.Decision.Returned.WorkerSession == nil || got.Decision.Returned.WorkerSession.Workflow == nil ||
			got.Decision.Returned.WorkerSession.Workflow.Stages[0].Prompt != planPrompt {
			t.Fatal("ReadPending did not restore Returned.WorkerSession.Workflow prompts")
		}
		if len(got.Decision.Parallel) != 1 || got.Decision.Parallel[0].Workflow == nil ||
			got.Decision.Parallel[0].Workflow.Stages[0].Prompt != planPrompt {
			t.Fatal("ReadPending did not restore parallel sibling workflow")
		}

		// Clear cache again and verify ReadInputDecisions hydrates drain.inputs.
		promptBlobCache.Range(func(k, _ any) bool {
			promptBlobCache.Delete(k)
			return true
		})
		inputDecs, err := ReadInputDecisions(r)
		if err != nil {
			return err
		}
		gotInput := inputDecs["run-compact-1"]
		if gotInput.Workflow == nil || gotInput.Workflow.Stages[0].Prompt != planPrompt {
			t.Fatalf("ReadInputDecisions did not restore workflow prompts: %+v", gotInput.Workflow)
		}
		return nil
	}); err != nil {
		t.Fatalf("read back compacted events: %v", err)
	}
}

func TestHydrateWorkflowPreservesLegacyInlinePrompts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	inlinePrompt := strings.Repeat("Legacy inline prompt stored directly in events. ", 10)
	work := PendingWork{
		Decision: Decision{
			ItemID:     "item-legacy",
			Attempt:    1,
			LaneID:     "lane-1",
			RunRequest: &run.Request{RunID: "run-legacy", ItemID: "item-legacy", LaneID: "lane-1", Backend: "pi"},
			Workflow: &flowgraph.Workflow{
				Name:    "planned-build",
				Version: 1,
				Stages:  []flowgraph.WorkflowStage{{ID: "plan", Kind: "agent", Seat: "plan", Access: "read_only", Prompt: inlinePrompt}},
			},
		},
		BaseSHA: "abc1234",
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return runhistory.AppendEffect(tx, runhistory.DispatchStartedKind, "run-legacy", work, time.Now().UTC())
	}); err != nil {
		t.Fatalf("write legacy event: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		works, err := ReadPending(r)
		if err != nil {
			return err
		}
		got := works["item-legacy"]
		if got == nil || got.Decision.Workflow == nil || got.Decision.Workflow.Stages[0].Prompt != inlinePrompt {
			t.Fatalf("legacy inline prompt was not preserved: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("read legacy event: %v", err)
	}
}

func TestCompactPayloadsBoundsOversizedInlineDetails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	hugeHead := "HEAD-MARKER: "
	hugeTail := " :TAIL-MARKER"
	hugeBody := strings.Repeat("check failure log line\n", 10000)
	hugeDetail := hugeHead + hugeBody + hugeTail
	hugeAssertion := "ASSERT-HEAD: " + strings.Repeat("expected x == y\n", 8000) + " :ASSERT-TAIL"
	hugeRetry := "RETRY-HEAD: " + strings.Repeat("retry detail line\n", 8000) + " :RETRY-TAIL"
	hugeCause := "CAUSE-HEAD: " + strings.Repeat("cause error line\n", 8000) + " :CAUSE-TAIL"
	hugeEvidence := "EVIDENCE-HEAD: " + strings.Repeat("probe evidence line\n", 8000) + " :EVIDENCE-TAIL"
	hugeFinding := "FINDING-HEAD: " + strings.Repeat("repeated finding line\n", 8000) + " :FINDING-TAIL"
	smallDetail := "short refusal detail"

	work := PendingWork{
		Decision: Decision{
			Action:    "dispatch",
			Reason:    "ready",
			ItemID:    "item-bound-1",
			Attempt:   2,
			NodeIndex: 0,
			Seat:      "build",
			LaneID:    "lane-1",
			RunRequest: &run.Request{
				RunID:  "run-bound-1",
				ItemID: "item-bound-1",
				LaneID: "lane-1",
			},
			Returned: &ReturnedEnding{
				RunID:  "run-prev-1",
				Cause:  runhistory.RefusalGate,
				Detail: hugeDetail,
				Checks: []runhistory.EndingCheck{
					{
						CheckID: "go-test",
						LogRef:  "/tmp/logs/go-test.log",
						Digest:  "sha256:abc",
						Failing: []runhistory.FailingCheck{
							{
								ID:        "go-test",
								Reproduce: "go test ./...",
								Cases: []runhistory.FailingCase{
									{
										Name:      "TestHuge",
										Assertion: hugeAssertion,
									},
								},
							},
						},
					},
				},
			},
			RetryCandidate: &RetryCandidate{
				RunID:  "run-prev-1",
				Cause:  runhistory.RefusalGate,
				Detail: hugeRetry,
			},
			Cause: &holdcause.Statement{
				Reason: "gate-failed",
				Stage:  "gate",
				Error:  hugeCause,
			},
			DiagnosisProbeFailure: &diagnosis.ProbeResult{
				Cause:          "env",
				QuotedEvidence: hugeEvidence,
			},
			RepeatedUnfixed: &VerifyRepeatedUnfixed{
				ItemID:          "item-bound-1",
				RunID:           "run-prev-1",
				RepeatedFinding: hugeFinding,
			},
			Parallel: []Decision{
				{
					ItemID:     "item-bound-1",
					RunRequest: &run.Request{RunID: "run-bound-1-sib", ItemID: "item-bound-1", LaneID: "lane-1"},
					Returned: &ReturnedEnding{
						RunID:  "run-prev-sib",
						Cause:  runhistory.RefusalGate,
						Detail: smallDetail,
					},
				},
			},
		},
		BaseSHA: "abc1234",
	}

	now := time.Now().UTC()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return AppendEffect(tx, runhistory.DispatchStartedKind, "run-bound-1", &work, now)
	}); err != nil {
		t.Fatalf("append compacted drain.started: %v", err)
	}

	// Caller's in-memory structs must not be mutated.
	if work.Decision.Returned.Detail != hugeDetail {
		t.Fatal("compaction mutated caller's Returned.Detail")
	}
	if work.Decision.Returned.Checks[0].Failing[0].Cases[0].Assertion != hugeAssertion {
		t.Fatal("compaction mutated caller's FailingCase.Assertion")
	}
	if work.Decision.RetryCandidate.Detail != hugeRetry {
		t.Fatal("compaction mutated caller's RetryCandidate.Detail")
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, runhistory.DispatchStartedKind, "run-bound-1").Scan(&raw); err != nil {
			return err
		}
		if len(raw) >= 64*1024 {
			t.Fatalf("drain.started payload = %d bytes, want < 64 KiB", len(raw))
		}
		works, err := ReadPending(r)
		if err != nil {
			return err
		}
		got := works["item-bound-1"]
		if got == nil || got.Decision.Returned == nil {
			t.Fatalf("ReadPending missing bounded work: %+v", got)
		}
		checkBounded := func(name, val, head, tail string) {
			t.Helper()
			if len(val) > maxInlineDetailBytes {
				t.Errorf("%s length = %d, want <= %d", name, len(val), maxInlineDetailBytes)
			}
			if !strings.HasPrefix(val, head) || !strings.HasSuffix(val, tail) || !strings.Contains(val, "... [truncated ") {
				t.Errorf("%s did not preserve head/tail/truncation marker: %q", name, val[:min(len(val), 120)])
			}
		}
		checkBounded("Returned.Detail", got.Decision.Returned.Detail, hugeHead, hugeTail)
		checkBounded("FailingCase.Assertion", got.Decision.Returned.Checks[0].Failing[0].Cases[0].Assertion, "ASSERT-HEAD:", ":ASSERT-TAIL")
		checkBounded("RetryCandidate.Detail", got.Decision.RetryCandidate.Detail, "RETRY-HEAD:", ":RETRY-TAIL")
		checkBounded("Cause.Error", got.Decision.Cause.Error, "CAUSE-HEAD:", ":CAUSE-TAIL")
		checkBounded("DiagnosisProbeFailure.QuotedEvidence", got.Decision.DiagnosisProbeFailure.QuotedEvidence, "EVIDENCE-HEAD:", ":EVIDENCE-TAIL")
		checkBounded("RepeatedUnfixed.RepeatedFinding", got.Decision.RepeatedUnfixed.RepeatedFinding, "FINDING-HEAD:", ":FINDING-TAIL")

		if got.Decision.Returned.Checks[0].LogRef != "/tmp/logs/go-test.log" || got.Decision.Returned.Checks[0].Digest != "sha256:abc" {
			t.Fatalf("check metadata altered: %+v", got.Decision.Returned.Checks[0])
		}
		if got.Decision.Parallel[0].Returned.Detail != smallDetail {
			t.Fatalf("small detail altered: got %q, want %q", got.Decision.Parallel[0].Returned.Detail, smallDetail)
		}
		return nil
	}); err != nil {
		t.Fatalf("read back bounded drain.started: %v", err)
	}
}

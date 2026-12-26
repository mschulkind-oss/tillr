package run

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestContinuationUsesOnlyThisRunsReportAndConsumesRestartNotice(t *testing.T) {
	root := os.Getenv("YOLO_DURABLE_DIR")
	if root == "" {
		root = filepath.Join("..", "..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "pause-prompt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	lane := filepath.Join(dir, "lane")
	worktree := filepath.Join(lane, "worktree")
	durable := filepath.Join(lane, "durable", "run")
	for _, path := range []string{worktree, durable} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(lane, "brief.md"), "Continue fixture work.\n")
	write(filepath.Join(lane, "report.md"), "Another run's report.\n")
	req := Request{RunID: "run", Resume: true}
	promptFor := func() string {
		t.Helper()
		mode, path, err := prepareContinuation(req, PauseCannotResume, lane, worktree, durable)
		if err != nil {
			t.Fatal(err)
		}
		if mode != "new" {
			t.Fatalf("mode=%s", mode)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	t.Run("a wall or signal is not a restart and the lane report is not evidence", func(t *testing.T) {
		prompt := promptFor()
		if !strings.Contains(prompt, PauseCannotResume) {
			t.Fatalf("missing explicit cannot-resume reason: %s", prompt)
		}
		if strings.Contains(strings.ReplaceAll(prompt, dir, ""), "restart") {
			t.Fatalf("invented restart: %s", prompt)
		}
		if strings.Contains(prompt, "Report:") {
			t.Fatalf("named stale lane report: %s", prompt)
		}
	})
	t.Run("commit instruction reaches resumable and fresh sessions", func(t *testing.T) {
		req.ResumePrompt = "Finish verification and commit candidate.txt before ending."
		defer func() { req.ResumePrompt = "" }()
		for _, kind := range []string{PauseAtGap, PauseWhereItStands, PauseCannotResume} {
			mode, path, err := prepareContinuation(req, kind, lane, worktree, durable)
			if err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(body), req.ResumePrompt) {
				t.Fatalf("lost commit instruction: %s", body)
			}
			if kind != PauseCannotResume && mode != "resume" {
				t.Fatalf("lost session: %s", mode)
			}
			if kind == PauseCannotResume && !strings.Contains(string(body), "Continue fixture work.") {
				t.Fatal("fresh continuation lost brief")
			}
		}
	})
	t.Run("a paused run points to its own report and consumes its notice", func(t *testing.T) {
		report := filepath.Join(durable, "report.md")
		write(report, "This run's report.\n")
		notice := filepath.Join(durable, "pause-notice")
		write(notice, "The session was interrupted by a restart.\n")
		prompt := promptFor()
		if !strings.Contains(prompt, "stopped for a restart") || !strings.Contains(prompt, "Report: "+report) {
			t.Fatalf("missing paused evidence: %s", prompt)
		}
		if _, err := os.Stat(notice); !os.IsNotExist(err) {
			t.Fatalf("restart notice not consumed: %v", err)
		}
		if prompt := promptFor(); strings.Contains(strings.ReplaceAll(prompt, dir, ""), "restart") {
			t.Fatalf("replayed old restart: %s", prompt)
		}
	})
}

func TestContinuationStartsFreshWhenSessionHasNoConversation(t *testing.T) {
	base := t.TempDir()
	lane := filepath.Join(base, "lane")
	worktree := filepath.Join(lane, "worktree")
	durable := filepath.Join(base, "durable")
	for _, dir := range []string{lane, worktree, durable} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	req := Request{RunID: "judge-node", Resume: true}
	mode, prompt, freshSession, resumeReason, err := prepareContinuationSession(req, PauseAtGap, lane, worktree, durable, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "new" || prompt != "" || freshSession != "" || resumeReason != "" {
		t.Fatalf("unstarted session selected continuation: mode=%q prompt=%q fresh=%q reason=%q", mode, prompt, freshSession, resumeReason)
	}
}

func TestSessionTurnUsesDeltaPromptWithoutReplayingBrief(t *testing.T) {
	dir := t.TempDir()
	lane := filepath.Join(dir, "lane")
	worktree := filepath.Join(lane, "worktree")
	durable := filepath.Join(lane, "durable", "run")
	for _, path := range []string{worktree, durable} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fullBrief := "# Full item brief\nUnique original requirement that must not be replayed.\n"
	if err := os.WriteFile(filepath.Join(lane, "brief.md"), []byte(fullBrief), 0o600); err != nil {
		t.Fatal(err)
	}
	req := Request{RunID: "run-2", SessionTurn: true, ResumePrompt: "Prior verdict: fix criterion 2. Current delta: only check.go changed."}
	mode, promptPath, _, _, err := prepareContinuationSession(req, PauseAtGap, lane, worktree, durable, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(promptPath)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "resume" || !strings.Contains(string(body), req.ResumePrompt) {
		t.Fatalf("delta prompt not resumed: mode=%s prompt=%s", mode, body)
	}
	if strings.Contains(string(body), fullBrief) || strings.Contains(string(body), "Unique original requirement") {
		t.Fatalf("session turn replayed full brief: %s", body)
	}
}

func TestContinuationRecordsFreshReasonInResumeEvent(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	initial := Request{RunID: "run-1", ItemID: "item-1", LaneID: "lane-1", Backend: "alpha"}
	if err := claimLane(ctx, s, initial, initial.LaneID, "11111111-1111-4111-8111-111111111111", now); err != nil {
		t.Fatal(err)
	}
	resumed := Request{RunID: "run-1", ItemID: "item-1", LaneID: "lane-1", Backend: "alpha", Resume: true}
	if _, err := claimLaneWithExec(ctx, s, resumed, resumed.LaneID, "22222222-2222-4222-8222-222222222222", PauseCannotResume, "", now.Add(time.Second), "", ""); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, ResumeKind, resumed.RunID).Scan(&payload)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"fresh_reason":"cannot-resume"`) {
		t.Fatalf("run.resume missing fresh_reason cannot-resume: %s", payload)
	}
}

func TestContinuationRecordsInterruptedAndContinuedProvenance(t *testing.T) {
	dir := t.TempDir()
	lane := filepath.Join(dir, "lane")
	worktree := filepath.Join(lane, "worktree")
	durable := filepath.Join(lane, "durable", "run")
	for _, path := range []string{worktree, durable} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	req := Request{RunID: "run-ic", ItemID: "item-ic", LaneID: "lane-ic", Backend: "alpha", Resume: true}
	mode, promptPath, freshSession, resumeReason, err := prepareContinuationSession(req, PauseAtGap, lane, worktree, durable, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if mode != "resume" || freshSession != "" || resumeReason != "interrupted-and-continued" {
		t.Fatalf("got mode=%q fresh=%q reason=%q, want resume / '' / interrupted-and-continued", mode, freshSession, resumeReason)
	}
	promptBody, err := os.ReadFile(promptPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(promptBody), "Interrupted-and-continued:") {
		t.Fatalf("prompt missing interrupted-and-continued provenance: %s", promptBody)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(dir, "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	initial := Request{RunID: "run-ic", ItemID: "item-ic", LaneID: "lane-ic", Backend: "alpha"}
	if err := claimLane(ctx, s, initial, initial.LaneID, "11111111-1111-4111-8111-111111111111", now); err != nil {
		t.Fatal(err)
	}
	if _, err := claimLaneWithExec(ctx, s, req, req.LaneID, "11111111-1111-4111-8111-111111111111", "", resumeReason, now.Add(time.Second), "", ""); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, ResumeKind, req.RunID).Scan(&payload)
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"resume_reason":"interrupted-and-continued"`) {
		t.Fatalf("run.resume missing resume_reason interrupted-and-continued: %s", payload)
	}
}

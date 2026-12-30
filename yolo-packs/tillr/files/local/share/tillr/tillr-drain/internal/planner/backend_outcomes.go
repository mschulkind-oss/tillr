package planner

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const worktreeCollectedKind = "drain.worktree-collected"

var (
	infrastructureDetailFn              func(run.Record, string) string
	readRecordedInfrastructureFailureFn func(*store.Reader, string, string, string) (string, error)
)

// RegisterInfrastructureFailure wires infrastructureDetail and
// readRecordedInfrastructureFailure from drain until infrastructure_hold.go is extracted.
func RegisterInfrastructureFailure(
	detailFn func(run.Record, string) string,
	readFn func(*store.Reader, string, string, string) (string, error),
) {
	infrastructureDetailFn = detailFn
	readRecordedInfrastructureFailureFn = readFn
}

// ReadBackendOutcomes answers every agent run ending, newest first. A saved
// ending keeps its saved facts; an unsaved one is classified from the record and
// the log as they are now. It writes nothing, so a read-only face may call it.
func ReadBackendOutcomes(r *store.Reader) ([]policy.BackendOutcome, error) {
	return ReadBackendOutcomesFrom(r, nil)
}

// ReadBackendOutcomesFrom reuses a supplied history from this transaction or a
// snapshot validated against pendingHistoryHead. Nil asks it to fold for itself.
func ReadBackendOutcomesFrom(r *store.Reader, byRun map[string]*PendingWork) ([]policy.BackendOutcome, error) {
	out, _, _, err := ReadBackendOutcomesFull(r, byRun)
	return out, err
}

func ReadBackendOutcomesFull(r *store.Reader, byRun map[string]*PendingWork) ([]policy.BackendOutcome, int, map[int64]bool, error) {
	return policy.ReadBackendOutcomesWith(r, func(r *store.Reader, out []policy.BackendOutcome, offered map[int64]bool) error {
		return ClassifyUnsavedBackendOutcomes(r, out, offered, byRun)
	})
}

func ClassifyUnsavedBackendOutcomes(r *store.Reader, out []policy.BackendOutcome, offered map[int64]bool, byRun map[string]*PendingWork) error {
	needClassify := false
	for i := range out {
		if offered[out[i].Seq] {
			out[i].Class, out[i].Closes = policy.AttemptAnswered, false
			continue
		}
		if !out[i].Saved {
			needClassify = true
		}
	}
	if !needClassify {
		return nil
	}
	interrupted, _, err := policy.ReadInterruptedRuns(r)
	if err != nil {
		return err
	}
	if byRun == nil {
		_, byRun, err = ReadPendingHistory(r)
		if err != nil {
			return err
		}
	}
	for i := range out {
		if out[i].Saved || offered[out[i].Seq] {
			continue
		}
		rec := out[i].Rec
		log := policy.LogTail(rec.ArtifactRefs)
		out[i].Class = policy.ClassifyAttempt(rec, log)
		if out[i].Class == policy.AttemptAnswered && desk.HasPiTransportError(rec) {
			out[i].Class = policy.AttemptInfrastructure
		}
		closes := out[i].Class == policy.AttemptInfrastructure && !AnsweredByAnotherRule(rec, interrupted, byRun)
		if closes && policy.IsUnknownFaceFailure(rec, log) {
			pending, err := policy.RollPendingAt(r, out[i].Seq)
			if err != nil {
				return err
			}
			if pending {
				closes = false
			}
		}
		if closes {
			missingWT, err := IsMissingWorktreeFailure(r, rec, log, out[i].Seq)
			if err != nil {
				return err
			}
			if missingWT {
				closes = false
			}
		}
		if closes && IsMissingSessionFailure(rec, log) {
			closes = false
		}
		out[i].Closes = closes
	}
	return nil
}

// IsMissingSessionFailure reports whether a run ended because the harness no longer has
// the session it was told to resume. That is the item's stale session: retrying the same
// id repeats the failure, so it is not evidence that the backend is broken.
func IsMissingSessionFailure(rec run.Record, log string) bool {
	if rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0 {
		return false
	}
	for _, text := range []string{rec.StderrTail, rec.EndingException, log, policy.RawLogTail(rec.ArtifactRefs)} {
		if HasMissingSessionDiagnostic(text) {
			return true
		}
	}
	return false
}

// missingSessionDiagnostic matches the harness's explicit missing-session messages: pi's
// "No session found matching '<id>'" and Claude Code's "No conversation found with session ID: <id>".
var missingSessionDiagnostic = regexp.MustCompile(`No session found matching '[^']+'|No conversation found with session ID: \S+`)

// HasMissingSessionDiagnostic matches the harness's explicit missing-session message.
func HasMissingSessionDiagnostic(s string) bool {
	return s != "" && missingSessionDiagnostic.MatchString(s)
}

func SeedBackendOutcomesState(r *store.Reader, head int64, byRun map[string]*PendingWork) (*policy.BackendOutcomesState, error) {
	return policy.SeedBackendOutcomesState(r, head, func(r *store.Reader, out []policy.BackendOutcome, offered map[int64]bool) error {
		return ClassifyUnsavedBackendOutcomes(r, out, offered, byRun)
	})
}

func AdvanceBackendOutcomesState(s *policy.BackendOutcomesState, r *store.Reader, checkEvents bool, byRun map[string]*PendingWork) (*policy.BackendOutcomesState, bool, error) {
	return s.Advance(r, checkEvents, func(r *store.Reader, out []policy.BackendOutcome, offered map[int64]bool) error {
		return ClassifyUnsavedBackendOutcomes(r, out, offered, byRun)
	})
}

// AnsweredByAnotherRule says an infrastructure-class ending is not evidence that
// its backend is broken: the loop interrupted the run itself, the provider
// refused it with a stated reset time (the quota window closes and reopens that
// backend), or the session it resumed is gone (a fresh session replaces it).
func AnsweredByAnotherRule(rec run.Record, interrupted map[string]bool, byRun map[string]*PendingWork) bool {
	if interrupted[rec.RunID] {
		return true
	}
	if _, _, reset, ok := policy.RefusedWindow(rec); ok && !reset.IsZero() {
		return true
	}
	work := byRun[rec.RunID]
	if work == nil {
		return false
	}
	decision := work.Decision
	for _, node := range ParallelNodes(work.Decision) {
		if node.RunRequest != nil && node.RunRequest.RunID == rec.RunID {
			decision = node
			break
		}
	}
	// An exited workflow evaluator is judged from its verdict file, not its
	// process footer. Its normal exit alone is not evidence that the backend is closed,
	// whereas a provider error or adapter fault is.
	if decision.Workflow != nil && decision.NodeIndex >= 0 && decision.NodeIndex < len(decision.Workflow.Stages) {
		if slot := flowgraph.EvaluatorSlot(decision.Workflow); slot != "" && decision.Workflow.Stages[decision.NodeIndex].ID == slot &&
			rec.State == run.StateExited && rec.EndCause != run.EndProviderError && rec.EndCause != run.EndAdapterFault && rec.EndCause != run.EndStreamSilence {
			return true
		}
	}
	readOnlyGroup := ""
	if decision.RunRequest != nil {
		readOnlyGroup = decision.RunRequest.ReadOnlyGroup
	}
	gone, err := desk.FailedDesignerResume(desk.ResumeFacts{
		SessionTurn:            decision.RunRequest != nil && decision.RunRequest.SessionTurn,
		ReadOnlyGroup:          readOnlyGroup,
		QuotaSingleRun:         QuotaSingleRun(decision),
		WorkerSessionReason:    decision.WorkerSessionReason,
		InfrastructureFrom:     decision.InfrastructureFrom,
		DesignContinuationFrom: decision.DesignContinuationFrom,
		DesignerReason:         decision.DesignerReason,
		DesignerSessionID:      decision.DesignerSessionID,
	}, rec)
	return err == nil && gone
}

// RecordBackendOutcomes saves the class and the availability fact of every
// ending not saved yet, including standalone and judge runs. The loop calls it
// where it settles a run and when it starts; a saved ending survives a later
// edit or loss of its report.
func RecordBackendOutcomes(ctx context.Context, path string) error {
	return policy.RecordBackendOutcomesWith(ctx, path, ReadBackendOutcomes, infrastructureDetailFn)
}

// RecordBackendOutcomesAfter records the actor's unseen endings and returns the
// frontier of the snapshot it read, not the head after its writes.
func RecordBackendOutcomesAfter(ctx context.Context, path string, after int64) (int64, error) {
	var head int64
	err := policy.RecordBackendOutcomesWith(ctx, path, func(r *store.Reader) ([]policy.BackendOutcome, error) {
		var err error
		head, err = r.EventHeadSeq()
		if err != nil || (after > 0 && head == after) {
			return nil, err
		}
		if after == 0 || head < after {
			return ReadBackendOutcomes(r)
		}
		out, _, _, err := policy.ReadBackendOutcomesAfter(r, after, func(r *store.Reader, out []policy.BackendOutcome, offered map[int64]bool) error {
			return ClassifyUnsavedBackendOutcomes(r, out, offered, nil)
		})
		return out, err
	}, infrastructureDetailFn)
	return head, err
}

// IsMissingWorktreeFailure reports whether a run ended because its worktree was
// missing or collected out from under it. That is a loop/worktree condition, not
// evidence that the backend is broken.
func IsMissingWorktreeFailure(r *store.Reader, rec run.Record, log string, termSeq int64) (bool, error) {
	if rec.State == run.StateExited && rec.ExitCode != nil && *rec.ExitCode == 0 {
		return false, nil
	}
	for _, text := range []string{rec.StderrTail, rec.EndingException, log, policy.RawLogTail(rec.ArtifactRefs)} {
		if HasMissingWorktreeDiagnostic(text) {
			return true, nil
		}
	}
	if r == nil || rec.RunID == "" || termSeq <= 0 || (rec.ItemID == "" && rec.LaneID == "") {
		return false, nil
	}
	var startSeq int64
	if err := r.QueryRow(
		`SELECT COALESCE(MIN(seq), 0) FROM events WHERE object_id = ? AND kind IN (?, ?, ?) AND seq < ?`,
		rec.RunID, runhistory.DispatchStartedKind, runhistory.DispatchStagedKind, run.AllocateKind, termSeq,
	).Scan(&startSeq); err != nil {
		return false, err
	}
	if startSeq == 0 {
		return false, nil
	}
	rows, err := r.Query(
		`SELECT payload FROM events WHERE kind = ? AND seq > ? AND seq < ? AND (object_id = ? OR json_extract(payload, '$.item_id') = ? OR json_extract(payload, '$.lane_id') = ?)`,
		worktreeCollectedKind, startSeq, termSeq, rec.ItemID, rec.ItemID, rec.LaneID,
	)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		var col struct {
			Deleted []string `json:"deleted"`
		}
		if err := json.Unmarshal(raw, &col); err == nil && slices.Contains(col.Deleted, "worktree") {
			return true, nil
		}
	}
	return false, rows.Err()
}

func HasMissingWorktreeDiagnostic(s string) bool {
	if s == "" {
		return false
	}
	lower := strings.ToLower(s)
	if strings.Contains(lower, "getcwd: cannot access parent directories") ||
		strings.Contains(lower, "error retrieving current directory") ||
		strings.Contains(lower, "unable to read current working directory") {
		return true
	}
	return strings.Contains(lower, "chdir ") && strings.Contains(lower, "no such file or directory")
}

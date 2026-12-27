package statedending

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const NodeExceptionKind = "drain.node-exception"

const (
	ExceptionKilled   = "killed"
	ExceptionStopped  = "stopped"
	ExceptionStalled  = "stalled"
	ExceptionLoopStop = "loop-stop"
)

func init() {
	if err := event.Register(NodeExceptionKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// IsProviderTimeoutError reports whether a provider error message represents a
// terminal provider timeout (HTTP header timeout, stream/body idle timeout, or
// upstream gateway/model timeout).
func IsProviderTimeoutError(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "request timeout") ||
		strings.Contains(lower, "body timeout") ||
		strings.Contains(lower, "und_err_body_timeout") ||
		strings.Contains(lower, "stream idle timeout") ||
		strings.Contains(lower, "header timeout") ||
		strings.Contains(lower, "modeltimeoutexception") ||
		strings.Contains(lower, "gateway timeout") ||
		strings.Contains(lower, "request timed out") ||
		strings.Contains(lower, "response headers timed out") ||
		strings.Contains(lower, "stream timed out") ||
		strings.Contains(lower, "streamidletimeoutms")
}

// IsProviderTimeoutRun reports whether rec ended with a terminal provider
// timeout or stream-silence stall, returning the structured detail message.
func IsProviderTimeoutRun(rec run.Record) (string, bool) {
	if rec.EndCause == run.EndProviderError && IsProviderTimeoutError(rec.ProviderError) {
		return strings.TrimSpace(rec.ProviderError), true
	}
	if rec.EndCause == run.EndStreamSilence {
		return run.EndStreamSilence, true
	}
	return "", false
}

// IsExceptionRun reports whether rec ended due to a machinery exception (killed,
// stopped, stalled, or loop-stopped) rather than a participant ending.
func IsExceptionRun(rec run.Record) (kind, observation string, ok bool) {
	switch rec.State {
	case run.StateTimedOut:
		return ExceptionStalled, fmt.Sprintf("state=%s end_cause=%s", rec.State, rec.EndCause), true
	case run.StateInterrupted:
		return ExceptionStopped, fmt.Sprintf("state=%s end_cause=%s", rec.State, rec.EndCause), true
	case run.StatePaused:
		return ExceptionStopped, "state=paused", true
	}
	if msg, isTimeout := IsProviderTimeoutRun(rec); isTimeout {
		return ExceptionStalled, "provider-timeout: " + msg, true
	}
	switch rec.EndCause {
	case run.EndLeaseReclaimed:
		return ExceptionKilled, "lease-reclaimed", true
	case run.EndSignal:
		if strings.EqualFold(rec.Signal, "SIGKILL") || strings.EqualFold(rec.Signal, "KILL") {
			return ExceptionKilled, "signal=" + rec.Signal, true
		}
		obs := "signal"
		if rec.Signal != "" {
			obs = "signal=" + rec.Signal
		}
		return ExceptionStopped, obs, true
	case run.EndInterrupted, run.EndRestart:
		return ExceptionStopped, rec.EndCause, true
	case run.EndTimeLimit, run.EndSettledIdle, run.EndBudgetExhausted:
		return ExceptionStalled, rec.EndCause, true
	case run.EndRepeatingCall:
		obs := "repeating-call"
		if rec.RepeatingCall != nil && rec.RepeatingCall.Tool != "" {
			obs = fmt.Sprintf("repeating-call:%s(%d)", rec.RepeatingCall.Tool, rec.RepeatingCall.Streak)
		}
		return ExceptionLoopStop, obs, true
	}
	if rec.ExitCode != nil && *rec.ExitCode == 124 {
		return ExceptionStalled, "adapter-wall-exit-124", true
	}
	return "", "", false
}

type nodeExceptionPayload struct {
	ItemID      string `json:"item_id"`
	Attempt     int    `json:"attempt"`
	NodeID      string `json:"node_id"`
	RunID       string `json:"run_id"`
	Kind        string `json:"kind"`
	Observation string `json:"observation"`
}

// RecordExceptionTx logs an exception against the running node without writing an
// ending to node_endings or incrementing any retry count.
func RecordExceptionTx(tx *store.Tx, itemID string, attempt int, nodeID, runID, kind, observation string, at time.Time) error {
	if _, err := tx.Exec(
		`INSERT INTO node_exceptions(item_id,attempt,node_id,run_id,kind,observation,recorded_at)
		 VALUES(?,?,?,?,?,?,?)`,
		itemID, attempt, nodeID, runID, kind, observation, at.UTC().UnixMilli(),
	); err != nil {
		return err
	}
	body, err := json.Marshal(nodeExceptionPayload{
		ItemID:      itemID,
		Attempt:     attempt,
		NodeID:      nodeID,
		RunID:       runID,
		Kind:        kind,
		Observation: observation,
	})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{
		Kind:       NodeExceptionKind,
		ObjectType: "node",
		ObjectID:   &runID,
		Payload:    body,
		At:         at.UTC(),
	})
	return err
}

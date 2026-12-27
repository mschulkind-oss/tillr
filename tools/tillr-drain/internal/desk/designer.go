package desk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-run/run"
)

// ChooseDesigner applies the dispatch table in docs/reference/tillr-designer-sessions.md, in order.
// Unknown cache retention is expired, never an invented five-minute lifetime.
func ChooseDesigner(d *LastDesigner, req *run.Request, at time.Time, previousAdapter string) (string, string) {
	session, reason, _ := ChooseDesignerChecked(d, req, at, previousAdapter)
	return session, reason
}

func ChooseDesignerChecked(d *LastDesigner, req *run.Request, at time.Time, previousAdapter string) (string, string, string) {
	if d == nil {
		return "", "no-designer", ""
	}
	if previousAdapter != "" {
		pausePath := filepath.Join(filepath.Dir(previousAdapter), "pause-kind")
		kind, err := os.ReadFile(pausePath)
		if err != nil {
			return "", "pause-kind-unreadable", fmt.Sprintf("%s: reading adapter pause-kind %s: %v", runhistory.ReasonAdapterRefused, pausePath, err)
		}
		if strings.TrimSpace(string(kind)) == run.PauseCannotResume {
			return "", "cannot-resume", ""
		}
	}
	if d.Backend != req.Backend || d.Model != req.Route() {
		return "", "seat-changed", ""
	}
	if d.Transcript == "" {
		return "", drainmodel.ReasonSessionLost, fmt.Sprintf("%s: recorded designer transcript path is empty", drainmodel.ReasonSessionLost)
	}
	info, err := os.Stat(d.Transcript)
	if err != nil {
		return "", drainmodel.ReasonSessionLost, fmt.Sprintf("%s: %s: %v", drainmodel.ReasonSessionLost, d.Transcript, err)
	}
	if !info.Mode().IsRegular() {
		return "", drainmodel.ReasonSessionLost, fmt.Sprintf("%s: %s is not a regular file", drainmodel.ReasonSessionLost, d.Transcript)
	}
	if info.Mode().Perm()&0444 == 0 {
		return "", drainmodel.ReasonSessionLost, fmt.Sprintf("%s: %s: permission denied", drainmodel.ReasonSessionLost, d.Transcript)
	}
	f, err := os.Open(d.Transcript)
	if err != nil {
		return "", drainmodel.ReasonSessionLost, fmt.Sprintf("%s: %s: %v", drainmodel.ReasonSessionLost, d.Transcript, err)
	}
	f.Close()
	last, err := time.Parse(time.RFC3339Nano, d.LastRequest)
	if err == nil && d.CacheLifetimeSeconds != nil && *d.CacheLifetimeSeconds > 0 && at.Before(last.Add(time.Duration(*d.CacheLifetimeSeconds)*time.Second)) {
		return d.SessionID, "resumed-warm", ""
	}
	if d.ContextTokens != nil && *d.ContextTokens > 40000 && CompactStep(req) != "" {
		return d.SessionID, "resumed-compacted", ""
	}
	return d.SessionID, "resumed-expired", ""
}

func CompactStep(req *run.Request) string {
	bin, _ := CompactCommand(req, "", os.Getenv)
	return bin
}

// CompactCommand reads TILLR_RUN_BIN through getEnv (os.Getenv when nil).
func CompactCommand(req *run.Request, runBin string, getEnv func(string) string) (string, []string) {
	if getEnv == nil {
		getEnv = os.Getenv
	}
	if req == nil || len(req.Command) == 0 {
		return "", nil
	}
	path := filepath.Join(filepath.Dir(req.Command[0]), "compact")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0111 != 0 {
		return path, nil
	}
	if filepath.Base(req.Command[0]) == "run-pi" {
		if envBin := strings.TrimSpace(getEnv("TILLR_RUN_BIN")); envBin != "" {
			return envBin, []string{"pi-compact"}
		}
		if runBin != "" {
			return runBin, []string{"pi-compact"}
		}
		return "tillr-run", []string{"pi-compact"}
	}
	return "", nil
}

type DesignerCompaction struct {
	TokensBefore *int     `json:"tokens_before"`
	TokensAfter  *int     `json:"tokens_after"`
	Tokens       *int64   `json:"tokens"`
	CostUSD      *float64 `json:"cost_usd"`
	Skipped      bool     `json:"skipped,omitempty"`
	Reason       string   `json:"reason,omitempty"`
}

// ResumeFacts are the Decision fields FailedDesignerResume reads.
type ResumeFacts struct {
	SessionTurn            bool
	ReadOnlyGroup          string
	QuotaSingleRun         bool
	WorkerSessionReason    string
	InfrastructureFrom     string
	DesignContinuationFrom string
	DesignerReason         string
	DesignerSessionID      string
}

// A partial model answer (including tool calls) is already a response. Never
// replay it as though no work happened. Error-only assistant messages are not answers.
func FailedDesignerResume(d ResumeFacts, rec run.Record) (bool, error) {
	workerTurn := d.SessionTurn && d.WorkerSessionReason == "resumed-worker"
	infraTurn := workerTurn && d.InfrastructureFrom != ""
	designTurn := d.DesignContinuationFrom != "" && d.SessionTurn
	// A quota continuation resumes the session staged for the attempt. A run paused
	// before its harness took a first turn has that id but no conversation behind it,
	// so only the harness's explicit missing-conversation diagnostic counts here.
	quotaTurn := rec.Resumed && d.QuotaSingleRun && !strings.HasPrefix(d.DesignerReason, "resumed-") && !workerTurn && !designTurn
	if (!strings.HasPrefix(d.DesignerReason, "resumed-") && !workerTurn && !designTurn && !quotaTurn) || rec.ExitCode == nil || *rec.ExitCode == 0 || rec.State != run.StateExited {
		return false, nil
	}
	if _, ok := statedending.IsProviderTimeoutRun(rec); ok || rec.EndCause == run.EndAdapterFault {
		return false, nil
	}
	if (workerTurn || designTurn || quotaTurn) && rec.EndCause != run.EndNormalExit && !(infraTurn && rec.EndCause == run.EndProviderError) {
		return false, nil
	}
	sessionID := d.DesignerSessionID
	if quotaTurn || infraTurn {
		sessionID = ""
		for _, ref := range rec.ArtifactRefs {
			if ref.Kind == "lane-root" {
				// Staging writes the session id into the run's own node directory when the run is
				// isolated (a parallel writer), and into the lane directory otherwise. The lane
				// directory is shared, so for an isolated infrastructure turn it can hold another
				// run's id: read the node directory first, and fall back to the lane.
				dirs := []string{ref.Ref}
				if infraTurn && d.ReadOnlyGroup != "" {
					dirs = []string{run.NodeDir(ref.Ref, rec.RunID)}
				} else if infraTurn {
					dirs = []string{run.NodeDir(ref.Ref, rec.RunID), ref.Ref}
				}
				for _, dir := range dirs {
					id, err := run.ReadSessionID(dir)
					if err != nil {
						return false, err
					}
					sessionID = id
					if sessionID != "" {
						break
					}
				}
			}
		}
		if sessionID == "" {
			return false, nil
		}
	}
	explicit := designTurn || quotaTurn || infraTurn
	sawLog, missingSession := false, explicit && MissingDesignSessionDiagnostic(rec.StderrTail, sessionID)
	for _, ref := range rec.ArtifactRefs {
		if ref.Kind != "log" {
			continue
		}
		sawLog = true
		f, err := os.Open(ref.Ref)
		if err != nil {
			return false, err
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 64<<10), 16<<20)
		response := false
		for scan.Scan() {
			if explicit && MissingDesignSessionDiagnostic(scan.Text(), sessionID) {
				missingSession = true
			}
			var e struct {
				Type    string `json:"type"`
				Message struct {
					Role       string            `json:"role"`
					StopReason string            `json:"stopReason"`
					Content    []json.RawMessage `json:"content"`
				} `json:"message"`
				AssistantMessageEvent struct {
					Type string `json:"type"`
				} `json:"assistantMessageEvent"`
			}
			if json.Unmarshal(scan.Bytes(), &e) != nil {
				continue
			}
			if e.Type == "message_update" {
				switch e.AssistantMessageEvent.Type {
				case "text_delta", "thinking_delta", "toolcall_delta", "text_end", "thinking_end", "toolcall_end":
					response = true
				}
			}
			if (e.Type == "turn_end" || e.Type == "message_end" || e.Type == "assistant") && e.Message.Role == "assistant" {
				for _, raw := range e.Message.Content {
					var content struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						Thinking string `json:"thinking"`
						Data     string `json:"data"`
					}
					if json.Unmarshal(raw, &content) != nil {
						continue
					}
					if content.Text != "" || content.Thinking != "" || content.Data != "" || content.Type == "toolCall" || content.Type == "tool_use" {
						response = true
					}
				}
			}
		}
		err = scan.Err()
		f.Close()
		if err != nil {
			return false, err
		}
		if response {
			return false, nil
		}
	}
	if explicit {
		return missingSession, nil
	}
	return sawLog, nil
}

// MissingDesignSessionDiagnostic matches explicit harness diagnostics, not the absence of a model response.
// Pi opens a session by its `<timestamp>_<session-id>.jsonl` transcript; an ENOENT on that file
// is the same missing session.
func MissingDesignSessionDiagnostic(line, id string) bool {
	if id == "" {
		return false
	}
	if strings.Contains(line, "No session found matching '"+id+"'") || strings.Contains(line, "No conversation found with session ID: "+id) {
		return true
	}
	return strings.Contains(line, "ENOENT") && strings.Contains(line, "_"+id+".jsonl")
}

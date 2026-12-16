package liverun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// Outcome classifies a single live-check execution.
type Outcome string

const (
	OutcomePass        Outcome = "pass"
	OutcomeFail        Outcome = "fail"
	OutcomeUnavailable Outcome = "error"
	OutcomeStalled     Outcome = "stalled"
)

// RunRequest describes one live-check invocation on a checked-out commit.
type RunRequest struct {
	Root      string
	Worktree  string
	ChecksDir string
	Check     LiveCheckDecl
	CommitSHA string
}

// RunResult is the classified output of a live-check execution.
type RunResult struct {
	Outcome    Outcome
	ExitCode   int
	DurationMS int64
	RawOutput  string
	Detail     string
}

// RunFunc executes one live check against an already-checked-out worktree.
type RunFunc func(ctx context.Context, req RunRequest) RunResult

// DefaultRunner returns the standard RunFunc that invokes
// `tillr-gate checks --live --only <id> --head <sha> --worktree <dir> --logs <dir>`.
func DefaultRunner(gateProgram string) RunFunc {
	if strings.TrimSpace(gateProgram) == "" {
		gateProgram = "tillr-gate"
	}
	return func(ctx context.Context, req RunRequest) RunResult {
		started := time.Now()
		tmpLogs, err := os.MkdirTemp("", "tillr-live-logs-*")
		if err != nil {
			return RunResult{
				Outcome:    OutcomeUnavailable,
				ExitCode:   4,
				DurationMS: time.Since(started).Milliseconds(),
				Detail:     fmt.Sprintf("creating temp logs dir: %v", err),
				RawOutput:  err.Error(),
			}
		}
		defer os.RemoveAll(tmpLogs)

		args := []string{
			"checks", "--live",
			"--only", req.Check.ID,
			"--head", req.CommitSHA,
			"--worktree", req.Worktree,
			"--logs", tmpLogs,
		}
		if strings.TrimSpace(req.ChecksDir) != "" {
			args = append(args, "--checks", req.ChecksDir)
		}
		cmd := exec.CommandContext(ctx, gateProgram, args...)
		subprocenv.WorkerIsolated(nil).Apply(cmd)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		runErr := cmd.Run()
		durMS := time.Since(started).Milliseconds()

		exitCode := 0
		if runErr != nil {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				exitCode = 4
			}
		}

		rawLogs := collectLogs(tmpLogs, stdout.String(), stderr.String())
		unavailCode := req.Check.UnavailableExitCode
		if unavailCode <= 0 {
			unavailCode = 75
		}

		outcome, detail := classifyGateOutput(req.Check.ID, stdout.Bytes(), exitCode, unavailCode, runErr)
		return RunResult{
			Outcome:    outcome,
			ExitCode:   exitCode,
			DurationMS: durMS,
			RawOutput:  rawLogs,
			Detail:     detail,
		}
	}
}

func collectLogs(tmpLogs, stdout, stderr string) string {
	var b strings.Builder
	entries, err := os.ReadDir(tmpLogs)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			raw, readErr := os.ReadFile(filepath.Join(tmpLogs, e.Name()))
			if readErr == nil && len(raw) > 0 {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.Write(raw)
			}
		}
	}
	if strings.TrimSpace(stderr) != "" {
		if b.Len() > 0 {
			b.WriteString("\n--- stderr ---\n")
		}
		b.WriteString(stderr)
	}
	if b.Len() == 0 && strings.TrimSpace(stdout) != "" {
		b.WriteString(stdout)
	}
	return b.String()
}

func classifyGateOutput(checkID string, stdout []byte, exitCode, unavailCode int, runErr error) (Outcome, string) {
	// Parse tillr-gate's JSON verdict envelope if present.
	var env struct {
		Payload struct {
			Result string `json:"result"`
			Checks []struct {
				Result string `json:"result"`
				Detail string `json:"detail"`
				Cause  string `json:"cause"`
			} `json:"checks"`
		} `json:"payload"`
	}
	if len(bytes.TrimSpace(stdout)) > 0 && json.Unmarshal(stdout, &env) == nil && len(env.Payload.Checks) > 0 {
		ch := env.Payload.Checks[0]
		if ch.Detail == string(checkresult.DetailStalled) || ch.Result == string(checkresult.DetailStalled) {
			return OutcomeStalled, firstNonEmpty(ch.Cause, ch.Detail, "live check stalled")
		}
		classified := drainmodel.ClassifyCheck(checkresult.Observation{
			Check:  checkID,
			Source: checkresult.ResultWord,
			Word:   ch.Result,
		})
		switch classified.Outcome {
		case checkresult.Pass:
			if runErr == nil {
				return OutcomePass, ""
			}
		case checkresult.Fail:
			return OutcomeFail, firstNonEmpty(ch.Cause, ch.Detail, "live check failed")
		case checkresult.Unknown, checkresult.Unavailable:
			if classified.Detail == checkresult.DetailStalled {
				return OutcomeStalled, firstNonEmpty(ch.Cause, ch.Detail, "live check stalled")
			}
			return OutcomeUnavailable, firstNonEmpty(ch.Cause, ch.Detail, "live environment unavailable")
		}
	}

	if exitCode == unavailCode || exitCode == 75 {
		return OutcomeUnavailable, fmt.Sprintf("live environment unavailable (exit %d)", exitCode)
	}
	exitCopy := exitCode
	classified := drainmodel.ClassifyCheck(checkresult.Observation{
		Check:        checkID,
		Source:       checkresult.BinaryProgram,
		ExitCode:     &exitCopy,
		ProcessError: runErr != nil && exitCode == 4,
	})
	switch classified.Outcome {
	case checkresult.Pass:
		if runErr == nil {
			return OutcomePass, ""
		}
		return OutcomeUnavailable, runErr.Error()
	case checkresult.Fail:
		return OutcomeFail, fmt.Sprintf("live check failed (exit %d)", exitCode)
	default:
		if classified.Detail == checkresult.DetailStalled || exitCode == 6 {
			return OutcomeStalled, fmt.Sprintf("live check stalled (exit %d)", exitCode)
		}
		return OutcomeUnavailable, fmt.Sprintf("live environment unavailable (exit %d)", exitCode)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

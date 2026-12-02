package ciwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/settings"
)

const (
	maxProbeStdoutBytes = 4 * 1024 * 1024
	maxProbeStderrBytes = 64 * 1024
	maxStderrExcerpt    = 1024
)

var (
	validInFlightStatuses = map[string]bool{
		"queued":      true,
		"in_progress": true,
		"waiting":     true,
		"pending":     true,
	}
	validConclusions = map[string]bool{
		"success":         true,
		"failure":         true,
		"cancelled":       true,
		"skipped":         true,
		"timed_out":       true,
		"action_required": true,
		"neutral":         true,
	}
)

// ProbeOutput is the JSON schema emitted on stdout by a [[ci.target]] command.
type ProbeOutput struct {
	Runs []ProbeRun `json:"runs"`
}

// ProbeRun describes one workflow run reported by the probe command.
type ProbeRun struct {
	RunID          string       `json:"run_id"`
	Workflow       string       `json:"workflow"`
	Status         string       `json:"status"`
	Conclusion     string       `json:"conclusion"`
	URL            string       `json:"url"`
	StartedAt      string       `json:"started_at"`
	CompletedAt    string       `json:"completed_at"`
	FailingJob     string       `json:"failing_job"`
	FailingStep    string       `json:"failing_step"`
	FailingJobs    []FailingJob `json:"failing_jobs"`
	FailureSummary string       `json:"failure_summary"`
	Log            string       `json:"log"`
}

// ProbeError describes a probe execution or schema validation failure.
type ProbeError struct {
	ExitCode      int
	Reason        string
	StderrExcerpt string
}

func (e *ProbeError) Error() string {
	if e.StderrExcerpt != "" {
		return fmt.Sprintf("%s (exit %d): %s", e.Reason, e.ExitCode, e.StderrExcerpt)
	}
	return fmt.Sprintf("%s (exit %d)", e.Reason, e.ExitCode)
}

// RunProbe executes target.Command directly (no shell) with bounded stdout/stderr
// and timeout, and strictly validates its JSON output.
func RunProbe(ctx context.Context, root string, target settings.CITarget, commitSHA string) (ProbeOutput, *ProbeError) {
	stdout, pErr := runProbeCmd(ctx, root, target.Command, target.ProbeTimeoutSeconds, maxProbeStdoutBytes, map[string]string{
		"GIT_TERMINAL_PROMPT":    "0",
		"TILLR_CI_TARGET":        target.Name,
		"TILLR_CI_PUBLISHED_REF": target.PublishedRef,
		"TILLR_CI_COMMIT":        commitSHA,
	})
	if pErr != nil {
		return ProbeOutput{}, pErr
	}
	var out ProbeOutput
	dec := json.NewDecoder(bytes.NewReader(stdout))
	if err := dec.Decode(&out); err != nil {
		return ProbeOutput{}, &ProbeError{
			ExitCode: 0,
			Reason:   fmt.Sprintf("invalid probe JSON: %v", err),
		}
	}
	// Ensure no trailing non-whitespace tokens after the JSON object.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return ProbeOutput{}, &ProbeError{
			ExitCode: 0,
			Reason:   "invalid probe JSON: trailing data after JSON object",
		}
	}
	if out.Runs == nil {
		return ProbeOutput{}, &ProbeError{
			ExitCode: 0,
			Reason:   `invalid probe JSON: missing "runs" array`,
		}
	}
	for i, run := range out.Runs {
		if strings.TrimSpace(run.RunID) == "" {
			return ProbeOutput{}, &ProbeError{
				ExitCode: 0,
				Reason:   fmt.Sprintf("invalid probe JSON: runs[%d].run_id is empty", i),
			}
		}
		if run.Status == "completed" {
			if !validConclusions[run.Conclusion] {
				return ProbeOutput{}, &ProbeError{
					ExitCode: 0,
					Reason:   fmt.Sprintf("unknown conclusion %q for run %s", run.Conclusion, run.RunID),
				}
			}
		} else if !validInFlightStatuses[run.Status] {
			return ProbeOutput{}, &ProbeError{
				ExitCode: 0,
				Reason:   fmt.Sprintf("unknown status %q for run %s", run.Status, run.RunID),
			}
		}
	}
	return out, nil
}

// FetchRunLog executes target.LogCommand directly (no shell) to retrieve failure logs.
func FetchRunLog(ctx context.Context, root string, target settings.CITarget, commitSHA string, run ProbeRun) (string, *ProbeError) {
	if len(target.LogCommand) == 0 {
		return "", nil
	}
	maxOut := target.MaxLogBytes * 2
	if maxOut < maxProbeStdoutBytes {
		maxOut = maxProbeStdoutBytes
	}
	stdout, pErr := runProbeCmd(ctx, root, target.LogCommand, target.ProbeTimeoutSeconds, maxOut, map[string]string{
		"GIT_TERMINAL_PROMPT":    "0",
		"TILLR_CI_TARGET":        target.Name,
		"TILLR_CI_PUBLISHED_REF": target.PublishedRef,
		"TILLR_CI_COMMIT":        commitSHA,
		"TILLR_CI_RUN_ID":        run.RunID,
		"TILLR_CI_WORKFLOW":      run.Workflow,
		"TILLR_CI_JOB":           run.FailingJob,
		"TILLR_CI_STEP":          run.FailingStep,
	})
	if pErr != nil {
		return "", pErr
	}
	return string(stdout), nil
}

func runProbeCmd(ctx context.Context, root string, argv []string, timeoutSeconds, maxStdout int64, envOverrides map[string]string) ([]byte, *ProbeError) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return nil, &ProbeError{ExitCode: -1, Reason: "empty probe command"}
	}
	timeout := time.Duration(timeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = time.Duration(settings.DefaultCIProbeTimeoutSeconds) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	if root != "" {
		cmd.Dir = root
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := procgroup.Kill(cmd.Process.Pid); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return nil
	}
	cmd.Env = mergeEnv(os.Environ(), envOverrides)
	stdout := &limitedBuffer{limit: maxStdout}
	stderr := &limitedBuffer{limit: maxProbeStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	excerpt := ScrubSecrets(strings.TrimSpace(stderr.buf.String()))
	if len(excerpt) > maxStderrExcerpt {
		excerpt = excerpt[:maxStderrExcerpt]
	}
	if err != nil {
		code := 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, &ProbeError{
				ExitCode:      -1,
				Reason:        fmt.Sprintf("probe command timed out after %s", timeout),
				StderrExcerpt: excerpt,
			}
		} else {
			return nil, &ProbeError{
				ExitCode:      -1,
				Reason:        fmt.Sprintf("probe command failed to start: %v", err),
				StderrExcerpt: excerpt,
			}
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, &ProbeError{
				ExitCode:      code,
				Reason:        fmt.Sprintf("probe command timed out after %s", timeout),
				StderrExcerpt: excerpt,
			}
		}
		return nil, &ProbeError{
			ExitCode:      code,
			Reason:        fmt.Sprintf("probe command exited %d", code),
			StderrExcerpt: excerpt,
		}
	}
	if stdout.truncated {
		return nil, &ProbeError{
			ExitCode:      0,
			Reason:        fmt.Sprintf("probe stdout exceeded %d bytes", maxStdout),
			StderrExcerpt: excerpt,
		}
	}
	return stdout.buf.Bytes(), nil
}

func mergeEnv(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]bool, len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if ok {
			if val, replaced := overrides[k]; replaced {
				if !seen[k] {
					out = append(out, k+"="+val)
					seen[k] = true
				}
				continue
			}
		}
		out = append(out, entry)
	}
	for k, v := range overrides {
		if !seen[k] {
			out = append(out, k+"="+v)
		}
	}
	return out
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int64
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.limit <= 0 {
		l.truncated = true
		return len(p), nil
	}
	rem := l.limit - int64(l.buf.Len())
	if rem <= 0 {
		l.truncated = true
		return len(p), nil
	}
	if int64(len(p)) > rem {
		l.buf.Write(p[:rem])
		l.truncated = true
		return len(p), nil
	}
	l.buf.Write(p)
	return len(p), nil
}

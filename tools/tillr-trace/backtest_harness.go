package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// MultiHarnessRunner dispatches candidate runs across pi, claude, codex, and agy
// inside isolated worktrees and staged temporary HOME environments.
type MultiHarnessRunner struct {
	Bins map[string]string
}

func (r MultiHarnessRunner) binFor(harness string) string {
	h := strings.ToLower(strings.TrimSpace(harness))
	if h == "" {
		h = "pi"
	}
	if b := strings.TrimSpace(r.Bins[h]); b != "" {
		return b
	}
	if h == "pi" {
		if found, err := exec.LookPath("pi"); err == nil {
			return found
		}
		return "pi"
	}
	return resolveHarnessBinary(h)
}

func (r MultiHarnessRunner) RunCase(ctx context.Context, job BacktestJob) BacktestOutcome {
	h := strings.ToLower(strings.TrimSpace(job.Candidate.Harness))
	if h == "" || h == "pi" {
		return PiRunner{Bin: r.binFor("pi")}.RunCase(ctx, job)
	}
	switch h {
	case "claude":
		return r.runClaude(ctx, job)
	case "codex":
		return r.runCodex(ctx, job)
	case "agy":
		return r.runAgy(ctx, job)
	default:
		return BacktestOutcome{Status: "failed", Error: "unsupported harness: " + h}
	}
}

func (r MultiHarnessRunner) runClaude(ctx context.Context, job BacktestJob) BacktestOutcome {
	promptBytes, err := os.ReadFile(job.PromptFile)
	if err != nil {
		return BacktestOutcome{Status: "failed", Error: err.Error()}
	}
	// Claude Code requires --verbose for stream-json in print mode.
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if job.Candidate.Model != "" {
		args = append(args, "--model", job.Candidate.Model)
	}
	if job.Candidate.Effort != "" {
		args = append(args, "--effort", job.Candidate.Effort)
	}
	// A headless cell cannot answer permission prompts. Bypass them in the
	// isolated replay and explicitly name its checkout and scratch directories.
	args = append(args, "--strict-mcp-config", "--dangerously-skip-permissions")
	var allowedDirs []string
	if job.Worktree != "" {
		allowedDirs = append(allowedDirs, job.Worktree)
	}
	if job.ScratchDir != "" {
		allowedDirs = append(allowedDirs, job.ScratchDir)
	}
	if len(allowedDirs) > 0 {
		args = append(args, "--add-dir")
		args = append(args, allowedDirs...)
	}
	// --add-dir is variadic, so terminate option parsing before the prompt.
	args = append(args, "--", string(promptBytes))
	return runHarnessCLI(ctx, r.binFor("claude"), args, job, []string{"YOLO_NO_LAUNCH_FLAGS=1"}, parseBacktestStreamJSON)
}

func (r MultiHarnessRunner) runCodex(ctx context.Context, job BacktestJob) BacktestOutcome {
	promptBytes, err := os.ReadFile(job.PromptFile)
	if err != nil {
		return BacktestOutcome{Status: "failed", Error: err.Error()}
	}
	args := []string{"exec"}
	if job.Candidate.Model != "" {
		args = append(args, "-m", job.Candidate.Model)
	}
	if job.Candidate.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+job.Candidate.Effort)
	}
	if job.Worktree != "" {
		args = append(args, "-C", job.Worktree)
	}
	args = append(args, "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--json", string(promptBytes))
	return runHarnessCLI(ctx, r.binFor("codex"), args, job, nil, parseBacktestCodexJSONL)
}

func (r MultiHarnessRunner) runAgy(ctx context.Context, job BacktestJob) BacktestOutcome {
	args := []string{"--input-format", "text", "--output-format", "stream-json"}
	if job.Candidate.Model != "" {
		args = append(args, "--model", job.Candidate.Model)
	}
	if job.Candidate.Effort != "" {
		args = append(args, "--effort", job.Candidate.Effort)
	}
	args = append(args, "--dangerously-skip-permissions", "--disable-slash-commands")
	return runHarnessCLI(ctx, r.binFor("agy"), args, job, []string{"YOLO_NO_LAUNCH_FLAGS=1"}, parseBacktestStreamJSON)
}

func runHarnessCLI(
	ctx context.Context,
	bin string,
	args []string,
	job BacktestJob,
	extraEnv []string,
	parse func([]byte) backtestStream,
) BacktestOutcome {
	artifact, err := os.Create(job.ArtifactFile)
	if err != nil {
		return BacktestOutcome{Status: "failed", Error: err.Error()}
	}
	defer artifact.Close()

	env := job.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	env = append(append([]string(nil), env...), extraEnv...)

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = job.Worktree
	cmd.Env = env
	if f, err := os.Open(job.PromptFile); err == nil {
		defer f.Close()
		cmd.Stdin = f
	}
	cmd.Stdout = artifact
	start := time.Now()
	runErr := cmd.Run()
	wall := time.Since(start).Milliseconds()

	raw, _ := os.ReadFile(job.ArtifactFile)
	stream := parse(raw)
	out := BacktestOutcome{
		Verdict: stream.Verdict,
		Error:   stream.Error,
		CostUSD: stream.CostUSD,
		Tokens:  stream.Tokens,
		WallMS:  wall,
	}
	if out.Verdict == "" && stream.Error == "" {
		out.Verdict = backtestSubstantiveVerdict(stream.finalText)
	}
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		out.Status = "timeout"
		out.Verdict = ""
	case stream.Error != "":
		out.Status = "error"
	case stream.Verdict == "BLOCKED":
		out.Status = "blocked"
	case stream.Verdict == "":
		out.Status = "no-footer"
		if runErr != nil {
			out.Status = "failed"
		}
	default:
		out.Status = "ok"
	}
	return out
}

// parseBacktestStreamJSON parses claude / agy stream-json JSONL output.
func parseBacktestStreamJSON(raw []byte) backtestStream {
	var s backtestStream
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			Type         string          `json:"type"`
			Event        string          `json:"event"`
			Result       json.RawMessage `json:"result"`
			IsError      bool            `json:"is_error"`
			CostUSD      float64         `json:"cost_usd"`
			TotalCostUSD float64         `json:"total_cost_usd"`
			Message      *struct {
				Role    string `json:"role"`
				Model   string `json:"model"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
			Usage *struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
				TotalTokens  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if ev.Message != nil && ev.Message.Role == "assistant" {
			if s.Model == "" && ev.Message.Model != "" {
				s.Model = ev.Message.Model
			}
			var parts []string
			for _, p := range ev.Message.Content {
				if p.Type == "text" && p.Text != "" {
					parts = append(parts, p.Text)
				}
			}
			if len(parts) > 0 {
				s.finalText = strings.Join(parts, "\n")
			}
		}
		if ev.Type == "result" || ev.Event == "result" {
			var resultText string
			if len(ev.Result) > 0 && ev.Result[0] == '"' {
				_ = json.Unmarshal(ev.Result, &resultText)
			} else if len(ev.Result) > 0 && ev.Result[0] == '{' {
				var agyRes struct {
					Status       string  `json:"status"`
					Response     string  `json:"response"`
					Error        string  `json:"error"`
					CostUSD      float64 `json:"cost_usd"`
					TotalCostUSD float64 `json:"total_cost_usd"`
					Usage        *struct {
						InputTokens  int64 `json:"input_tokens"`
						OutputTokens int64 `json:"output_tokens"`
						TotalTokens  int64 `json:"total_tokens"`
					} `json:"usage"`
				}
				if json.Unmarshal(ev.Result, &agyRes) == nil {
					if agyRes.Response != "" {
						resultText = agyRes.Response
					}
					if agyRes.Status != "" && !strings.EqualFold(agyRes.Status, "SUCCESS") {
						s.Error = agyRes.Error
						if s.Error == "" {
							s.Error = "stream-json result status=" + agyRes.Status
						}
					}
					if agyRes.TotalCostUSD > 0 {
						s.CostUSD = agyRes.TotalCostUSD
					} else if agyRes.CostUSD > 0 {
						s.CostUSD = agyRes.CostUSD
					}
					if agyRes.Usage != nil {
						if agyRes.Usage.TotalTokens > 0 {
							s.Tokens = agyRes.Usage.TotalTokens
						} else {
							s.Tokens = agyRes.Usage.InputTokens + agyRes.Usage.OutputTokens
						}
					}
				}
			}
			if resultText != "" {
				s.finalText = resultText
			}
			if ev.IsError {
				s.Error = resultText
				if s.Error == "" {
					s.Error = "stream-json result is_error=true"
				}
			}
			if ev.TotalCostUSD > 0 {
				s.CostUSD = ev.TotalCostUSD
			} else if ev.CostUSD > 0 {
				s.CostUSD = ev.CostUSD
			}
			if ev.Usage != nil {
				if ev.Usage.TotalTokens > 0 {
					s.Tokens = ev.Usage.TotalTokens
				} else {
					s.Tokens = ev.Usage.InputTokens + ev.Usage.OutputTokens
				}
			}
		}
	}
	s.Verdict = backtestVerdictFromText(s.finalText)
	if s.Error != "" {
		s.Verdict = ""
	}
	return s
}

// parseBacktestCodexJSONL parses `codex exec --json` JSONL output.
func parseBacktestCodexJSONL(raw []byte) backtestStream {
	var s backtestStream
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Item *struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage *struct {
				InputTokens  int64 `json:"input_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "turn.completed":
			if ev.Usage != nil {
				s.Tokens += ev.Usage.InputTokens + ev.Usage.OutputTokens
			}
		case "item.completed":
			if ev.Item != nil && ev.Item.Type == "agent_message" && ev.Item.Text != "" {
				s.finalText = ev.Item.Text
			}
		}
	}
	s.Verdict = backtestVerdictFromText(s.finalText)
	return s
}

// resolveHarnessBinary resolves a bare binary name on PATH, skipping
// $HOME-dependent lazy launchers under .yolo/bin/launch when a direct binary exists.
func resolveHarnessBinary(bin string) string {
	if bin == "" || strings.ContainsRune(bin, filepath.Separator) {
		return bin
	}
	found, err := exec.LookPath(bin)
	if err != nil {
		return bin
	}
	if !strings.Contains(filepath.ToSlash(found), "/.yolo/bin/launch/") {
		return found
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || strings.Contains(filepath.ToSlash(dir), "/.yolo/bin/launch") {
			continue
		}
		candidate := filepath.Join(dir, bin)
		info, statErr := os.Stat(candidate)
		if statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return found
}

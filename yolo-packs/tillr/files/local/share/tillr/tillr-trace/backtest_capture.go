package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Backtest isolation and capture (TILLR-300). A replayed case must not see the
// live repository's run refs or its .tillr/ state, and must not be pointed at a
// live lane worktree. Each cell therefore gets a standalone checkout of its
// historical replay commit, and the prompt names that checkout instead of the
// lane path.
// After the cell, the checkout's commit state, its diff against base_sha and the
// objective check commands in its tool stream are recorded on the cell.

// backtestLanePath matches a historical live lane or item worktree path, with
// any absolute prefix, such as /repo/.tillr/lanes/<id>/worktree.
var backtestLanePath = regexp.MustCompile("(?:/[^\\s`'\"()<>]*)?\\.tillr/(?:lanes|items)/[^/\\s`'\"()<>]+/worktree")

// backtestLoopArtifacts matches a historical live run artifacts directory, such as
// /repo/.tillr/loop/<run-id>/artifacts. A replayed brief that writes there would
// write into the live store.
var backtestLoopArtifacts = regexp.MustCompile("(?:/[^\\s`'\"()<>]*)?\\.tillr/loop/[^/\\s`'\"()<>]+/artifacts\\b")

// backtestReplayInput matches read-only workflow inputs staged by the drain in a
// loop run directory or an older lane scratch directory. Only these known
// inputs are copied into the isolated replay; other scratch paths remain outputs.
var backtestReplayInput = regexp.MustCompile("(?:/[^\\s`'\"()<>]*)?\\.tillr/(?:loop/[^/\\s`'\"()<>]+|lanes/[^/\\s`'\"()<>]+/scratch/[^/\\s`'\"()<>]+)/(?:conflict\\.json|statement\\.md)\\b")

// backtestReviewProtocolNote is appended to a replayed review brief. It states
// which footer each review verdict must end with, because a rejection that ends
// with RESULT: done scores as an approval.
const backtestReviewProtocolNote = "Benchmark protocol: end with `RESULT: done` only to APPROVE the candidate, `RESULT: failed` to REQUEST CHANGES or REJECT it, and `RESULT: blocked` only if the review cannot be completed."

// backtestPlanSeatNote is appended to a replayed plan brief. Historical plan briefs
// carry build-seat report shapes, so the read-only contract is restated last.
const backtestPlanSeatNote = "## Benchmark plan-seat reminder\n\nThis is a read-only `plan` seat. Do NOT edit or commit repository code. Inspect the tree, write the concise plan or report a real `OBSTACLE: definition` or `OBSTACLE: trunk`, and end with `RESULT: done` or `RESULT: blocked`."

// backtestBuildSeatNote is appended to a replayed build brief. The benchmark omits
// the land and obstacle tools, so the builder must commit and end with a footer.
const backtestBuildSeatNote = "## Benchmark build-seat ending\n\nThe `land` and `obstacle` tools are NOT available in this benchmark. Make one clean commit on this branch with your change, leave no uncommitted files, then end your final message with `RESULT: done`. If you cannot finish, write an `OBSTACLE: <kind>` line and end with `RESULT: blocked`."

// backtestBenchmarkIdentity is the git author and committer a benchmark build
// cell commits under, so a missing identity is not a builder obstacle.
const (
	backtestBenchmarkName  = "tillr-trace benchmark"
	backtestBenchmarkEmail = "tillr-trace-benchmark@example.invalid"
)

// backtestBuildSeatEnv is the extra environment for a build-seat cell: a git
// identity for author and committer, and the progress file path. Other seats get nil.
func backtestBuildSeatEnv(seat, progressFile string) []string {
	if !strings.EqualFold(seat, "build") {
		return nil
	}
	return []string{
		"GIT_AUTHOR_NAME=" + backtestBenchmarkName,
		"GIT_AUTHOR_EMAIL=" + backtestBenchmarkEmail,
		"GIT_COMMITTER_NAME=" + backtestBenchmarkName,
		"GIT_COMMITTER_EMAIL=" + backtestBenchmarkEmail,
		"TILLR_PROGRESS_FILE=" + progressFile,
	}
}

// backtestReadOnlyTools is the pi --tools allowlist for read-only seats: no edit or write.
const backtestReadOnlyTools = "read,grep,find,ls,bash"

// backtestReadOnlySeat reports whether a seat is restricted to read tools in replay.
func backtestReadOnlySeat(seat string) bool {
	return strings.EqualFold(seat, "review") || strings.EqualFold(seat, "plan")
}

// backtestCheckCommand names the commands whose exit codes count as objective
// verification in a replayed stream.
var backtestCheckCommand = regexp.MustCompile(`\b(go test|go vet|just|vantage-check|pytest|npm test|cargo test|make test|repo-gate)\b`)

const (
	backtestCheckOutputLimit = 1024
	backtestInlineDiffLimit  = 64 << 10
	backtestCheckCommandMax  = 200
)

// BacktestCheckOutput is one objective check command the candidate ran. Output
// is the tail of its text result, bounded to backtestCheckOutputLimit bytes.
type BacktestCheckOutput struct {
	Command  string `json:"command"`
	ExitCode *int   `json:"exit_code"`
	IsError  bool   `json:"is_error"`
	Output   string `json:"output"`
}

// rewriteBacktestPrompt points every historical lane or item worktree path in a
// replayed prompt at the isolated checkout.
func rewriteBacktestPrompt(prompt, worktree string) string {
	return backtestLanePath.ReplaceAllLiteralString(prompt, worktree)
}

// frameBacktestBrief prepares the brief a candidate receives for one cell. Live
// lane paths point at the isolated checkout, live run artifacts directories point
// at the cell's scratch directory, and a review brief gets the verdict protocol.
func frameBacktestBrief(c BacktestCase, worktree, scratch string) string {
	brief := backtestLoopArtifacts.ReplaceAllLiteralString(rewriteBacktestPrompt(c.Prompt, worktree), scratch)
	if c.Seat == "review" {
		brief += "\n\n" + backtestReviewProtocolNote + "\n"
	}
	if strings.EqualFold(c.Seat, "plan") {
		brief += "\n\n" + backtestPlanSeatNote + "\n"
	}
	if strings.EqualFold(c.Seat, "build") {
		brief += "\n\n" + backtestBuildSeatNote + "\n"
	}
	return brief
}

// stageBacktestReplayInputs copies the historical conflict/statement inputs
// named by prompt into a per-cell read-only input directory and rewrites the
// prompt to those copies. A candidate harness therefore never needs access to a
// live lane or .tillr/loop path.
func stageBacktestReplayInputs(repo, prompt, scratchRoot string) (string, error) {
	matches := backtestReplayInput.FindAllString(prompt, -1)
	if len(matches) == 0 {
		return prompt, nil
	}
	inputDir := filepath.Join(scratchRoot, "inputs")
	if err := os.MkdirAll(inputDir, 0o755); err != nil {
		return "", err
	}
	if err := os.Chmod(inputDir, 0o755); err != nil {
		return "", err
	}
	seen := map[string]bool{}
	rewritten := prompt
	tillrDir := filepath.Join(repo, ".tillr")
	for _, rawPath := range matches {
		if seen[rawPath] {
			continue
		}
		seen[rawPath] = true
		source := resolveRecordedArtifactPath(rawPath, tillrDir)
		if !filepath.IsAbs(source) {
			source = filepath.Join(repo, source)
		}
		body, err := os.ReadFile(source)
		if err != nil {
			return "", fmt.Errorf("stage replay input %s: %w", rawPath, err)
		}
		dest := filepath.Join(inputDir, filepath.Base(rawPath))
		if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		if err := os.WriteFile(dest, body, 0o444); err != nil {
			return "", err
		}
		rewritten = strings.ReplaceAll(rewritten, rawPath, dest)
	}
	if err := os.Chmod(inputDir, 0o555); err != nil {
		return "", err
	}
	return rewritten, nil
}

// backtestGit runs git in dir with the hermetic environment of evalGitEnv, and
// returns its stdout. The stderr is part of the error.
func backtestGit(dir string, args ...string) ([]byte, error) {
	env, _, cleanup, err := evalGitEnv()
	if err != nil {
		return nil, err
	}
	defer cleanup()
	// No core.hooksPath override: a lane's git shim refuses it. The env from
	// evalGitEnv already isolates config (no global/system config, empty template),
	// and a fresh `git init` has no hooks to run.
	full := append([]string{"-C", dir, "-c", "commit.gpgsign=false"}, args...)
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", full...)
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// backtestCheckoutAdd makes work a standalone full checkout of shas[0], detached.
// shas[0] is the historical replay commit (base for builders, candidate for
// reviewers/verifiers); the rest keep other cited commits resolvable. Every
// listed commit is fetched with its history, so each one resolves inside
// the checkout. The checkout has its own object store and ref namespace, so
// refs/tillr/runs/* and the repository's branches are not visible from it, and
// .tillr/ is removed if shas[0] tracks it. The returned cleanup removes work.
func backtestCheckoutAdd(repo, work string, shas ...string) (func(), error) {
	if len(shas) == 0 {
		return nil, fmt.Errorf("benchmark checkout needs a base commit")
	}
	abs, err := filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, err
	}
	cleanup := func() { _ = os.RemoveAll(work) }
	fetch := append([]string{"fetch", "--quiet", "--no-tags", "file://" + abs}, shas...)
	steps := [][]string{
		{"init", "--quiet"},
		fetch,
		{"-c", "advice.detachedHead=false", "checkout", "--quiet", "--detach", shas[0]},
	}
	for _, step := range steps {
		if _, err := backtestGit(work, step...); err != nil {
			cleanup()
			return nil, err
		}
	}
	if err := os.RemoveAll(filepath.Join(work, ".tillr")); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

// backtestCaptureGit reports whether the checkout's HEAD moved past base, and
// writes the diff from base to the working tree (uncommitted edits and new
// files included) to diffFile. An empty diff writes no file.
func backtestCaptureGit(work, base, diffFile string) (committed bool, diff string, file string, err error) {
	head, err := backtestGit(work, "rev-parse", "HEAD")
	if err != nil {
		return false, "", "", err
	}
	committed = strings.TrimSpace(string(head)) != base
	if _, err := backtestGit(work, "add", "--intent-to-add", "--all"); err != nil {
		return committed, "", "", err
	}
	raw, err := backtestGit(work, "diff", "--no-ext-diff", "--no-textconv", base)
	if err != nil {
		return committed, "", "", err
	}
	if len(raw) == 0 {
		return committed, "", "", nil
	}
	if err := os.WriteFile(diffFile, raw, 0o644); err != nil {
		return committed, "", "", err
	}
	inline := string(raw)
	if len(inline) > backtestInlineDiffLimit {
		inline = inline[:backtestInlineDiffLimit] + "\n[diff truncated; full diff in git_diff_file]\n"
	}
	return committed, inline, diffFile, nil
}

// backtestStreamLine is the part of a pi tool event the check capture reads.
type backtestStreamLine struct {
	Type       string `json:"type"`
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	Args       struct {
		Command string `json:"command"`
	} `json:"args"`
	Result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent struct {
			ExitCode *int `json:"exit_code"`
		} `json:"structuredContent"`
	} `json:"result"`
	IsError bool `json:"isError"`
}

// parseBacktestChecks lists the objective check commands in a pi stream, in the
// order they finished. A bash call is a check when its command matches
// backtestCheckCommand; its command comes from the matching tool_execution_start.
func parseBacktestChecks(raw []byte) []BacktestCheckOutput {
	commands := map[string]string{}
	var out []BacktestCheckOutput
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"tool_execution_`)) {
			continue
		}
		var ev backtestStreamLine
		if json.Unmarshal(line, &ev) != nil || ev.ToolName != "bash" {
			continue
		}
		switch ev.Type {
		case "tool_execution_start":
			commands[ev.ToolCallID] = ev.Args.Command
		case "tool_execution_end":
			command := commands[ev.ToolCallID]
			if command == "" {
				command = ev.Args.Command
			}
			if !backtestCheckCommand.MatchString(command) {
				continue
			}
			var text strings.Builder
			for _, block := range ev.Result.Content {
				if block.Type == "text" {
					text.WriteString(block.Text)
				}
			}
			out = append(out, BacktestCheckOutput{
				Command:  truncateBacktestText(command, backtestCheckCommandMax),
				ExitCode: ev.Result.StructuredContent.ExitCode,
				IsError:  ev.IsError,
				Output:   tailBacktestText(text.String(), backtestCheckOutputLimit),
			})
		}
	}
	return out
}

func truncateBacktestText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}

func tailBacktestText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return "..." + s[len(s)-limit:]
}

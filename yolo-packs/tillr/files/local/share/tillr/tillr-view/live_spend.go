package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

// liveSpend is what a run's own stream says it has spent so far: its finished turns and
// the tokens and dollars those turns reported. A live run has no store total yet (the
// runner writes `usage_tokens` and `usage_cost_usd` only at its terminal write), so this is
// the only place a live run's spend can be read. The rule is the pi extractor's
// (`extract-report`): only `turn_end` is complete, because `message_start` and
// `message_update` repeat partial usage, so only `turn_end` is counted. Tokens and CostUSD
// are nil when no turn reported them; Note says why a reading is absent.
type liveSpend struct {
	Turns   *int     `json:"turns"`
	Tokens  *int64   `json:"tokens"`
	CostUSD *float64 `json:"cost_usd"`
	Note    string   `json:"note,omitempty"`
	// ParentReadCalls and ParentSearchBashCalls count the parent session's own `read`
	// calls and shell calls that are neither document checks nor git bookkeeping, over
	// its finished turns. ChildRuns, ChildTokens and ChildCostUSD are the recorded child
	// sessions' share, filled by withChildren: a live run's children are known only from
	// their own run.child-session records, so each is nil until some child is recorded.
	ParentReadCalls       *int     `json:"parent_read_calls"`
	ParentSearchBashCalls *int     `json:"parent_search_bash_calls"`
	ChildRuns             *int     `json:"child_runs,omitempty"`
	ChildTokens           *int64   `json:"child_tokens,omitempty"`
	ChildCostUSD          *float64 `json:"child_cost_usd,omitempty"`
}

// withChildren adds the recorded child sessions' known tokens and cost to a live reading.
func (s liveSpend) withChildren(sessions []childSessionView) liveSpend {
	if len(sessions) == 0 {
		return s
	}
	runs := len(sessions)
	s.ChildRuns = &runs
	for _, c := range sessions {
		if c.Tokens != nil {
			var n int64
			if s.ChildTokens != nil {
				n = *s.ChildTokens
			}
			n += *c.Tokens
			s.ChildTokens = &n
		}
		if c.CostUSD != nil {
			var n float64
			if s.ChildCostUSD != nil {
				n = *s.ChildCostUSD
			}
			n += *c.CostUSD
			s.ChildCostUSD = &n
		}
	}
	return s
}

var shellSegmentSplit = regexp.MustCompile(`&&|\|\||;|\||\n`)

// checkCommandPrefixes are the shell commands that check or record the parent's own work.
// It repeats the extractor's list (tools/tillr-run/extract, checkCommandPrefixes) because
// this module cannot import it; both modules test the same command table so the two keep the
// same answers.
var checkCommandPrefixes = []string{
	"uvx vantage-check", "vantage-check", "tillr-gate", "tools/gate/repo-gate",
	"go run -C tools/tillr-gate", "go run -C tools/tillr ./cmd/tillr-docs-check",
	"just fast-checks", "just format", "just pack-sync",
	"git status", "git diff", "git add", "git commit", "git hash-object",
}

// isSearchShellCommand reports whether a shell command counts as a non-check call: some
// part of it is neither a check nor a `cd`.
func isSearchShellCommand(command string) bool {
	for _, part := range shellSegmentSplit.Split(command, -1) {
		part = strings.TrimSpace(part)
		if part == "" || part == "cd" || strings.HasPrefix(part, "cd ") {
			continue
		}
		check := false
		for _, prefix := range checkCommandPrefixes {
			if part == prefix || strings.HasPrefix(part, prefix+" ") {
				check = true
				break
			}
		}
		if !check {
			return true
		}
	}
	return false
}

// loopRecoveryView summarizes in-run loop recoveries pi performed during a session
// (`loop_detected` events with `action: "recovered"`).
type loopRecoveryView struct {
	Count        int    `json:"count"`
	Shape        string `json:"shape,omitempty"`
	TokensBefore int64  `json:"tokens_before"`
	TokensAfter  int64  `json:"tokens_after"`
}

// liveSpendMaxLine bounds one stream line. A pi line carries a whole message, and a tool
// result can be large; a longer line is skipped rather than ending the read.
const liveSpendMaxLine = 64 << 20

// readLiveSpend reads a pi stream log for its finished turns' usage. A missing log is a
// named absence, not zero turns.
func readLiveSpend(path string) liveSpend {
	spend, _ := readLiveRunStream(path)
	return spend
}

// readLiveRunStream reads a pi stream log for its finished turns' usage and any in-run
// loop recoveries. A missing log is a named absence for spend, and nil for recovery.
func readLiveRunStream(path string) (liveSpend, *loopRecoveryView) {
	if path == "" {
		return liveSpend{Note: "no log path for this run"}, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return liveSpend{Note: "the run's log is not there yet"}, nil
	}
	if err != nil {
		return liveSpend{Note: "the run's log is unreadable: " + err.Error()}, nil
	}
	defer f.Close()
	return sumLiveRunStream(f)
}

func sumLiveSpend(r io.Reader) liveSpend {
	spend, _ := sumLiveRunStream(r)
	return spend
}

func sumLiveRunStream(r io.Reader) (liveSpend, *loopRecoveryView) {
	var (
		turns    int
		reads    int
		search   int
		tokens   int64
		cost     float64
		sawTok   bool
		sawUSD   bool
		recovery *loopRecoveryView
	)
	reader := bufio.NewReaderSize(r, 1<<20)
	turnMarker := []byte(`"type":"turn_end"`)
	agyStepMarker := []byte(`"event":"step_update"`)
	loopMarker := []byte(`"loop_detected"`)
	for {
		line, err := readBoundedLine(reader, liveSpendMaxLine)
		if len(line) > 0 {
			if bytes.Contains(line, turnMarker) {
				var e struct {
					Type    string `json:"type"`
					Message struct {
						Content []struct {
							Type      string `json:"type"`
							Name      string `json:"name"`
							Arguments struct {
								Command string `json:"command"`
							} `json:"arguments"`
						} `json:"content"`
						Usage *struct {
							TotalTokens *int64 `json:"totalTokens"`
							Cost        *struct {
								Total *float64 `json:"total"`
							} `json:"cost"`
						} `json:"usage"`
					} `json:"message"`
				}
				if json.Unmarshal(line, &e) == nil && e.Type == "turn_end" {
					turns++
					for _, block := range e.Message.Content {
						if block.Type != "toolCall" {
							continue
						}
						switch strings.ToLower(block.Name) {
						case "read":
							reads++
						case "bash", "shell":
							if isSearchShellCommand(block.Arguments.Command) {
								search++
							}
						}
					}
					if u := e.Message.Usage; u != nil {
						if u.TotalTokens != nil {
							tokens, sawTok = tokens+*u.TotalTokens, true
						}
						if u.Cost != nil && u.Cost.Total != nil {
							cost, sawUSD = cost+*u.Cost.Total, true
						}
					}
				}
			}
			if bytes.Contains(line, agyStepMarker) {
				var e struct {
					Event      string `json:"event"`
					StepUpdate *struct {
						State    string `json:"state"`
						StepType string `json:"step_type"`
						ToolName string `json:"tool_name"`
						ToolInfo struct {
							Name       string `json:"name"`
							Parameters struct {
								CommandLine string `json:"CommandLine"`
							} `json:"parameters"`
						} `json:"tool_info"`
						Usage *struct {
							InputTokens     *int64 `json:"input_tokens"`
							OutputTokens    *int64 `json:"output_tokens"`
							ThinkingTokens  *int64 `json:"thinking_tokens"`
							CacheReadTokens *int64 `json:"cache_read_tokens"`
							TotalTokens     *int64 `json:"total_tokens"`
						} `json:"usage"`
					} `json:"step_update"`
				}
				if json.Unmarshal(line, &e) == nil && e.Event == "step_update" && e.StepUpdate != nil && e.StepUpdate.State == "DONE" {
					su := e.StepUpdate
					switch su.StepType {
					case "agent_response":
						if u := su.Usage; u != nil {
							turns++
							var sum int64
							hasParts := false
							for _, ptr := range []*int64{u.InputTokens, u.OutputTokens, u.ThinkingTokens, u.CacheReadTokens} {
								if ptr != nil {
									sum += *ptr
									hasParts = true
								}
							}
							if hasParts {
								tokens, sawTok = tokens+sum, true
							} else if u.TotalTokens != nil {
								tokens, sawTok = tokens+*u.TotalTokens, true
							}
						}
					case "tool":
						name := su.ToolName
						if name == "" {
							name = su.ToolInfo.Name
						}
						switch strings.ToLower(name) {
						case "view_file", "read":
							reads++
						case "run_command", "bash", "shell":
							if isSearchShellCommand(su.ToolInfo.Parameters.CommandLine) {
								search++
							}
						}
					}
				}
			}
			if bytes.Contains(line, loopMarker) {
				var e struct {
					Type         string `json:"type"`
					Action       string `json:"action"`
					Shape        string `json:"shape"`
					TokensBefore int64  `json:"tokensBefore"`
					TokensAfter  int64  `json:"tokensAfter"`
				}
				if json.Unmarshal(line, &e) == nil && e.Type == "loop_detected" && e.Action == "recovered" {
					if recovery == nil {
						recovery = &loopRecoveryView{}
					}
					recovery.Count++
					if e.Shape != "" {
						recovery.Shape = e.Shape
					}
					recovery.TokensBefore = e.TokensBefore
					recovery.TokensAfter = e.TokensAfter
				}
			}
		}
		if err != nil {
			break
		}
	}
	out := liveSpend{Turns: &turns, ParentReadCalls: &reads, ParentSearchBashCalls: &search}
	if sawTok {
		out.Tokens = &tokens
	}
	if sawUSD {
		out.CostUSD = &cost
	}
	if !sawUSD {
		out.Note = "no finished turn has reported a cost yet"
	}
	return out, recovery
}

// readBoundedLine answers the next line without its newline, or nil for a line longer
// than limit (which is consumed and skipped). err is io.EOF at the end of the stream.
func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var line []byte
	over := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !over {
			if len(line)+len(chunk) > limit {
				over, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if over {
			return nil, err
		}
		return bytes.TrimRight(line, "\n"), err
	}
}

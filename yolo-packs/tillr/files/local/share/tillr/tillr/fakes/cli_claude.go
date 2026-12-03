package fakes

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type claudeArgs struct {
	continueProbe bool
	model         string
	effort        string
	sessionID     string
	resumeSession string
	mcpConfig     string
	settingsFiles []string
	agents        string
}

func parseClaudeArgs(args []string) claudeArgs {
	var c claudeArgs
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--continue":
			c.continueProbe = true
		case "--model":
			if i+1 < len(args) {
				i++
				c.model = args[i]
			}
		case "--effort":
			if i+1 < len(args) {
				i++
				c.effort = args[i]
			}
		case "--session-id":
			if i+1 < len(args) {
				i++
				c.sessionID = args[i]
			}
		case "--resume":
			if i+1 < len(args) {
				i++
				c.resumeSession = args[i]
			}
		case "--mcp-config":
			if i+1 < len(args) {
				i++
				c.mcpConfig = args[i]
			}
		case "--settings":
			if i+1 < len(args) {
				i++
				c.settingsFiles = append(c.settingsFiles, args[i])
			}
		case "--agents":
			if i+1 < len(args) {
				i++
				c.agents = args[i]
			}
		case "--output-format", "--setting-sources":
			if i+1 < len(args) {
				i++
			}
		}
	}
	return c
}

func runClaudeCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ca := parseClaudeArgs(args)
	if ca.continueProbe {
		fmt.Fprintln(stderr, "No deferred tool marker found in the resumed session")
		return 1
	}

	workDir, _ := os.Getwd()
	env := readCLIEnv("claude", workDir)
	eng, err := env.openEngine(stderr)
	if err != nil {
		fmt.Fprintf(stderr, "claude: %v\n", err)
		return 1
	}

	sessionID := ca.sessionID
	sessionMode := env.sessionMode
	if ca.resumeSession != "" {
		sessionID = ca.resumeSession
		sessionMode = "resume"
	}
	if sessionID == "" {
		sessionID = newFakeUUID()
	}
	model := ca.model
	if model == "" {
		model = "fake-claude-model"
	}

	prompt := readAllPrompt(stdin)
	hasRefusal := hasRefusalText(prompt)
	var lastToolResult string
	var lastToolErr bool

	transcriptPath := claudeTranscriptPath(sessionID)
	var resumedToolUse *claudePendingTool

	if sessionMode == "resume" && env.durableDir != "" {
		delivery, _ := os.ReadFile(filepath.Join(env.durableDir, "landing-delivery"))
		if strings.TrimSpace(string(delivery)) == "tool-result" {
			callIDBytes, _ := os.ReadFile(filepath.Join(env.durableDir, "landing-call-id"))
			ansBytes, _ := os.ReadFile(filepath.Join(env.durableDir, "landing-prompt"))
			cid := strings.TrimSpace(string(callIDBytes))
			ansText := string(ansBytes)
			lastToolResult = ansText
			if hasRefusalText(ansText) {
				hasRefusal = true
			}
			if cid != "" {
				toolName, toolInput := lookupClaudeToolCall(transcriptPath, cid)
				if toolName == "" {
					toolName = "mcp__tillr__land"
				}
				// Execute real PreToolUse hook and stdio MCP server on resume.
				_, _, _ = invokeClaudePreToolUse(ca.settingsFiles, toolName, cid, toolInput, workDir, transcriptPath, sessionID)
				mcpOut, mcpErr := invokeClaudeMCPTool(ca.mcpConfig, toolName, toolInput)
				if mcpOut != "" {
					lastToolResult = mcpOut
				}
				if mcpErr != nil {
					lastToolErr = true
				}
				resumedToolUse = &claudePendingTool{ID: cid, Name: toolName, Result: lastToolResult, IsError: lastToolErr}
				appendClaudeTranscript(transcriptPath, map[string]any{
					"type": "user",
					"message": map[string]any{
						"role": "user",
						"content": []any{map[string]any{
							"type":        "tool_result",
							"tool_use_id": cid,
							"content":     lastToolResult,
							"is_error":    lastToolErr,
						}},
					},
					"session_id": sessionID,
				})
			}
		} else if ansBytes, err := os.ReadFile(filepath.Join(env.durableDir, "landing-prompt")); err == nil {
			if hasRefusalText(string(ansBytes)) {
				hasRefusal = true
			}
		}
	}

	ctx, sigCh, cleanup := waitSignalContext(syscall.SIGTERM, syscall.SIGINT)
	defer cleanup()

	rec := &streamRecorder{w: stdout}
	defer func() {
		captureCLIStream(env.stateDir, "claude", rec.Bytes())
	}()

	initEmitted := false
	emitInit := func() {
		if initEmitted {
			return
		}
		initEmitted = true
		mcpServers := []any{}
		if ca.mcpConfig != "" {
			mcpServers = []any{map[string]any{"name": "tillr", "status": "connected"}}
		}
		rec.WriteLine(map[string]any{
			"type":           "system",
			"subtype":        "init",
			"session_id":     sessionID,
			"model":          model,
			"tools":          []string{"Bash", "Edit", "Read"},
			"mcp_servers":    mcpServers,
			"permissionMode": "bypassPermissions",
		})
		if resumedToolUse != nil {
			// Emit the resumed tool_use/tool_result pair so ClaudeDialectContract sees a valid pairing.
			rec.WriteLine(map[string]any{
				"type": "assistant",
				"message": map[string]any{
					"id":      "msg_resume_0",
					"role":    "assistant",
					"content": []any{map[string]any{"type": "tool_use", "id": resumedToolUse.ID, "name": resumedToolUse.Name, "input": map[string]any{}}},
					"usage":   claudeUsageObj(nil),
				},
				"session_id": sessionID,
				"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
			})
			rec.WriteLine(map[string]any{
				"type": "user",
				"message": map[string]any{
					"role": "user",
					"content": []any{map[string]any{
						"type":        "tool_result",
						"tool_use_id": resumedToolUse.ID,
						"content":     resumedToolUse.Result,
					}},
				},
				"session_id": sessionID,
			})
		}
	}

	ws := env.workspace(workDir)
	bar := env.barriers()
	var totalCost float64
	var totalIn, totalOut, totalCache int64
	turnNum := 0

	for {
		turnNum++
		select {
		case <-sigCh:
			return 143
		default:
		}

		tctx := TurnContext{
			Seat:            env.seat,
			Node:            env.node,
			SessionMode:     sessionMode,
			Prompt:          prompt,
			LastToolResult:  lastToolResult,
			LastToolIsError: lastToolErr,
			HasRefusal:      hasRefusal,
			WorkDir:         workDir,
		}
		rule, err := eng.Next(tctx)
		if err != nil {
			var um *UnmatchedError
			if errors.As(err, &um) {
				if lastToolErr && lastToolResult != "" {
					fmt.Fprintf(stderr, "%s (last_tool_error: %s)\n", um.Error(), lastToolResult)
				} else {
					fmt.Fprintln(stderr, um.Error())
				}
			} else {
				fmt.Fprintf(stderr, "claude: %v\n", err)
			}
			return 1
		}

		if rule.Refusal != nil && rule.Refusal.Kind == "adapter_preflight" {
			fmt.Fprintln(stderr, rule.Refusal.Message)
			return 2
		}

		if rule.Usage != nil {
			totalIn += rule.Usage.Input
			totalOut += rule.Usage.Output
			totalCache += rule.Usage.CacheRead
			if rule.Usage.CostUSD != nil {
				totalCost += *rule.Usage.CostUSD
			}
		}

		if rule.Stall != nil {
			switch rule.Stall.Phase {
			case "headers":
				<-sigCh
				return 143
			case "body":
				emitInit()
				<-sigCh
				return 143
			case "after_settled":
				emitInit()
				msgID := fmt.Sprintf("msg_%03d", turnNum)
				rec.WriteLine(claudeAssistantText(msgID, sessionID, "RESULT: done", rule.Usage))
				rec.WriteLine(claudeResultRecord(sessionID, "RESULT: done", false, turnNum, totalCost, totalIn, totalOut, totalCache))
				captureCLIStream(env.stateDir, "claude", rec.Bytes())
				<-sigCh
				return 143
			}
		}

		if rule.Crash != nil {
			emitInit()
			if rule.Crash.LeaveOpenToolUse {
				msgID := fmt.Sprintf("msg_%03d", turnNum)
				callID := fmt.Sprintf("toolu_%03d_crash", turnNum)
				rec.WriteLine(claudeAssistantToolUse(msgID, sessionID, callID, "Bash", map[string]any{"command": "true"}, rule.Usage))
			}
			if rule.Crash.CorruptLine != "" {
				rec.WriteRaw(rule.Crash.CorruptLine + "\n")
			}
			if rule.Crash.Signal != "" {
				_ = syscall.Kill(os.Getpid(), signalByName(rule.Crash.Signal))
			}
			code := rule.Crash.ExitCode
			if code == 0 {
				code = 1
			}
			return code
		}

		if rule.PauseBarrier != nil {
			emitInit()
			reason := waitBarrierOrSignal(ctx, bar, rule.PauseBarrier.Barrier, env.pauseRequestPath, sigCh)
			if reason == "signal" {
				return 143
			}
		}

		emitInit()

		if rule.QuotaWindow != nil {
			writeQuotaState(env.stateDir, rule.QuotaWindow)
			kind := rule.QuotaWindow.Kind
			if kind == "" {
				kind = "five_hour"
			}
			status := rule.QuotaWindow.Status
			if status == "" {
				status = "rejected"
			}
			resetsAt := time.Now().Unix() + int64(rule.QuotaWindow.ResetAfterSec)
			rec.WriteLine(map[string]any{
				"type":       "rate_limit_event",
				"session_id": sessionID,
				"rate_limit_info": map[string]any{
					"status":        status,
					"rateLimitType": kind,
					"utilization":   rule.QuotaWindow.Utilization,
					"resetsAt":      resetsAt,
				},
			})
			msg := "You've hit your rate limit"
			rec.WriteLine(claudeAssistantText(fmt.Sprintf("msg_%03d", turnNum), sessionID, msg, rule.Usage))
			rec.WriteLine(claudeResultRecord(sessionID, msg, true, turnNum, totalCost, totalIn, totalOut, totalCache))
			return 1
		}

		if rule.Refusal != nil {
			rec.WriteLine(claudeAssistantText(fmt.Sprintf("msg_%03d", turnNum), sessionID, rule.Refusal.Message, rule.Usage))
			rec.WriteLine(claudeResultRecord(sessionID, rule.Refusal.Message, false, turnNum, totalCost, totalIn, totalOut, totalCache))
			return 0
		}

		if rule.RepeatCall != nil {
			msgID := fmt.Sprintf("msg_%03d", turnNum)
			callID := fmt.Sprintf("toolu_%03d_rep", turnNum)
			argsMap := toolCallJSONArgs(rule.RepeatCall.ToolCall)
			rec.WriteLine(claudeAssistantToolUse(msgID, sessionID, callID, claudeToolName(rule.RepeatCall.ToolCall.Tool), argsMap, rule.Usage))
			res := ws.Run(ctx, rule.RepeatCall.ToolCall)
			rec.WriteLine(claudeUserToolResult(sessionID, callID, res.Text, res.IsError))
			lastToolResult = res.Text
			lastToolErr = res.IsError

			_, curTurn := eng.Position()
			if curTurn >= rule.RepeatCall.Count {
				msg := "repeating tool call limit reached"
				rec.WriteLine(claudeResultRecord(sessionID, msg, true, turnNum, totalCost, totalIn, totalOut, totalCache))
				return 1
			}
			continue
		}

		for i, tc := range rule.ToolCalls {
			msgID := fmt.Sprintf("msg_%03d_%d", turnNum, i+1)
			callID := fmt.Sprintf("toolu_%03d_%d", turnNum, i+1)
			argsMap := toolCallJSONArgs(tc)
			rec.WriteLine(claudeAssistantToolUse(msgID, sessionID, callID, claudeToolName(tc.Tool), argsMap, rule.Usage))
			res := ws.Run(ctx, tc)
			rec.WriteLine(claudeUserToolResult(sessionID, callID, res.Text, res.IsError))
			lastToolResult = res.Text
			lastToolErr = res.IsError
		}

		if rule.End != nil {
			msgID := fmt.Sprintf("msg_%03d_end", turnNum)
			if env.endingCapability == "call-suspends" && rule.End.Kind != "footer" && env.durableDir != "" {
				inv, _ := eng.Position()
				callID := fmt.Sprintf("toolu_%d_%d_end", inv, turnNum)
				if tag := callIDTag(env.runID, sessionID); tag != "" {
					callID = fmt.Sprintf("toolu_%s_%d_%d_end", tag, inv, turnNum)
				}
				toolShort, offer := endingOfferPayload(rule.End, callID, sessionID, transcriptPath, workDir, env.goalBase)
				mcpToolName := "mcp__tillr__" + toolShort
				toolInput, _ := offer["input"].(map[string]any)
				if toolInput == nil {
					toolInput = map[string]any{}
				}
				asstRow := claudeAssistantToolUse(msgID, sessionID, callID, mcpToolName, toolInput, rule.Usage)
				appendClaudeTranscript(transcriptPath, asstRow)
				rec.WriteLine(asstRow)

				decision, reason, hookErr := invokeClaudePreToolUse(ca.settingsFiles, mcpToolName, callID, toolInput, workDir, transcriptPath, sessionID)
				if hookErr != nil {
					fmt.Fprintf(stderr, "claude: pre-tool-use hook error: %v\n", hookErr)
					return 1
				}
				switch decision {
				case "defer":
					appendClaudeTranscript(transcriptPath, map[string]any{
						"attachment": map[string]any{
							"type":      "hook_deferred_tool",
							"toolUseID": callID,
						},
					})
					if transcriptPath != "" {
						_ = os.WriteFile(filepath.Join(env.durableDir, "landing-transcript"), []byte(transcriptPath+"\n"), 0o644)
					}
					return 0
				case "deny":
					appendClaudeTranscript(transcriptPath, claudeUserToolResult(sessionID, callID, reason, true))
					rec.WriteLine(claudeUserToolResult(sessionID, callID, reason, true))
					lastToolResult = reason
					lastToolErr = true
					continue
				default:
					mcpOut, mcpErr := invokeClaudeMCPTool(ca.mcpConfig, mcpToolName, toolInput)
					if mcpErr != nil {
						mcpOut = mcpErr.Error()
					}
					appendClaudeTranscript(transcriptPath, claudeUserToolResult(sessionID, callID, mcpOut, mcpErr != nil))
					rec.WriteLine(claudeUserToolResult(sessionID, callID, mcpOut, mcpErr != nil))
					rec.WriteLine(claudeResultRecord(sessionID, mcpOut, mcpErr != nil, turnNum, totalCost, totalIn, totalOut, totalCache))
					if mcpErr != nil {
						return 1
					}
					return 0
				}
			}

			text := joinText(rule.Text, footerText(rule.End))
			rec.WriteLine(claudeAssistantText(msgID, sessionID, text, rule.Usage))
			rec.WriteLine(claudeResultRecord(sessionID, text, false, turnNum, totalCost, totalIn, totalOut, totalCache))
			return 0
		}
	}
}

type claudePendingTool struct {
	ID, Name, Result string
	IsError          bool
}

func claudeToolName(tool string) string {
	switch tool {
	case "bash":
		return "Bash"
	case "read_file":
		return "Read"
	case "write_file":
		return "Write"
	case "edit_file":
		return "Edit"
	default:
		return tool
	}
}

func claudeUsageObj(u *UsageSpec) map[string]any {
	var in, out, cache int64
	if u != nil {
		in = u.Input
		out = u.Output
		cache = u.CacheRead
	}
	return map[string]any{
		"input_tokens":                in,
		"cache_creation_input_tokens": 0,
		"cache_read_input_tokens":     cache,
		"output_tokens":               out,
	}
}

func claudeAssistantText(msgID, sessionID, text string, u *UsageSpec) map[string]any {
	return map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"id":      msgID,
			"role":    "assistant",
			"content": []any{map[string]any{"type": "text", "text": text}},
			"usage":   claudeUsageObj(u),
		},
		"session_id": sessionID,
		"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func claudeAssistantToolUse(msgID, sessionID, callID, name string, input map[string]any, u *UsageSpec) map[string]any {
	return map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"id":   msgID,
			"role": "assistant",
			"content": []any{map[string]any{
				"type":  "tool_use",
				"id":    callID,
				"name":  name,
				"input": input,
			}},
			"usage": claudeUsageObj(u),
		},
		"session_id": sessionID,
		"timestamp":  time.Now().UTC().Format(time.RFC3339Nano),
	}
}

func claudeUserToolResult(sessionID, callID, content string, isErr bool) map[string]any {
	blk := map[string]any{
		"type":        "tool_result",
		"tool_use_id": callID,
		"content":     content,
	}
	if isErr {
		blk["is_error"] = true
	}
	return map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []any{blk},
		},
		"session_id": sessionID,
	}
}

func claudeResultRecord(sessionID, text string, isErr bool, turns int, cost float64, in, out, cache int64) map[string]any {
	sub := "success"
	if isErr {
		sub = "error_during_execution"
	}
	return map[string]any{
		"type":           "result",
		"subtype":        sub,
		"is_error":       isErr,
		"result":         text,
		"session_id":     sessionID,
		"total_cost_usd": cost,
		"num_turns":      turns,
		"usage": map[string]any{
			"input_tokens":                in,
			"cache_creation_input_tokens": 0,
			"cache_read_input_tokens":     cache,
			"output_tokens":               out,
		},
	}
}

func claudeTranscriptPath(sessionID string) string {
	cfg := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if cfg == "" {
		home, _ := os.UserHomeDir()
		cfg = filepath.Join(home, ".claude")
	}
	dir := filepath.Join(cfg, "projects", "fake")
	_ = os.MkdirAll(dir, 0o755)
	return filepath.Join(dir, sessionID+".jsonl")
}

func appendClaudeTranscript(path string, row map[string]any) {
	if path == "" {
		return
	}
	b, _ := json.Marshal(row)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
}

func lookupClaudeToolCall(transcriptPath, callID string) (string, map[string]any) {
	raw, err := os.ReadFile(transcriptPath)
	if err != nil {
		return "", nil
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		msg, _ := row["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		for _, item := range content {
			b, _ := item.(map[string]any)
			if b["type"] == "tool_use" && b["id"] == callID {
				name, _ := b["name"].(string)
				in, _ := b["input"].(map[string]any)
				return name, in
			}
		}
	}
	return "", nil
}

func invokeClaudePreToolUse(settingsFiles []string, toolName, callID string, toolInput map[string]any, cwd, transcriptPath, sessionID string) (string, string, error) {
	hookCmd := findPreToolUseHook(settingsFiles)
	if hookCmd == "" {
		return "allow", "", nil
	}
	payload, _ := json.Marshal(map[string]any{
		"tool_name":       toolName,
		"tool_use_id":     callID,
		"tool_input":      toolInput,
		"cwd":             cwd,
		"transcript_path": transcriptPath,
		"session_id":      sessionID,
	})
	cmd := exec.Command("sh", "-c", hookCmd)
	cmd.Stdin = bytes.NewReader(payload)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return "", "", fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
	}
	if strings.TrimSpace(out.String()) == "" {
		return "allow", "", nil
	}
	var resp struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		return "", "", err
	}
	if resp.HookSpecificOutput.PermissionDecision == "" {
		return "allow", "", nil
	}
	return resp.HookSpecificOutput.PermissionDecision, resp.HookSpecificOutput.PermissionDecisionReason, nil
}

func findPreToolUseHook(settingsFiles []string) string {
	for _, f := range settingsFiles {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			Hooks struct {
				PreToolUse []struct {
					Hooks []struct {
						Command string `json:"command"`
					} `json:"hooks"`
				} `json:"PreToolUse"`
			} `json:"hooks"`
		}
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		for _, entry := range doc.Hooks.PreToolUse {
			for _, h := range entry.Hooks {
				if h.Command != "" {
					return h.Command
				}
			}
		}
	}
	return ""
}

func invokeClaudeMCPTool(mcpConfigPath, toolName string, toolInput map[string]any) (string, error) {
	if mcpConfigPath == "" {
		return "", nil
	}
	raw, err := os.ReadFile(mcpConfigPath)
	if err != nil {
		return "", err
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", err
	}
	srv, ok := cfg.MCPServers["tillr"]
	if !ok || srv.Command == "" {
		return "", nil
	}
	cmd := exec.Command(srv.Command, srv.Args...)
	var reqBuf bytes.Buffer
	writeRPC := func(v any) {
		b, _ := json.Marshal(v)
		reqBuf.Write(b)
		reqBuf.WriteByte('\n')
	}
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "tillr-fake-claude", "version": "1.0"},
		},
	})
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	writeRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": toolInput,
		},
	})
	cmd.Stdin = &reqBuf
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mcp %s: %w (%s)", toolName, err, strings.TrimSpace(stderr.String()))
	}
	sc := bufio.NewScanner(&stdout)
	for sc.Scan() {
		var msg struct {
			ID     any `json:"id"`
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if fmt.Sprint(msg.ID) != "2" {
			continue
		}
		if msg.Error != nil {
			return "", errors.New(msg.Error.Message)
		}
		var texts []string
		for _, c := range msg.Result.Content {
			if c.Text != "" {
				texts = append(texts, c.Text)
			}
		}
		joined := strings.Join(texts, "\n")
		if msg.Result.IsError {
			return joined, errors.New(joined)
		}
		return joined, nil
	}
	return "", nil
}

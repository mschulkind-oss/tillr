package fakes

import (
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

type piArgs struct {
	version           bool
	features          bool
	model             string
	thinking          string
	sessionID         string
	resumeSession     string
	subagentsSettings string
	agents            string
}

func parsePiArgs(args []string) piArgs {
	var p piArgs
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--version":
			p.version = true
		case "--features":
			p.features = true
		case "--model":
			if i+1 < len(args) {
				i++
				p.model = args[i]
			}
		case "--thinking":
			if i+1 < len(args) {
				i++
				p.thinking = args[i]
			}
		case "--session-id":
			if i+1 < len(args) {
				i++
				p.sessionID = args[i]
			}
		case "--session":
			if i+1 < len(args) {
				i++
				p.resumeSession = args[i]
			}
		case "--subagents-model-settings":
			if i+1 < len(args) {
				i++
				p.subagentsSettings = args[i]
			}
		case "--agents":
			if i+1 < len(args) {
				i++
				p.agents = args[i]
			}
		case "--mode", "--append-system-prompt", "--skill", "-e":
			if i+1 < len(args) {
				i++
			}
		}
	}
	return p
}

func runPiCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	pa := parsePiArgs(args)
	if pa.version {
		fmt.Fprintln(stdout, "0.0.0-tillr-fake")
		return 0
	}
	if pa.features {
		if sd := strings.TrimSpace(os.Getenv("TILLR_FAKE_STATE_DIR")); sd != "" {
			if raw, err := os.ReadFile(filepath.Join(sd, "pi-features")); err == nil {
				_, _ = stdout.Write(raw)
				if len(raw) > 0 && raw[len(raw)-1] != '\n' {
					_, _ = fmt.Fprintln(stdout)
				}
				return 0
			}
		}
		fmt.Fprintln(stdout, `["parked-tool-calls"]`)
		return 0
	}

	workDir, _ := os.Getwd()
	env := readCLIEnv("pi", workDir)
	eng, err := env.openEngine(stderr)
	if err != nil {
		fmt.Fprintf(stderr, "pi: %v\n", err)
		return 1
	}

	sessionID := pa.sessionID
	sessionMode := env.sessionMode
	if pa.resumeSession != "" {
		sessionID = pa.resumeSession
		sessionMode = "resume"
	}
	if sessionID == "" {
		sessionID = newFakeUUID()
	}

	prompt := readAllPrompt(stdin)
	hasRefusal := hasRefusalText(prompt)
	var lastToolResult string
	var lastToolErr bool

	// Prepare Pi v3 session transcript under $PI_CODING_AGENT_DIR/sessions/.
	sessPath, lastEntryID := preparePiSession(sessionID, workDir, sessionMode == "resume")
	if sessionMode == "resume" && env.durableDir != "" {
		delivery, _ := os.ReadFile(filepath.Join(env.durableDir, "landing-delivery"))
		if strings.TrimSpace(string(delivery)) == "tool-result" {
			callID, _ := os.ReadFile(filepath.Join(env.durableDir, "landing-call-id"))
			ansText, _ := os.ReadFile(filepath.Join(env.durableDir, "landing-prompt"))
			lastToolResult = string(ansText)
			if hasRefusalText(lastToolResult) {
				hasRefusal = true
			}
			if cid := strings.TrimSpace(string(callID)); cid != "" && sessPath != "" {
				lastEntryID = appendPiSessionEntry(sessPath, lastEntryID, map[string]any{
					"role":       "toolResult",
					"toolCallId": cid,
					"content":    []any{map[string]any{"type": "text", "text": lastToolResult}},
				})
			}
		} else if ansText, err := os.ReadFile(filepath.Join(env.durableDir, "landing-prompt")); err == nil {
			if hasRefusalText(string(ansText)) {
				hasRefusal = true
			}
		}
	}

	if env.childRoot != "" && (pa.subagentsSettings != "" || os.Getenv("TILLR_FAKE_WRITE_CHILD_SESSION") == "1") {
		writePiChildSpend(env.childRoot, pa.model)
	}

	ctx, sigCh, cleanup := waitSignalContext(syscall.SIGUSR1, syscall.SIGTERM, syscall.SIGINT)
	defer cleanup()

	rec := &streamRecorder{w: stdout}
	defer func() {
		captureCLIStream(env.stateDir, "pi", rec.Bytes())
	}()

	headerEmitted := false
	emitHeader := func() {
		if headerEmitted {
			return
		}
		headerEmitted = true
		rec.WriteLine(map[string]any{
			"type":      "session",
			"version":   3,
			"id":        sessionID,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"cwd":       workDir,
		})
	}

	ws := env.workspace(workDir)
	bar := env.barriers()
	var assistantMessages []any
	turnNum := 0

	for {
		turnNum++
		select {
		case sig := <-sigCh:
			if sig == syscall.SIGUSR1 {
				emitHeader()
				rec.WriteLine(map[string]any{
					"type":      "agent_end",
					"messages":  assistantMessages,
					"timestamp": time.Now().UnixMilli(),
				})
				return 0
			}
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
				fmt.Fprintln(stderr, um.Error())
			} else {
				fmt.Fprintf(stderr, "pi: %v\n", err)
			}
			return 1
		}

		if rule.Refusal != nil && rule.Refusal.Kind == "adapter_preflight" {
			fmt.Fprintln(stderr, rule.Refusal.Message)
			return 2
		}

		if rule.Stall != nil {
			switch rule.Stall.Phase {
			case "headers":
				<-sigCh
				return 143
			case "body":
				emitHeader()
				<-sigCh
				return 143
			case "after_settled":
				emitHeader()
				msgID := fmt.Sprintf("m%d", turnNum)
				doneMsg := map[string]any{"id": msgID, "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "RESULT: done\n"}}}
				rec.WriteLine(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{}}, "timestamp": time.Now().UnixMilli()})
				rec.WriteLine(map[string]any{"type": "message_end", "message": doneMsg, "timestamp": time.Now().UnixMilli()})
				rec.WriteLine(piTurnEnd(msgID, pa.model, rule.Usage, "stop"))
				rec.WriteLine(map[string]any{"type": "agent_settled", "aborted": false})
				rec.WriteLine(map[string]any{"type": "agent_end", "messages": append(assistantMessages, doneMsg), "timestamp": time.Now().UnixMilli()})
				captureCLIStream(env.stateDir, "pi", rec.Bytes())
				<-sigCh
				return 143
			}
		}

		if rule.Crash != nil {
			emitHeader()
			if rule.Crash.LeaveOpenToolUse {
				msgID := fmt.Sprintf("m%d", turnNum)
				callID := fmt.Sprintf("call_%d_crash", turnNum)
				rec.WriteLine(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{}}, "timestamp": time.Now().UnixMilli()})
				rec.WriteLine(map[string]any{"type": "tool_execution_start", "toolCallId": callID, "toolName": "bash"})
				if sessPath != "" {
					lastEntryID = appendPiSessionEntry(sessPath, lastEntryID, map[string]any{
						"role":    "assistant",
						"content": []any{map[string]any{"type": "toolCall", "id": callID, "name": "bash", "arguments": map[string]any{"command": "true"}}},
					})
				}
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
			emitHeader()
			reason := waitBarrierOrSignal(ctx, bar, rule.PauseBarrier.Barrier, env.pauseRequestPath, sigCh)
			if reason == "pause" || reason == "signal" {
				rec.WriteLine(piTurnEnd(fmt.Sprintf("t%d", turnNum), pa.model, rule.Usage, "stop"))
				rec.WriteLine(map[string]any{"type": "agent_end", "messages": assistantMessages, "timestamp": time.Now().UnixMilli()})
				return 0
			}
		}

		emitHeader()

		if rule.QuotaWindow != nil {
			writeQuotaState(env.stateDir, rule.QuotaWindow)
			msgID := fmt.Sprintf("m%d", turnNum)
			msg := map[string]any{
				"id":           msgID,
				"role":         "assistant",
				"stopReason":   "error",
				"errorMessage": "rate limit exceeded",
				"content":      []any{map[string]any{"type": "text", "text": "rate limit exceeded"}},
			}
			rec.WriteLine(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{}}, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(map[string]any{"type": "message_end", "message": msg, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(piTurnEnd(msgID, pa.model, rule.Usage, "error"))
			rec.WriteLine(map[string]any{"type": "agent_end", "messages": []any{msg}, "timestamp": time.Now().UnixMilli()})
			fmt.Fprintln(stderr, "pi: rate limit exceeded")
			return 1
		}

		if rule.Refusal != nil {
			msgID := fmt.Sprintf("m%d", turnNum)
			msg := map[string]any{
				"id":      msgID,
				"role":    "assistant",
				"content": []any{map[string]any{"type": "text", "text": rule.Refusal.Message}},
			}
			rec.WriteLine(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{}}, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(map[string]any{"type": "message_update", "message": msg, "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": rule.Refusal.Message}, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(map[string]any{"type": "message_end", "message": msg, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(piTurnEnd(msgID, pa.model, rule.Usage, "stop"))
			assistantMessages = append(assistantMessages, msg)
			rec.WriteLine(map[string]any{"type": "agent_end", "messages": assistantMessages, "timestamp": time.Now().UnixMilli()})
			return 0
		}

		if rule.RepeatCall != nil {
			callID := fmt.Sprintf("call_%d_rep", turnNum)
			argsMap := toolCallJSONArgs(rule.RepeatCall.ToolCall)
			rec.WriteLine(map[string]any{"type": "tool_execution_start", "toolCallId": callID, "toolName": rule.RepeatCall.ToolCall.Tool, "args": argsMap})
			res := ws.Run(ctx, rule.RepeatCall.ToolCall)
			rec.WriteLine(map[string]any{"type": "tool_execution_end", "toolCallId": callID, "toolName": rule.RepeatCall.ToolCall.Tool, "isError": res.IsError})
			rec.WriteLine(piTurnEnd(fmt.Sprintf("t%d", turnNum), pa.model, rule.Usage, "toolUse"))
			lastToolResult = res.Text
			lastToolErr = res.IsError

			_, curTurn := eng.Position()
			if curTurn >= rule.RepeatCall.Count {
				rec.WriteLine(map[string]any{
					"type":     "loop_detected",
					"toolName": rule.RepeatCall.ToolCall.Tool,
					"args":     argsMap,
					"streak":   rule.RepeatCall.Count,
					"action":   "ended",
				})
				rec.WriteLine(map[string]any{"type": "agent_end", "messages": assistantMessages, "timestamp": time.Now().UnixMilli()})
				return 0
			}
			continue
		}

		// Execute workspace tool calls.
		for i, tc := range rule.ToolCalls {
			callID := fmt.Sprintf("call_%d_%d", turnNum, i+1)
			argsMap := toolCallJSONArgs(tc)
			rec.WriteLine(map[string]any{"type": "tool_execution_start", "toolCallId": callID, "toolName": tc.Tool, "args": argsMap})
			res := ws.Run(ctx, tc)
			rec.WriteLine(map[string]any{"type": "tool_execution_end", "toolCallId": callID, "toolName": tc.Tool, "isError": res.IsError})
			lastToolResult = res.Text
			lastToolErr = res.IsError
		}

		if rule.End != nil {
			msgID := fmt.Sprintf("m%d", turnNum)
			if env.endingCapability == "call-suspends" && rule.End.Kind != "footer" && env.durableDir != "" {
				inv, _ := eng.Position()
				callID := fmt.Sprintf("call_%d_%d_end", inv, turnNum)
				if tag := callIDTag(env.runID, sessionID); tag != "" {
					callID = fmt.Sprintf("call_%s_%d_%d_end", tag, inv, turnNum)
				}
				toolName, offer := endingOfferPayload(rule.End, callID, sessionID, sessPath, workDir, env.goalBase)
				if toolName == "land" && workDir != "" {
					if out, err := exec.Command("git", "-C", workDir, "rev-parse", "HEAD").Output(); err == nil {
						offer["commit"] = strings.TrimSpace(string(out))
					}
				}
				if sessPath != "" {
					lastEntryID = appendPiSessionEntry(sessPath, lastEntryID, map[string]any{
						"role":    "assistant",
						"content": []any{map[string]any{"type": "toolCall", "id": callID, "name": toolName, "arguments": offer["input"]}},
					})
					offer["transcript"] = sessPath
					_ = os.WriteFile(filepath.Join(env.durableDir, "landing-transcript"), []byte(sessPath+"\n"), 0o644)
				}
				if rawOffer, err := json.MarshalIndent(offer, "", "  "); err == nil {
					_ = os.WriteFile(filepath.Join(env.durableDir, "landing-offer.json"), append(rawOffer, '\n'), 0o644)
				}
				msg := map[string]any{
					"id":      msgID,
					"role":    "assistant",
					"content": []any{map[string]any{"type": "text", "text": rule.End.Summary}},
				}
				rec.WriteLine(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{}}, "timestamp": time.Now().UnixMilli()})
				rec.WriteLine(map[string]any{"type": "message_end", "message": msg, "timestamp": time.Now().UnixMilli()})
				rec.WriteLine(piTurnEnd(msgID, pa.model, rule.Usage, "toolUse"))
				rec.WriteLine(map[string]any{"type": "parked", "tool": toolName, "call_id": callID})
				return 0
			}

			text := joinText(rule.Text, footerText(rule.End))
			msg := map[string]any{
				"id":      msgID,
				"role":    "assistant",
				"content": []any{map[string]any{"type": "text", "text": text}},
			}
			rec.WriteLine(map[string]any{"type": "message_start", "message": map[string]any{"id": msgID, "role": "assistant", "content": []any{}}, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(map[string]any{"type": "message_update", "message": msg, "assistantMessageEvent": map[string]any{"type": "text_delta", "delta": text}, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(map[string]any{"type": "message_end", "message": msg, "timestamp": time.Now().UnixMilli()})
			rec.WriteLine(piTurnEnd(msgID, pa.model, rule.Usage, "stop"))
			assistantMessages = append(assistantMessages, msg)
			rec.WriteLine(map[string]any{"type": "agent_end", "messages": assistantMessages, "timestamp": time.Now().UnixMilli()})
			return 0
		}

		rec.WriteLine(piTurnEnd(fmt.Sprintf("t%d", turnNum), pa.model, rule.Usage, "toolUse"))
	}
}

func piTurnEnd(id, model string, u *UsageSpec, stopReason string) map[string]any {
	var in, out, cacheRead, reasoning int64
	var cost float64
	if u != nil {
		in = u.Input
		out = u.Output
		cacheRead = u.CacheRead
		reasoning = u.Reasoning
		if u.CostUSD != nil {
			cost = *u.CostUSD
		}
	}
	total := in + out + cacheRead + reasoning
	if model == "" {
		model = "fake-pi-model"
	}
	msgObj := map[string]any{
		"id":         id,
		"role":       "assistant",
		"content":    []any{},
		"provider":   "fake-provider",
		"model":      model,
		"stopReason": stopReason,
		"usage": map[string]any{
			"input":       in,
			"output":      out,
			"cacheRead":   cacheRead,
			"cacheWrite":  0,
			"reasoning":   reasoning,
			"totalTokens": total,
			"cost":        map[string]any{"total": cost},
		},
	}
	if stopReason == "error" {
		msgObj["errorMessage"] = "rate limit exceeded"
	}
	return map[string]any{
		"type":    "turn_end",
		"message": msgObj,
	}
}

func preparePiSession(sessionID, workDir string, resume bool) (string, string) {
	agentDir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
	if agentDir == "" {
		return "", ""
	}
	sessDir := filepath.Join(agentDir, "sessions")
	_ = os.MkdirAll(sessDir, 0o755)
	// Pi keeps transcripts under sessions/--<cwd>--/<timestamp>_<id>.jsonl; run-pi looks for
	// exactly that layout when it resumes, so the fake must write it too.
	hereDir := filepath.Join(sessDir, "--"+strings.ReplaceAll(strings.TrimPrefix(workDir, "/"), "/", "-")+"--")
	if resume {
		if matches, _ := filepath.Glob(filepath.Join(sessDir, "*", "*_"+sessionID+".jsonl")); len(matches) > 0 {
			sessPath := matches[0]
			if raw, err := os.ReadFile(sessPath); err == nil {
				var lastID string
				for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
					var m map[string]any
					if json.Unmarshal([]byte(line), &m) == nil {
						if id, ok := m["id"].(string); ok && id != "" {
							lastID = id
						}
					}
				}
				return sessPath, lastID
			}
		}
	}
	_ = os.MkdirAll(hereDir, 0o755)
	sessPath := filepath.Join(hereDir, time.Now().UTC().Format("2006-01-02T15-04-05.000Z")+"_"+sessionID+".jsonl")
	hdr, _ := json.Marshal(map[string]any{
		"type":      "session",
		"version":   3,
		"id":        sessionID,
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"cwd":       workDir,
	})
	_ = os.WriteFile(sessPath, append(hdr, '\n'), 0o644)
	return sessPath, ""
}

func appendPiSessionEntry(sessPath, parentID string, msg map[string]any) string {
	entryID := newFakeUUID()
	entry := map[string]any{
		"type":    "message",
		"id":      entryID,
		"message": msg,
	}
	if parentID != "" {
		entry["parentId"] = parentID
	} else {
		entry["parentId"] = nil
	}
	b, _ := json.Marshal(entry)
	f, err := os.OpenFile(sessPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err == nil {
		_, _ = f.Write(append(b, '\n'))
		_ = f.Close()
	}
	return entryID
}

func writePiChildSpend(childRoot, model string) {
	dir := filepath.Join(childRoot, "async-subagent-runs", "child-1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	childSess := filepath.Join(dir, "child.jsonl")
	lines := []any{
		map[string]any{"type": "session", "version": 3, "id": newFakeUUID(), "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "cwd": "."},
		piTurnEnd("ct1", model, &UsageSpec{Input: 100, Output: 50}, "stop"),
	}
	var buf []byte
	for _, l := range lines {
		b, _ := json.Marshal(l)
		buf = append(buf, b...)
		buf = append(buf, '\n')
	}
	_ = os.WriteFile(childSess, buf, 0o644)
	status, _ := json.Marshal(map[string]any{
		"steps": []map[string]any{{
			"agent":       "scout",
			"sessionFile": childSess,
			"startedAt":   1000,
			"endedAt":     2000,
			"turnCount":   1,
		}},
	})
	_ = os.WriteFile(filepath.Join(dir, "status.json"), append(status, '\n'), 0o644)
}

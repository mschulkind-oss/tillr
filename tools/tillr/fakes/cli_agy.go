package fakes

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

type agyArgs struct {
	model     string
	hasEffort bool
}

func parseAgyArgs(args []string) agyArgs {
	var a agyArgs
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--effort":
			a.hasEffort = true
			if i+1 < len(args) {
				i++
			}
		case "--model":
			if i+1 < len(args) {
				i++
				a.model = args[i]
			}
		case "--input-format", "--output-format", "--print-timeout":
			if i+1 < len(args) {
				i++
			}
		}
	}
	return a
}

func runAgyCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	aa := parseAgyArgs(args)
	if aa.hasEffort {
		fmt.Fprintln(stderr, "agy: refused: --effort is not supported; effort is carried in --model")
		return 2
	}

	workDir, _ := os.Getwd()
	env := readCLIEnv("agy", workDir)
	eng, err := env.openEngine(stderr)
	if err != nil {
		fmt.Fprintf(stderr, "agy: %v\n", err)
		return 1
	}

	convID := newFakeUUID()
	prompt := readAllPrompt(stdin)
	hasRefusal := hasRefusalText(prompt)
	var lastToolResult string
	var lastToolErr bool

	ctx, sigCh, cleanup := waitSignalContext(syscall.SIGTERM, syscall.SIGINT)
	defer cleanup()

	ws := env.workspace(workDir)
	bar := env.barriers()

	var totalIn, totalOut, totalThink, totalCache int64
	var turns int
	var responseText string

	emitEnvelope := func(status, resp string) {
		initEv := map[string]any{
			"event":           "init",
			"conversation_id": convID,
		}
		resEv := map[string]any{
			"event": "result",
			"result": map[string]any{
				"status":           status,
				"conversation_id":  convID,
				"duration_seconds": 1.0,
				"num_turns":        turns,
				"usage": map[string]any{
					"input_tokens":      totalIn,
					"output_tokens":     totalOut,
					"thinking_tokens":   totalThink,
					"cache_read_tokens": totalCache,
				},
				"denied_actions": []any{},
				"response":       resp,
			},
		}
		bInit, _ := json.Marshal(initEv)
		bRes, _ := json.Marshal(resEv)
		stream := append(append(bInit, '\n'), append(bRes, '\n')...)
		_, _ = stdout.Write(stream)
		captureCLIStream(env.stateDir, "agy", stream)
	}

	for {
		turns++
		select {
		case <-sigCh:
			return 143
		default:
		}

		tctx := TurnContext{
			Seat:            env.seat,
			Node:            env.node,
			SessionMode:     env.sessionMode,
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
				fmt.Fprintf(stderr, "agy: %v\n", err)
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
			totalThink += rule.Usage.Reasoning
			totalCache += rule.Usage.CacheRead
		}

		if rule.Stall != nil {
			if rule.Stall.Phase == "after_settled" {
				emitEnvelope("SUCCESS", "RESULT: done\n")
			}
			<-sigCh
			return 143
		}

		if rule.Crash != nil {
			if rule.Crash.CorruptLine != "" {
				_, _ = io.WriteString(stdout, rule.Crash.CorruptLine+"\n")
				captureCLIStream(env.stateDir, "agy", []byte(rule.Crash.CorruptLine+"\n"))
			} else {
				partial := fmt.Sprintf("{\n  \"status\": \"SUCCESS\",\n  \"conversation_id\": %q", convID)
				_, _ = io.WriteString(stdout, partial)
				captureCLIStream(env.stateDir, "agy", []byte(partial))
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
			if reason := waitBarrierOrSignal(ctx, bar, rule.PauseBarrier.Barrier, env.pauseRequestPath, sigCh); reason == "signal" {
				return 143
			}
		}

		if rule.QuotaWindow != nil {
			writeQuotaState(env.stateDir, rule.QuotaWindow)
			emitEnvelope("ERROR", "rate limit exceeded")
			fmt.Fprintln(stderr, "agy: rate limit exceeded")
			return 1
		}

		if rule.Refusal != nil {
			emitEnvelope("SUCCESS", rule.Refusal.Message)
			return 0
		}

		if rule.RepeatCall != nil {
			res := ws.Run(ctx, rule.RepeatCall.ToolCall)
			lastToolResult = res.Text
			lastToolErr = res.IsError
			_, curTurn := eng.Position()
			if curTurn >= rule.RepeatCall.Count {
				emitEnvelope("ERROR", "repeating tool call limit reached")
				return 1
			}
			continue
		}

		for _, tc := range rule.ToolCalls {
			res := ws.Run(ctx, tc)
			lastToolResult = res.Text
			lastToolErr = res.IsError
		}

		if rule.End != nil {
			responseText = joinText(rule.Text, footerText(rule.End))
			if responseText != "" && !strings.HasSuffix(responseText, "\n") {
				responseText += "\n"
			}
			emitEnvelope("SUCCESS", responseText)
			return 0
		}
	}
}

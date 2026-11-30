package fakes

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type museArgs struct {
	subcommand string
	model      string
	effort     string
	promptFile string
	workspace  string
	sessionID  string
	provider   string
}

func parseMuseArgs(args []string) museArgs {
	var m museArgs
	if len(args) > 0 {
		m.subcommand = args[0]
	}
	if m.subcommand == "model-profile" && len(args) >= 3 && args[1] == "show" {
		m.subcommand = "model-profile-show"
		m.model = args[2]
		for i := 3; i < len(args); i++ {
			if args[i] == "--effort" && i+1 < len(args) {
				i++
				m.effort = args[i]
			}
		}
		return m
	}
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--prompt-file":
			if i+1 < len(args) {
				i++
				m.promptFile = args[i]
			}
		case "--workspace":
			if i+1 < len(args) {
				i++
				m.workspace = args[i]
			}
		case "--session-id":
			if i+1 < len(args) {
				i++
				m.sessionID = args[i]
			}
		case "--provider":
			if i+1 < len(args) {
				i++
				m.provider = args[i]
			}
		case "--model":
			if i+1 < len(args) {
				i++
				m.model = args[i]
			}
		case "--reasoning-effort":
			if i+1 < len(args) {
				i++
				m.effort = args[i]
			}
		case "--permission-profile":
			if i+1 < len(args) {
				i++
			}
		}
	}
	return m
}

func museUnknownModel(model string) bool {
	if strings.TrimSpace(model) == "" || model == "unknown-model" {
		return true
	}
	for _, raw := range strings.Fields(os.Getenv("TILLR_FAKE_MUSE_UNKNOWN_MODELS")) {
		if raw == model {
			return true
		}
	}
	if sd := strings.TrimSpace(os.Getenv("TILLR_FAKE_STATE_DIR")); sd != "" {
		if raw, err := os.ReadFile(filepath.Join(sd, "muse-unknown-models")); err == nil {
			for _, line := range strings.Fields(string(raw)) {
				if line == model {
					return true
				}
			}
		}
	}
	return false
}

func runMuseCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ma := parseMuseArgs(args)
	if ma.subcommand == "model-profile-show" {
		if museUnknownModel(ma.model) {
			fmt.Fprintf(stderr, "muse: unknown model profile %q\n", ma.model)
			return 1
		}
		fmt.Fprintf(stdout, `{"model":%q,"effort":%q}`+"\n", ma.model, ma.effort)
		return 0
	}

	workDir := ma.workspace
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	env := readCLIEnv("muse", workDir)
	eng, err := env.openEngine(stderr)
	if err != nil {
		fmt.Fprintf(stderr, "muse: %v\n", err)
		return 1
	}

	sessionID := ma.sessionID
	if sessionID == "" {
		sessionID = newFakeUUID()
	}
	causationID := newFakeUUID()
	commandID := causationID
	model := ma.model
	if model == "" {
		model = "fake-muse-model"
	}

	var prompt string
	if ma.promptFile != "" {
		if raw, err := os.ReadFile(ma.promptFile); err == nil {
			prompt = string(raw)
		}
	} else {
		prompt = readAllPrompt(stdin)
	}
	hasRefusal := hasRefusalText(prompt)
	var lastToolResult string
	var lastToolErr bool

	ctx, sigCh, cleanup := waitSignalContext(syscall.SIGTERM, syscall.SIGINT)
	defer cleanup()

	rec := &streamRecorder{w: stdout}
	defer func() {
		captureCLIStream(env.stateDir, "muse", rec.Bytes())
	}()

	seq := 0
	emitEnv := func(recordType, durability, payloadType string, payload map[string]any) {
		seq++
		rec.WriteLine(map[string]any{
			"schema_version":         1,
			"id":                     newFakeUUID(),
			"stream":                 map[string]any{"kind": "session", "id": sessionID},
			"sequence":               seq,
			"recorded_at":            time.Now().UnixMicro(),
			"record_type":            recordType,
			"durability":             durability,
			"causation_id":           causationID,
			"payload_type":           payloadType,
			"payload_schema_version": 1,
			"payload":                payload,
		})
	}

	started := false
	emitStarted := func() {
		if started {
			return
		}
		started = true
		emitEnv("event", "durable", "run.lifecycle.started", map[string]any{
			"command_id": commandID,
			"kind":       "run_started",
			"prompt":     "staged brief",
			"run_stream": map[string]any{"id": commandID, "kind": "run"},
		})
		rec.WriteRaw(fmt.Sprintf("muse: workspace root: %s (explicit)\n", workDir))
	}

	ws := env.workspace(workDir)
	bar := env.barriers()
	var totalIn, totalOut, totalCache, totalReason int64
	var calls int

	for {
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
				fmt.Fprintf(stderr, "muse: %v\n", err)
			}
			return 1
		}

		if rule.Refusal != nil && rule.Refusal.Kind == "adapter_preflight" {
			fmt.Fprintln(stderr, rule.Refusal.Message)
			return 2
		}

		calls++
		if rule.Usage != nil {
			totalIn += rule.Usage.Input
			totalOut += rule.Usage.Output
			totalCache += rule.Usage.CacheRead
			totalReason += rule.Usage.Reasoning
		}

		if rule.Stall != nil {
			switch rule.Stall.Phase {
			case "headers":
				<-sigCh
				return 143
			case "body":
				emitStarted()
				<-sigCh
				return 143
			case "after_settled":
				emitStarted()
				text := "RESULT: done\n"
				emitEnv("status", "ephemeral", "run.output.delta", map[string]any{"command_id": commandID, "kind": "run_output_delta", "text": text})
				emitEnv("event", "durable", "run.usage", map[string]any{"command_id": commandID, "kind": "run_usage", "calls": calls, "models": []any{map[string]any{"model": model, "calls": calls, "input_tokens": totalIn, "output_tokens": totalOut, "cached_tokens": totalCache, "reasoning_tokens": totalReason}}})
				emitEnv("event", "durable", "run.terminal.completed", map[string]any{"command_id": commandID, "kind": "run_terminal", "terminal": "completed", "reason": nil, "text": text})
				captureCLIStream(env.stateDir, "muse", rec.Bytes())
				<-sigCh
				return 143
			}
		}

		if rule.Crash != nil {
			emitStarted()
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
			emitStarted()
			if reason := waitBarrierOrSignal(ctx, bar, rule.PauseBarrier.Barrier, env.pauseRequestPath, sigCh); reason == "signal" {
				return 143
			}
		}

		emitStarted()

		if rule.QuotaWindow != nil {
			writeQuotaState(env.stateDir, rule.QuotaWindow)
			msg := "rate limit exceeded"
			emitEnv("event", "durable", "run.terminal.failed", map[string]any{
				"command_id": commandID,
				"kind":       "run_terminal",
				"terminal":   "failed",
				"reason":     msg,
				"text":       msg,
			})
			fmt.Fprintln(stderr, "muse: rate limit exceeded")
			return 1
		}

		if rule.Refusal != nil {
			emitEnv("status", "ephemeral", "run.output.delta", map[string]any{"command_id": commandID, "kind": "run_output_delta", "text": rule.Refusal.Message})
			emitEnv("event", "durable", "run.usage", map[string]any{
				"command_id": commandID, "kind": "run_usage", "calls": calls,
				"models": []any{map[string]any{"model": model, "calls": calls, "input_tokens": totalIn, "output_tokens": totalOut, "cached_tokens": totalCache, "reasoning_tokens": totalReason}},
			})
			emitEnv("event", "durable", "run.terminal.completed", map[string]any{"command_id": commandID, "kind": "run_terminal", "terminal": "completed", "reason": nil, "text": rule.Refusal.Message})
			return 0
		}

		if rule.RepeatCall != nil {
			res := ws.Run(ctx, rule.RepeatCall.ToolCall)
			lastToolResult = res.Text
			lastToolErr = res.IsError
			_, curTurn := eng.Position()
			if curTurn >= rule.RepeatCall.Count {
				msg := "repeating tool call limit reached"
				emitEnv("event", "durable", "run.terminal.failed", map[string]any{"command_id": commandID, "kind": "run_terminal", "terminal": "failed", "reason": msg, "text": msg})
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
			text := joinText(rule.Text, footerText(rule.End))
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			emitEnv("status", "ephemeral", "run.output.delta", map[string]any{"command_id": commandID, "kind": "run_output_delta", "text": text})
			emitEnv("event", "durable", "run.usage", map[string]any{
				"command_id": commandID, "kind": "run_usage", "calls": calls,
				"models": []any{map[string]any{"model": model, "calls": calls, "input_tokens": totalIn, "output_tokens": totalOut, "cached_tokens": totalCache, "reasoning_tokens": totalReason}},
			})
			emitEnv("event", "durable", "run.terminal.completed", map[string]any{"command_id": commandID, "kind": "run_terminal", "terminal": "completed", "reason": nil, "text": text})
			return 0
		}
	}
}

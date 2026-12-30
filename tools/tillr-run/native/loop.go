package native

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/buildstamp"
)

const (
	ExitOK      = 0
	ExitFailed  = 1
	ExitRefused = 2

	defaultMaxTurns            = 100
	maxBurstRateLimitRetry     = 3
	maxBurstRetryAfter         = 30 * time.Second
	DefaultModelTimeoutRetries = 2
	defaultRetryBackoffBase    = 250 * time.Millisecond
)

// ToolExecutor runs tool calls requested by the model. Slice 1 ships no
// built-in file or shell tools (Slices 2-4 add them); tests inject mock
// executors to exercise tool-call turns, turn-gap pauses, and resume repair.
type ToolExecutor interface {
	Definitions() []ToolDef
	Execute(ctx context.Context, call ContentBlock) (string, bool)
}

// Config holds the inputs for one native-agent execution.
type Config struct {
	Backend             string
	Model               string
	Effort              string
	Account             string
	SessionID           string
	ArtifactDir         string
	ArtifactsDir        string
	WorkDir             string
	DurableDir          string
	BaseSHA             string
	EndingCapability    string
	ReadOnly            bool
	NonLanding          bool
	AllowNoChange       *bool
	AllowUnchangedPiece *bool
	BriefPath           string
	ResumePromptPath    string
	SessionMode         string
	PauseRequestPath    string
	HarnessRecordPath   string
	HarnessVersion      string
	Probe               bool
	MaxTurns            int
	MaxKeepGoingNudges  int
	RepeatWarnThreshold int
	RepeatHardCap       int
	RetryBackoffBase    time.Duration
	MaxTimeoutRetries   *int
	RetrySleep          func(ctx context.Context, d time.Duration) bool
}

func writeHarnessRecord(path, version string) error {
	if path == "" {
		return nil
	}
	v := strings.TrimSpace(version)
	if v == "" {
		v = strings.TrimSpace(buildstamp.Read().String())
	}
	if v == "" {
		v = "dev"
	}
	return os.WriteFile(path, []byte("tillr-native/"+v+"\n"), 0o644)
}

func pauseRequested(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

type streamEmitter struct {
	w io.Writer
}

func (e *streamEmitter) emit(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = e.w.Write(raw)
	return err
}

func nowMillis() int64 {
	return time.Now().UTC().UnixMilli()
}

func sleepOrStop(ctx context.Context, d time.Duration, pausePath string, sleep func(context.Context, time.Duration) bool) bool {
	if sleep != nil {
		if pauseRequested(pausePath) || ctx.Err() != nil {
			return false
		}
		return sleep(ctx, d) && !pauseRequested(pausePath) && ctx.Err() == nil
	}
	if d <= 0 {
		return !pauseRequested(pausePath) && ctx.Err() == nil
	}
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if pauseRequested(pausePath) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return !pauseRequested(pausePath)
		case <-ticker.C:
		}
	}
}

func usagePayload(u Usage) map[string]any {
	m := map[string]any{
		"input":       u.Input,
		"output":      u.Output,
		"cacheRead":   u.CacheRead,
		"cacheWrite":  u.CacheWrite,
		"reasoning":   u.Reasoning,
		"totalTokens": u.EffectiveTotal(),
	}
	if u.CostUSD != nil {
		m["cost"] = map[string]any{"total": *u.CostUSD}
	}
	return m
}

func assistantContentPayload(blocks []ContentBlock) []map[string]any {
	out := make([]map[string]any, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case BlockText:
			out = append(out, map[string]any{"type": "text", "text": b.Text})
		case BlockThinking:
			m := map[string]any{"type": "thinking", "thinking": b.Thinking}
			if b.Signature != "" {
				m["signature"] = b.Signature
			}
			out = append(out, m)
		case BlockToolUse:
			out = append(out, map[string]any{
				"type":  "toolCall",
				"id":    b.ID,
				"name":  b.Name,
				"input": b.Input,
			})
		}
	}
	return out
}

func newProbeSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// Run executes the single-item turn, session, and pause loop against provider,
// writing JSONL stream events to out and returning the process exit code.
func Run(ctx context.Context, cfg Config, provider Provider, executor ToolExecutor, out io.Writer) int {
	if provider == nil {
		return ExitRefused
	}
	if err := writeHarnessRecord(cfg.HarnessRecordPath, cfg.HarnessVersion); err != nil {
		return ExitFailed
	}

	mode := cfg.SessionMode
	if mode == "" {
		mode = "new"
	}

	endingCfg := endingConfig{}
	if !cfg.Probe {
		endingCfg = resolveEndingConfig(cfg)
	}

	var (
		sess *Session
		err  error
	)
	if cfg.Probe {
		if !ValidateUUID(cfg.SessionID) {
			sid, err := newProbeSessionID()
			if err != nil {
				return ExitFailed
			}
			cfg.SessionID = sid
		}
		sess = &Session{
			Header: SessionHeader{
				SessionID: cfg.SessionID,
				Backend:   cfg.Backend,
				Model:     cfg.Model,
				Effort:    cfg.Effort,
			},
			Messages: []Message{{
				Role:    RoleUser,
				Content: []ContentBlock{{Type: BlockText, Text: "Reply with one word: ok."}},
			}},
		}
		executor = nil
	} else {
		switch mode {
		case "new":
			sess, err = OpenNewSession(cfg.ArtifactDir, SessionHeader{
				SessionID: cfg.SessionID,
				Backend:   cfg.Backend,
				Model:     cfg.Model,
				Effort:    cfg.Effort,
			})
			if err != nil {
				return ExitRefused
			}
			promptPath := cfg.ResumePromptPath
			if promptPath == "" {
				promptPath = cfg.BriefPath
			}
			promptBytes, err := os.ReadFile(promptPath)
			if err != nil {
				return ExitRefused
			}
			if err := sess.AppendMessage(Message{
				Role:    RoleUser,
				Content: []ContentBlock{{Type: BlockText, Text: string(promptBytes)}},
			}); err != nil {
				return ExitFailed
			}
		case "resume":
			sess, err = LoadSession(cfg.ArtifactDir, cfg.SessionID)
			if err != nil {
				return ExitRefused
			}
			replayed, err := replayLandingAnswer(sess, endingCfg.DurableDir, cfg.ResumePromptPath)
			if err != nil {
				return ExitFailed
			}
			if !replayed {
				if _, err := sess.RepairInterruptedTools(); err != nil {
					return ExitFailed
				}
				if cfg.ResumePromptPath != "" {
					promptBytes, err := os.ReadFile(cfg.ResumePromptPath)
					if err != nil {
						return ExitRefused
					}
					if err := sess.AppendMessage(Message{
						Role:    RoleUser,
						Content: []ContentBlock{{Type: BlockText, Text: string(promptBytes)}},
					}); err != nil {
						return ExitFailed
					}
				}
			}
		default:
			return ExitRefused
		}
	}

	emit := &streamEmitter{w: out}
	_ = emit.emit(map[string]any{
		"type":      "session",
		"id":        cfg.SessionID,
		"model":     cfg.Model,
		"timestamp": nowMillis(),
	})
	_ = emit.emit(map[string]any{
		"type":      "agent_start",
		"timestamp": nowMillis(),
	})

	maxTurns := cfg.MaxTurns
	if cfg.Probe {
		maxTurns = 1
	} else if maxTurns <= 0 {
		maxTurns = defaultMaxTurns
	}
	backoffBase := cfg.RetryBackoffBase
	if backoffBase <= 0 {
		backoffBase = defaultRetryBackoffBase
	}

	var toolDefs []ToolDef
	if executor != nil {
		toolDefs = executor.Definitions()
	}
	toolDefs = mergeEndingToolDefinitions(toolDefs, endingCfg)

	nudges := 0
	repeats := newRepeatTracker(cfg.RepeatWarnThreshold, cfg.RepeatHardCap)

	for turn := 1; turn <= maxTurns; turn++ {
		if pauseRequested(cfg.PauseRequestPath) {
			return ExitOK
		}
		if ctx.Err() != nil {
			return ExitFailed
		}

		resp, exitCode, paused := runProviderTurn(ctx, cfg, sess, toolDefs, provider, emit, turn, backoffBase)
		if paused {
			return ExitOK
		}
		if exitCode != ExitOK {
			return exitCode
		}

		if !cfg.Probe {
			if err := sess.AppendMessage(Message{
				Role:    RoleAssistant,
				Content: resp.Content,
			}); err != nil {
				return ExitFailed
			}
		}

		modelName := resp.Model
		if modelName == "" {
			modelName = cfg.Model
		}
		msgID := resp.ID
		if msgID == "" {
			msgID = fmt.Sprintf("turn-%d", turn)
		}
		stopReason := resp.StopReason
		if stopReason == "" {
			stopReason = StopEndTurn
		}
		endEvent := map[string]any{
			"type":      "message_end",
			"timestamp": nowMillis(),
			"message": map[string]any{
				"role":       RoleAssistant,
				"id":         msgID,
				"model":      modelName,
				"content":    assistantContentPayload(resp.Content),
				"stopReason": stopReason,
				"usage":      usagePayload(resp.Usage),
			},
		}
		if resp.TTFTMS > 0 {
			endEvent["ttftMs"] = resp.TTFTMS
		}
		if resp.DurationMS > 0 {
			endEvent["durationMs"] = resp.DurationMS
		}
		_ = emit.emit(endEvent)

		var toolCalls []ContentBlock
		for _, blk := range resp.Content {
			if blk.Type == BlockToolUse {
				toolCalls = append(toolCalls, blk)
			}
		}
		if len(toolCalls) == 0 || cfg.Probe {
			if cfg.Probe && (stopReason == "error" || stopReason == "aborted") {
				return ExitFailed
			}
			if !cfg.Probe && !pauseRequested(cfg.PauseRequestPath) {
				if endingCfg.CallSuspends() && !endingCfg.ReadOnly && endingCfg.DurableDir != "" {
					var notices []string
					if notice, _ := run.CheckTurnGapTrunkGreen(endingCfg.DurableDir, cfg.WorkDir, endingCfg.BaseSHA, toolRebaseTrunk); notice != "" {
						_ = emit.emit(map[string]any{
							"type":      "message_end",
							"timestamp": nowMillis(),
							"message": map[string]any{
								"role":       "custom",
								"customType": "trunk-green-notice",
								"content":    notice,
							},
						})
						notices = append(notices, notice)
					}
					if notice, _ := run.CheckTurnGapTrunkOverlap(endingCfg.DurableDir, cfg.WorkDir, endingCfg.BaseSHA, toolRebaseTrunk); notice != "" {
						_ = emit.emit(map[string]any{
							"type":      "message_end",
							"timestamp": nowMillis(),
							"message": map[string]any{
								"role":       "custom",
								"customType": "trunk-overlap-notice",
								"content":    notice,
							},
						})
						notices = append(notices, notice)
					}
					if len(notices) > 0 {
						if err := sess.AppendMessage(Message{
							Role:    RoleUser,
							Content: []ContentBlock{{Type: BlockText, Text: strings.Join(notices, "\n\n")}},
						}); err != nil {
							return ExitFailed
						}
						continue
					}
				}
				if footer := footerResult(extractAssistantText(resp.Content)); footer == "done" || footer == "no_change" || footer == "blocked" {
					if err := validateEndingOutputs(endingCfg, footer != "blocked"); err != nil {
						limit := cfg.MaxKeepGoingNudges
						if limit <= 0 {
							limit = defaultMaxKeepGoingNudges
						}
						if nudges >= limit {
							return ExitFailed
						}
						nudges++
						if err := sess.AppendMessage(Message{Role: RoleUser, Content: []ContentBlock{{Type: BlockText, Text: err.Error()}}}); err != nil {
							return ExitFailed
						}
						continue
					}
				}
				if nudge, ok := keepGoingNudge(endingCfg, stopReason, extractAssistantText(resp.Content), nudges, cfg.MaxKeepGoingNudges); ok {
					nudges++
					_ = emit.emit(map[string]any{
						"type":      "message_end",
						"timestamp": nowMillis(),
						"message": map[string]any{
							"role":       "custom",
							"customType": "tillr-goal",
							"content":    nudge,
						},
					})
					if err := sess.AppendMessage(Message{
						Role:    RoleUser,
						Content: []ContentBlock{{Type: BlockText, Text: nudge}},
					}); err != nil {
						return ExitFailed
					}
					continue
				}
			}
			_ = emit.emit(map[string]any{
				"type":      "agent_settled",
				"aborted":   false,
				"timestamp": nowMillis(),
			})
			return ExitOK
		}

		results := make([]ContentBlock, 0, len(toolCalls)+1)
		var recoveryWarnings []string
		batched := len(toolCalls) > 1
		for _, call := range toolCalls {
			_ = emit.emit(map[string]any{
				"type":       "tool_execution_start",
				"toolCallId": call.ID,
				"toolName":   call.Name,
				"timestamp":  nowMillis(),
			})
			var (
				resText string
				isErr   bool
				parked  bool
			)
			if isEndingTool(call.Name) {
				resText, isErr, parked = executeEndingTool(endingCfg, sess, call, batched)
				if parked {
					_ = emit.emit(map[string]any{
						"type":       "parked",
						"toolCallId": call.ID,
						"timestamp":  nowMillis(),
					})
					return ExitOK
				}
			} else if call.Name == toolRebaseTrunk && endingCfg.CallSuspends() && !endingCfg.ReadOnly {
				resText, isErr = executeRebaseTrunkTool(ctx, endingCfg, call)
			} else if executor == nil {
				resText = fmt.Sprintf("unknown tool %q", call.Name)
				isErr = true
			} else {
				resText, isErr = executor.Execute(ctx, call)
			}
			endPayload := map[string]any{
				"type":       "tool_execution_end",
				"toolCallId": call.ID,
				"toolName":   call.Name,
				"isError":    isErr,
				"timestamp":  nowMillis(),
			}
			if isErr && resText != "" {
				endPayload["result"] = map[string]any{
					"content": []map[string]any{{"type": "text", "text": resText}},
				}
			}
			_ = emit.emit(endPayload)
			repeatAction, streak, canonArgs := repeats.Observe(call, resText, isErr)
			if repeatAction == "ended" {
				_ = emit.emit(map[string]any{
					"type":      "loop_detected",
					"action":    "ended",
					"shape":     "same-call",
					"toolName":  call.Name,
					"args":      canonArgs,
					"streak":    streak,
					"timestamp": nowMillis(),
				})
				return ExitOK
			}
			if repeatAction == "recovered" {
				_ = emit.emit(map[string]any{
					"type":      "loop_detected",
					"action":    "recovered",
					"shape":     "same-call",
					"toolName":  call.Name,
					"args":      canonArgs,
					"streak":    streak,
					"timestamp": nowMillis(),
				})
				recoveryWarnings = append(recoveryWarnings, repeatRecoveryWarning(call.Name, streak))
			}
			results = append(results, ContentBlock{
				Type:      BlockToolResult,
				ToolUseID: call.ID,
				Content:   resText,
				IsError:   isErr,
			})
		}
		for _, warn := range recoveryWarnings {
			results = append(results, ContentBlock{
				Type: BlockText,
				Text: warn,
			})
		}
		if endingCfg.CallSuspends() && !endingCfg.ReadOnly && endingCfg.DurableDir != "" {
			if notice, _ := run.CheckTurnGapTrunkGreen(endingCfg.DurableDir, cfg.WorkDir, endingCfg.BaseSHA, toolRebaseTrunk); notice != "" {
				results = append(results, ContentBlock{
					Type: BlockText,
					Text: notice,
				})
			}
			if notice, _ := run.CheckTurnGapTrunkOverlap(endingCfg.DurableDir, cfg.WorkDir, endingCfg.BaseSHA, toolRebaseTrunk); notice != "" {
				results = append(results, ContentBlock{
					Type: BlockText,
					Text: notice,
				})
			}
		}

		if err := sess.AppendMessage(Message{
			Role:    RoleUser,
			Content: results,
		}); err != nil {
			return ExitFailed
		}

		if pauseRequested(cfg.PauseRequestPath) {
			return ExitOK
		}
	}

	return ExitFailed
}

func runProviderTurn(
	ctx context.Context,
	cfg Config,
	sess *Session,
	toolDefs []ToolDef,
	provider Provider,
	emit *streamEmitter,
	turn int,
	backoffBase time.Duration,
) (TurnResponse, int, bool) {
	burstRetries := 0
	timeoutRetries := 0
	maxTimeoutRetries := DefaultModelTimeoutRetries
	if cfg.MaxTimeoutRetries != nil {
		if *cfg.MaxTimeoutRetries < 0 {
			maxTimeoutRetries = 0
		} else {
			maxTimeoutRetries = *cfg.MaxTimeoutRetries
		}
	}
	for {
		if pauseRequested(cfg.PauseRequestPath) {
			return TurnResponse{}, ExitOK, true
		}
		msgID := fmt.Sprintf("turn-%d", turn)
		_ = emit.emit(map[string]any{
			"type":      "message_start",
			"timestamp": nowMillis(),
			"message": map[string]any{
				"role": RoleAssistant,
				"id":   msgID,
			},
		})

		req := TurnRequest{
			SessionID: cfg.SessionID,
			Model:     cfg.Model,
			Effort:    cfg.Effort,
			Messages:  append([]Message(nil), sess.Messages...),
			Tools:     toolDefs,
		}
		resp, err := provider.StreamTurn(ctx, req, func(d StreamDelta) {
			if d.Delta == "" {
				return
			}
			_ = emit.emit(map[string]any{
				"type":      "message_update",
				"timestamp": nowMillis(),
				"assistantMessageEvent": map[string]any{
					"type":  d.Type,
					"delta": d.Delta,
				},
			})
		})
		if err == nil {
			return resp, ExitOK, false
		}

		var rle *RateLimitError
		if errors.As(err, &rle) {
			if !rle.Terminal && rle.RetryAfter > 0 && rle.RetryAfter <= maxBurstRetryAfter && burstRetries < maxBurstRateLimitRetry {
				burstRetries++
				if !sleepOrStop(ctx, rle.RetryAfter, cfg.PauseRequestPath, cfg.RetrySleep) {
					if pauseRequested(cfg.PauseRequestPath) {
						return TurnResponse{}, ExitOK, true
					}
					return TurnResponse{}, ExitFailed, false
				}
				continue
			}
			info := rle.Window
			if info == nil {
				info = &RateLimitInfo{
					RateLimitType: "quota",
					Utilization:   1,
					Status:        "rejected",
				}
			}
			if info.Status == "" {
				info.Status = "rejected"
			}
			if info.Utilization == 0 && info.Status == "rejected" {
				info.Utilization = 1
			}
			_ = emit.emit(map[string]any{
				"type":            "rate_limit_event",
				"timestamp":       nowMillis(),
				"rate_limit_info": info,
			})
			return TurnResponse{}, ExitFailed, false
		}

		var te *TimeoutError
		if errors.As(err, &te) {
			_ = emit.emit(map[string]any{
				"type":      "message_end",
				"timestamp": nowMillis(),
				"message": map[string]any{
					"role":         RoleAssistant,
					"id":           msgID,
					"model":        cfg.Model,
					"stopReason":   StopError,
					"errorMessage": te.Error(),
				},
			})
			if timeoutRetries < maxTimeoutRetries {
				timeoutRetries++
				if !sleepOrStop(ctx, backoffBase*time.Duration(timeoutRetries), cfg.PauseRequestPath, cfg.RetrySleep) {
					if pauseRequested(cfg.PauseRequestPath) {
						return TurnResponse{}, ExitOK, true
					}
					return TurnResponse{}, ExitFailed, false
				}
				continue
			}
			return TurnResponse{}, ExitFailed, false
		}

		_ = emit.emit(map[string]any{
			"type":      "message_end",
			"timestamp": nowMillis(),
			"message": map[string]any{
				"role":         RoleAssistant,
				"id":           msgID,
				"model":        cfg.Model,
				"stopReason":   StopError,
				"errorMessage": err.Error(),
			},
		})
		return TurnResponse{}, ExitFailed, false
	}
}

// RunCLI implements the `tillr-run native-agent` face invoked by backends/native/run-native.
func RunCLI(args []string, stdout, stderr io.Writer) int {
	const prog = "native-agent"
	fs := flag.NewFlagSet("tillr-run "+prog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "Usage: tillr-run native-agent [flags]")
		fmt.Fprintln(stderr, "Ending tools check staged JSON and allow only effective filer criterion IDs in left_undone. Use an exact saved request quote when no filer criterion applies. Correct validation errors in the same session.")
		fs.PrintDefaults()
	}
	backend := fs.String("backend", "", "the backend name from staging")
	model := fs.String("model", "", "the model id from staging")
	effort := fs.String("effort", "", "the reasoning effort tier")
	account := fs.String("account", "", "optional provider account slug")
	defaultBrief := "../brief.md"
	if v := strings.TrimSpace(os.Getenv("TILLR_BRIEF_PATH")); v != "" {
		defaultBrief = v
	}
	brief := fs.String("brief", defaultBrief, "path to the staged brief")
	target := fs.String("target", "", "target working directory")
	sessionID := fs.String("session-id", "", "stager-minted session UUID")
	timeoutSec := fs.String("timeout", "", "optional run wall in seconds (enforced by tillr-run exec)")
	probe := fs.Bool("probe", false, "run a bounded, tool-free, sessionless single-turn smoke probe")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitRefused
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", prog, fs.Arg(0))
		return ExitRefused
	}
	if *backend == "" || *model == "" {
		fmt.Fprintf(stderr, "%s: --backend and --model are required\n", prog)
		return ExitRefused
	}
	var wallSec int
	if *timeoutSec != "" {
		n, err := strconv.Atoi(*timeoutSec)
		if err != nil || n < 0 {
			fmt.Fprintf(stderr, "%s: --timeout must be a non-negative integer, got %q\n", prog, *timeoutSec)
			return ExitRefused
		}
		wallSec = n
	}
	if *probe && wallSec <= 0 {
		wallSec = 60
	}
	workDir := strings.TrimSpace(*target)
	if workDir == "" {
		if wd, err := os.Getwd(); err == nil {
			workDir = wd
		}
	}
	if workDir != "" {
		if abs, err := filepath.Abs(workDir); err == nil {
			workDir = abs
		}
	}

	var briefAbs, artifactDir, sid string
	if !*probe {
		var err error
		briefAbs, err = filepath.Abs(*brief)
		if err != nil {
			fmt.Fprintf(stderr, "%s: resolving brief path: %v\n", prog, err)
			return ExitRefused
		}
		artifactDir = filepath.Dir(briefAbs)

		sid = strings.TrimSpace(*sessionID)
		if sid == "" {
			if raw, err := os.ReadFile(filepath.Join(artifactDir, "session-id")); err == nil {
				sid = strings.TrimSpace(string(raw))
			}
		}
		if !ValidateUUID(sid) {
			fmt.Fprintf(stderr, "%s: refused: missing or invalid session-id %q\n", prog, sid)
			return ExitRefused
		}
	} else {
		var err error
		sid, err = newProbeSessionID()
		if err != nil {
			fmt.Fprintf(stderr, "%s: minting probe session-id: %v\n", prog, err)
			return ExitFailed
		}
	}

	var provider Provider
	var err error
	timeouts, err := ResolveBedrockTimeouts(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%s: refused: %v\n", prog, err)
		return ExitRefused
	}
	mockURL := strings.TrimSpace(os.Getenv("TILLR_NATIVE_MOCK_URL"))
	bedrockMock := strings.TrimSpace(os.Getenv("TILLR_BEDROCK_MOCK_URL"))
	if bedrockMock != "" {
		// Refuse a non-loopback endpoint before any credential is read or any
		// network I/O happens.
		if _, err := ValidateBedrockMockURL(bedrockMock); err != nil {
			fmt.Fprintf(stderr, "%s: refused: %v\n", prog, err)
			return ExitRefused
		}
		if mockURL != "" {
			fmt.Fprintf(stderr, "%s: refused: TILLR_NATIVE_MOCK_URL and TILLR_BEDROCK_MOCK_URL are both set\n", prog)
			return ExitRefused
		}
	}
	if mockURL != "" {
		provider, err = NewLoopbackProvider(mockURL, nil)
		if err != nil {
			fmt.Fprintf(stderr, "%s: refused: %v\n", prog, err)
			return ExitRefused
		}
	} else if modelID, ok := ParseBedrockModelID(*model); ok {
		auth, err := ResolveBedrockAuth(*model, *account, os.Getenv)
		if err != nil {
			fmt.Fprintf(stderr, "run-native: refused: %v\n", err)
			return ExitRefused
		}
		region := ResolveBedrockRegion(modelID, *account, os.Getenv)
		provider, err = NewBedrockProvider(BedrockConfig{
			Region:            region,
			Auth:              auth,
			BaseURL:           bedrockMock,
			HeaderTimeout:     timeouts.HeaderTimeout,
			StreamIdleTimeout: timeouts.StreamIdleTimeout,
		})
		if err != nil {
			fmt.Fprintf(stderr, "run-native: refused: %v\n", err)
			return ExitRefused
		}
	} else {
		fmt.Fprintf(stderr, "%s: refused: no live provider wire adapter configured for model %q\n", prog, *model)
		return ExitRefused
	}

	seat := strings.TrimSpace(os.Getenv("TILLR_SEAT"))
	access := strings.TrimSpace(os.Getenv("TILLR_ACCESS"))
	readOnly := *probe || seat == "triage" || access == "read_only" || (access == "" && strings.TrimSpace(os.Getenv("TILLR_READ_ONLY_GROUP")) != "")
	nonLanding := strings.TrimSpace(os.Getenv("TILLR_NON_LANDING")) == "1"
	durableDir := strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR"))
	artifactsDir := strings.TrimSpace(os.Getenv("TILLR_OUTPUTS_DIR"))
	var toolset ToolExecutor
	if !*probe {
		toolset = NewToolsetWithBash(FencePolicy{
			WorkDir:      workDir,
			ArtifactDir:  artifactDir,
			ArtifactsDir: artifactsDir,
			DurableDir:   durableDir,
			ProgressFile: strings.TrimSpace(os.Getenv("TILLR_PROGRESS_FILE")),
			ReadOnly:     readOnly,
		}, BashConfig{
			RepoRoot:   strings.TrimSpace(os.Getenv("TILLR_REPO_ROOT")),
			TraceDir:   strings.TrimSpace(os.Getenv("TILLR_TRACE_DIR")),
			NonLanding: nonLanding,
		})
	}

	maxTurns := 0
	if rawMaxTurns := strings.TrimSpace(os.Getenv("TILLR_MAX_TURNS")); rawMaxTurns != "" {
		if n, err := strconv.Atoi(rawMaxTurns); err == nil && n > 0 {
			maxTurns = n
		}
	}
	timeoutRetries := timeouts.TimeoutRetries
	cfg := Config{
		Backend:           *backend,
		Model:             *model,
		Effort:            *effort,
		Account:           *account,
		SessionID:         sid,
		ArtifactDir:       artifactDir,
		ArtifactsDir:      artifactsDir,
		WorkDir:           workDir,
		DurableDir:        durableDir,
		BaseSHA:           strings.TrimSpace(os.Getenv("TILLR_GOAL_BASE")),
		ReadOnly:          readOnly,
		NonLanding:        nonLanding,
		BriefPath:         briefAbs,
		ResumePromptPath:  os.Getenv("TILLR_RESUME_PROMPT_FILE"),
		SessionMode:       os.Getenv("TILLR_SESSION_MODE"),
		PauseRequestPath:  os.Getenv("TILLR_PAUSE_REQUEST"),
		HarnessRecordPath: os.Getenv("TILLR_HARNESS_RECORD_FILE"),
		MaxTurns:          maxTurns,
		MaxTimeoutRetries: &timeoutRetries,
		Probe:             *probe,
	}
	runCtx := context.Background()
	if *probe && wallSec > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(runCtx, time.Duration(wallSec)*time.Second)
		defer cancel()
	}
	return Run(runCtx, cfg, provider, toolset, stdout)
}

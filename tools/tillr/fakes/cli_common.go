package fakes

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// RunCLI dispatches a fake CLI invocation based on filepath.Base(prog):
// "pi", "claude", "agy", or "muse".
func RunCLI(prog string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch filepath.Base(prog) {
	case "pi":
		return runPiCLI(args, stdin, stdout, stderr)
	case "claude":
		return runClaudeCLI(args, stdin, stdout, stderr)
	case "agy":
		return runAgyCLI(args, stdin, stdout, stderr)
	case "muse":
		return runMuseCLI(args, stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "tillr-fake-harness: unknown dialect %q (expected pi, claude, agy, or muse)\n", filepath.Base(prog))
		return 2
	}
}

type cliEnv struct {
	scriptPath       string
	stateDir         string
	key              string
	seat             string
	node             string
	itemID           string
	runID            string
	sessionMode      string
	outputsDir       string
	progressFile     string
	pauseRequestPath string
	durableDir       string
	briefPath        string
	goalBase         string
	childRoot        string
	endingCapability string
}

func readCLIEnv(dialect, workDir string) cliEnv {
	e := cliEnv{
		scriptPath:       strings.TrimSpace(os.Getenv("TILLR_FAKE_SCRIPT")),
		stateDir:         strings.TrimSpace(os.Getenv("TILLR_FAKE_STATE_DIR")),
		key:              strings.TrimSpace(os.Getenv("TILLR_FAKE_KEY")),
		seat:             strings.TrimSpace(os.Getenv("TILLR_FAKE_SEAT")),
		node:             strings.TrimSpace(os.Getenv("TILLR_FAKE_NODE")),
		itemID:           strings.TrimSpace(os.Getenv("TILLR_FAKE_ITEM_ID")),
		runID:            strings.TrimSpace(os.Getenv("TILLR_RUN_ID")),
		sessionMode:      strings.TrimSpace(os.Getenv("TILLR_SESSION_MODE")),
		outputsDir:       strings.TrimSpace(os.Getenv("TILLR_OUTPUTS_DIR")),
		progressFile:     strings.TrimSpace(os.Getenv("TILLR_PROGRESS_FILE")),
		pauseRequestPath: strings.TrimSpace(os.Getenv("TILLR_PAUSE_REQUEST")),
		durableDir:       strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")),
		briefPath:        strings.TrimSpace(os.Getenv("BOARD_DRAIN_BRIEF")),
		goalBase:         strings.TrimSpace(os.Getenv("TILLR_GOAL_BASE")),
		childRoot:        strings.TrimSpace(os.Getenv("TILLR_CHILD_SESSIONS_ROOT")),
		endingCapability: strings.TrimSpace(os.Getenv("TILLR_FAKE_ENDING_CAPABILITY")),
	}
	if e.seat == "" {
		e.seat = strings.TrimSpace(os.Getenv("TILLR_SEAT"))
	}
	if e.node == "" {
		e.node = strings.TrimSpace(os.Getenv("TILLR_NODE_ID"))
	}
	if e.itemID == "" {
		e.itemID = strings.TrimSpace(os.Getenv("TILLR_ITEM_ID"))
	}
	if e.sessionMode == "" {
		e.sessionMode = "new"
	}
	if e.key == "" {
		if e.itemID != "" && e.node != "" {
			e.key = sanitizeKey(dialect + "-" + e.itemID + "-" + e.node)
		} else {
			e.key = dialect
		}
	}
	if e.scriptPath == "" {
		if dir := strings.TrimSpace(os.Getenv("TILLR_FAKE_SCRIPT_DIR")); dir != "" {
			if e.seat != "" {
				cand := filepath.Join(dir, e.seat+".json")
				if _, err := os.Stat(cand); err == nil {
					e.scriptPath = cand
				}
			}
			if e.scriptPath == "" {
				e.scriptPath = filepath.Join(dir, "script.json")
			}
		}
	}
	if e.endingCapability == "" {
		if e.briefPath != "" {
			capFile := filepath.Join(filepath.Dir(e.briefPath), "ending-capability")
			if raw, err := os.ReadFile(capFile); err == nil {
				v := strings.TrimSpace(string(raw))
				if v == "call-suspends" || v == "footer" {
					e.endingCapability = v
				}
			}
		}
		if e.endingCapability == "" {
			switch dialect {
			case "pi":
				if os.Getenv("TILLR_CALL_SUSPENDS") == "1" {
					e.endingCapability = "call-suspends"
				} else {
					e.endingCapability = "footer"
				}
			case "claude":
				if e.durableDir != "" {
					if _, err := os.Stat(filepath.Join(e.durableDir, "claude-mcp.json")); err == nil {
						e.endingCapability = "call-suspends"
					}
				}
				if e.endingCapability == "" {
					e.endingCapability = "footer"
				}
			default:
				e.endingCapability = "footer"
			}
		}
	}
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	return e
}

func sanitizeKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := strings.TrimLeft(b.String(), ".")
	if res == "" {
		return "cli"
	}
	return res
}

func (e cliEnv) openEngine(stderr io.Writer) (*Engine, error) {
	if e.scriptPath == "" {
		return nil, fmt.Errorf("TILLR_FAKE_SCRIPT is not set")
	}
	raw, err := os.ReadFile(e.scriptPath)
	if err != nil {
		return nil, fmt.Errorf("reading script %s: %w", e.scriptPath, err)
	}
	s, err := ParseScript(raw)
	if err != nil {
		return nil, err
	}
	eng, err := NewEngine(s, e.stateDir, e.key)
	if err != nil {
		return nil, err
	}
	eng.ItemID = e.itemID
	eng.RunID = e.runID
	if err := eng.BeginInvocation(); err != nil {
		return nil, err
	}
	return eng, nil
}

func (e cliEnv) workspace(workDir string) Workspace {
	return Workspace{
		Dir:          workDir,
		OutputsDir:   e.outputsDir,
		ProgressFile: e.progressFile,
	}
}

func (e cliEnv) barriers() Barriers {
	if e.stateDir == "" {
		return Barriers{}
	}
	return Barriers{Dir: filepath.Join(e.stateDir, "barriers")}
}

var captureCounter atomic.Int64

func captureCLIStream(stateDir, dialect string, data []byte) {
	if stateDir == "" || len(data) == 0 {
		return
	}
	dir := filepath.Join(stateDir, "captures")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	seq := captureCounter.Add(1)
	ext := ".jsonl"
	if dialect == "agy" {
		ext = ".json"
	}
	name := fmt.Sprintf("%04d-%d-%s%s", os.Getpid()%10000, seq, dialect, ext)
	_ = os.WriteFile(filepath.Join(dir, name), data, 0o644)
}

func writeQuotaState(stateDir string, q *QuotaWindow) {
	if stateDir == "" || q == nil {
		return
	}
	_ = os.MkdirAll(stateDir, 0o755)
	resetAt := time.Now().UTC().Add(time.Duration(q.ResetAfterSec) * time.Second).Format(time.RFC3339)
	payload := map[string]any{
		"five_hour": map[string]any{"utilization": 0, "resets_at": nil},
		"seven_day": map[string]any{"utilization": 0, "resets_at": nil},
	}
	kind := q.Kind
	if kind == "" {
		kind = "five_hour"
	}
	payload[kind] = map[string]any{
		"utilization": q.Utilization * 100.0,
		"resets_at":   resetAt,
	}
	if raw, err := json.MarshalIndent(payload, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(stateDir, "quota.json"), append(raw, '\n'), 0o644)
	}
}

func newFakeUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func hasRefusalText(s string) bool {
	return strings.Contains(strings.ToLower(s), "refus")
}

func signalByName(name string) syscall.Signal {
	switch strings.ToUpper(strings.TrimPrefix(name, "SIG")) {
	case "KILL":
		return syscall.SIGKILL
	case "TERM":
		return syscall.SIGTERM
	case "INT":
		return syscall.SIGINT
	case "USR1":
		return syscall.SIGUSR1
	case "ABRT":
		return syscall.SIGABRT
	default:
		return syscall.SIGTERM
	}
}

func waitSignalContext(sig ...os.Signal) (context.Context, <-chan os.Signal, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 4)
	if len(sig) > 0 {
		signal.Notify(ch, sig...)
	}
	return ctx, ch, func() {
		signal.Stop(ch)
		cancel()
	}
}

func waitBarrierOrSignal(ctx context.Context, bar Barriers, name, pauseReq string, sigCh <-chan os.Signal) string {
	if bar.Dir == "" {
		return "release"
	}
	_ = bar.Reach(name)
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		reason, err := bar.Wait(waitCtx, name, pauseReq)
		if err != nil {
			done <- "canceled"
			return
		}
		done <- reason
	}()
	select {
	case reason := <-done:
		return reason
	case <-sigCh:
		cancel()
		return "signal"
	}
}

func endingOfferPayload(e *End, callID, sessionID, transcript, cwd, baseSHA string) (string, map[string]any) {
	tool := "land"
	input := map[string]any{}
	switch e.Kind {
	case "obstacle":
		tool = "obstacle"
		input["kind"] = e.ObstacleKind
		for k, v := range e.Fields {
			input[k] = v
		}
	case "no_change":
		tool = "no_change"
		input["cause"] = e.Cause
		input["evidence"] = e.Evidence
		input["why_no_change"] = e.WhyNoChange
	default:
		if e.Summary != "" {
			input["summary"] = e.Summary
		}
	}
	offer := map[string]any{
		"tool":       tool,
		"call_id":    callID,
		"session_id": sessionID,
		"transcript": transcript,
		"cwd":        cwd,
		"base":       baseSHA,
		"base_sha":   baseSHA,
		"input":      input,
	}
	if e.Kind == "obstacle" {
		offer["kind"] = e.ObstacleKind
		offer["fields"] = e.Fields
	}
	if e.Kind == "no_change" {
		offer["cause"] = e.Cause
		offer["evidence"] = e.Evidence
		offer["why_no_change"] = e.WhyNoChange
	}
	return tool, offer
}

func toolCallJSONArgs(tc ToolCall) map[string]any {
	b, _ := json.Marshal(tc)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	delete(m, "tool")
	return m
}

func readAllPrompt(stdin io.Reader) string {
	if stdin == nil {
		return ""
	}
	raw, _ := io.ReadAll(stdin)
	return string(raw)
}

type streamRecorder struct {
	w   io.Writer
	buf bytes.Buffer
}

func (r *streamRecorder) WriteLine(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = r.w.Write(b)
	_, _ = r.buf.Write(b)
}

func (r *streamRecorder) WriteRaw(s string) {
	_, _ = io.WriteString(r.w, s)
	_, _ = io.WriteString(&r.buf, s)
}

func (r *streamRecorder) Bytes() []byte {
	return r.buf.Bytes()
}

func intEnvOrDefault(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func callIDTag(runID, fallback string) string {
	src := strings.TrimSpace(runID)
	if src == "" {
		src = strings.TrimSpace(fallback)
	}
	if src == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:4])
}

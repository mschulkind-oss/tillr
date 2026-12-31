package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/forwardprogress"
)

// SettledSampleInterval and SettledIdleSamples define the completed-session rule:
// five consecutive one-second observations with neither output nor process-group CPU.
const SettledSampleInterval = time.Second
const SettledIdleSamples = 5

type settledEnd struct{ settledAt, endedAt string }

type settledMonitor struct {
	records                                            func() error
	disabled                                           bool
	log, stderr, backendDir, adapter, backend, durable string
	endingCapability                                   string
	blockingPaused                                     bool
	offerCheckPaused                                   bool
	wall                                               *pauseableWall
	wallTimedOut                                       bool
	heartbeatPath, heartbeatSignature                  string
	freshnessRevision                                  int64
	streamFreshnessOnly                                bool
	workDir                                            string
	pid                                                int
	bufferedEnvelope                                   bool
	livenessInitialized                                bool
	silenceLivenessInitialized                         bool
	lastHead, lastProgressSig, lastLivenessCPU         string
	lastSilenceCPU                                     string
	silenceLivenessRevision                            int64
	offset, startOffset                                int64
	partial                                            []byte
	settledAt                                          string
	revision, checkedRevision                          int64
	ready                                              bool
	lastActivity                                       string
	cpu                                                func(int) (string, error)
	idle                                               int
	end                                                *settledEnd
	// harnessEnded is the adapter's statement that it ended a settled harness.
	harnessEnded string
	// repeating is the call pi named when it ended the session for repeating it.
	repeating *RepeatingCall
	// loopRecovery summarizes any in-run loop recoveries pi performed.
	loopRecovery *LoopRecovery
	// providerError can also come from a retry failure without an assistant turn.
	providerError          string
	terminalAssistantError bool
	// parked says a landing-call offer was staged; it cannot mask a terminal assistant error.
	parked           bool
	deferredDelivery bool
	// fault is the adapter's own fault record, read from the run's scratch directory.
	fault           map[string]any
	after           func(time.Duration) <-chan time.Time
	silence         *silenceWatchdog
	silenceTimedOut bool
	stallDetector   *toolCallStallDetector
	stall           *toolCallStall
	// recorder records when the run shows work, for the drain's committed-run clock.
	recorder *activityRecorder
	// progress is deliberately independent from the settlement/watchdog revisions: it
	// advances only on native model, request, and tool stream events.
	progress *forwardprogress.Clock
	// progressDirty says progress holds a change the sidecar does not have yet.
	progressDirty bool
	// writeProgress publishes the snapshot; nil means forwardprogress.WriteSidecar.
	writeProgress func(string, forwardprogress.Snapshot) error
	// walled says the run has a finite wall, which then bounds a quiet bash call.
	walled bool
	// openBash holds the ids of bash tool calls that started and have not ended.
	openBash map[string]struct{}
}

func (m *settledMonitor) hasDeferredLandOffer() bool {
	if !isClaudeBackend(m.backend) || strings.TrimSpace(m.durable) == "" {
		return false
	}
	offer, err := readBlockingCallRecord(filepath.Join(m.durable, "landing-offer.json"))
	return err == nil && offer != nil && blockingCallString(offer, "tool") == "land" && blockingCallString(offer, "call_id") != ""
}

// updateBlockingPause synchronizes idle timers with a live call-blocks offer.
// It is called by the wait loop so answer and settlement resume timing immediately.
func (m *settledMonitor) updateBlockingPause() bool {
	pending := shouldPauseForBlockingCall(m.endingCapability, m.durable)
	if pending != m.blockingPaused {
		m.blockingPaused = pending
	}
	m.syncWallPause()
	m.syncSilencePause()
	return pending
}

// observeFault reads the adapter's fault record, if it wrote one, and says whether the
// run has one. The record is the whole signal: no harness's stream is read.
func (m *settledMonitor) observeFault() bool {
	if m.fault != nil {
		return true
	}
	if m.durable == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(m.durable, AdapterFaultFile))
	if err != nil {
		return false
	}
	var rec map[string]any
	if json.Unmarshal(raw, &rec) != nil || rec == nil {
		return false
	}
	m.fault = rec
	return true
}

// observe reads only this execution's new stream, never the preceding resumed segment.
// Only a top-level event is evidence of settlement, not a quoted event in model text.
func (m *settledMonitor) observe() error {
	return m.observeAt(time.Now())
}

func (m *settledMonitor) observeAt(observedAt time.Time) error {
	return m.observeStream(observedAt, false)
}

func (m *settledMonitor) observeFinal(observedAt time.Time) error {
	return m.observeStream(observedAt, true)
}

func (m *settledMonitor) observeStream(observedAt time.Time, final bool) error {
	f, err := os.Open(m.log)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(m.offset, io.SeekStart); err != nil {
		return err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	m.offset += int64(len(b))
	m.revision += int64(len(b))
	m.freshnessRevision += int64(len(b))
	if m.heartbeatPath != "" {
		if signature := progressFileSignatureAt(m.heartbeatPath); signature != "" && signature != m.heartbeatSignature {
			m.heartbeatSignature = signature
			m.revision++
			m.freshnessRevision++
		}
	}
	if m.bufferedEnvelope {
		m.observeBufferedLiveness()
	}
	m.partial = append(m.partial, b...)
	// At process exit the last JSON event may be complete without a newline.
	if final && len(m.partial) > 0 && m.partial[len(m.partial)-1] != '\n' {
		m.partial = append(m.partial, '\n')
	}
	for {
		idx := bytes.IndexByte(m.partial, '\n')
		if idx < 0 {
			break
		}
		line := m.partial[:idx]
		m.partial = m.partial[idx+1:]
		var e struct {
			Type         string          `json:"type"`
			Aborted      bool            `json:"aborted"`
			After        string          `json:"after"`
			Reason       string          `json:"reason"`
			Actions      []string        `json:"actions"`
			Exit         *int            `json:"harness_exit"`
			Tool         string          `json:"toolName"`
			ToolCallID   string          `json:"toolCallId"`
			Args         json.RawMessage `json:"args"`
			Streak       int             `json:"streak"`
			Action       string          `json:"action"`
			Shape        string          `json:"shape"`
			TokensBefore int64           `json:"tokensBefore"`
			TokensAfter  int64           `json:"tokensAfter"`
			Message      *providerTurn   `json:"message"`
			Messages     []providerTurn  `json:"messages"`
			Success      *bool           `json:"success"`
			FinalError   string          `json:"finalError"`
			IsError      bool            `json:"is_error"`
			Subtype      string          `json:"subtype"`
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		m.observeNativeProgress(line)
		if isClaudeBackend(m.backend) {
			// Claude Code's settlement is its final `result`. It stays alive after one when
			// a plugin or background task can still prompt it; a prompt opens a new turn,
			// which takes the evidence back.
			switch {
			case e.Type == "result" && !e.IsError:
				m.settledAt = time.Now().UTC().Format(time.RFC3339Nano)
			case e.Type == "result", e.Type == "assistant", e.Type == "user",
				e.Type == "system" && e.Subtype == "init":
				m.unsettle()
			}
		}
		m.noteBashCall(e.Type, e.Tool, e.ToolCallID)
		switch e.Type {
		case "message", "message_end", "turn_end":
			if e.Message != nil {
				m.noteTurn(*e.Message)
			}
		case "agent_end":
			for i := len(e.Messages) - 1; i >= 0; i-- {
				if e.Messages[i].Role == "assistant" {
					m.noteTurn(e.Messages[i])
					break
				}
			}
		case "auto_retry_end":
			if e.Success != nil && !*e.Success && m.providerError == "" {
				m.providerError = providerMessage("", e.FinalError)
			}
		case "parked":
			m.parked = true
		case "agent_settled":
			if !e.Aborted {
				m.settledAt = time.Now().UTC().Format(time.RFC3339Nano)
			}
		case HarnessEndedEvent:
			m.harnessEnded = describeHarnessEnded(e.After, e.Reason, e.Actions, e.Exit)
		case LoopDetectedEvent:
			if e.Action == "recovered" {
				if m.loopRecovery == nil {
					m.loopRecovery = &LoopRecovery{}
				}
				m.loopRecovery.Count++
				if e.Shape != "" {
					m.loopRecovery.Shape = e.Shape
				}
				m.loopRecovery.TokensBefore = e.TokensBefore
				m.loopRecovery.TokensAfter = e.TokensAfter
			} else {
				m.repeating = repeatingCall(e.Tool, e.Action, e.Shape, e.Args, e.Streak)
			}
		case "agent_start":
			m.unsettle()
		}
		if m.stallDetector != nil && m.stall == nil {
			m.stallDetector.noteToolExecution(e.Type, e.Tool, e.ToolCallID, observedAt)
			if stall := m.stallDetector.observeLine(line); stall != nil {
				m.stall = stall
				if m.repeating == nil {
					rc := stall.RepeatingCall
					m.repeating = &rc
				}
			}
		}
	}
	m.publishNativeProgress()
	return nil
}

// observeNativeProgress applies one stream line to the four bounded forward-progress
// fields in memory; publishNativeProgress writes them once per observe pass.
// Heartbeats, log writes, CPU, and file status changes never enter this snapshot.
func (m *settledMonitor) observeNativeProgress(line []byte) {
	if m.progress == nil {
		m.progress = forwardprogress.NewClock()
		if snapshot, ok, err := forwardprogress.LoadSidecar(m.log); err == nil && ok {
			m.progress = forwardprogress.FromSnapshot(snapshot)
		}
	}
	if m.progress.ObserveAt(line, time.Now().UTC()) {
		m.progressDirty = true
	}
}

// publishNativeProgress writes the snapshot when this pass changed it. The write is synced,
// so it happens at most once per pass, not once per streamed line. A failed write stays
// pending for the next pass.
func (m *settledMonitor) publishNativeProgress() {
	if !m.progressDirty {
		return
	}
	write := m.writeProgress
	if write == nil {
		write = forwardprogress.WriteSidecar
	}
	if write(m.log, m.progress.Snapshot()) == nil {
		m.progressDirty = false
	}
}

// unsettle drops the settlement evidence when the session starts another turn.
func (m *settledMonitor) unsettle() {
	m.settledAt = ""
	m.ready = false
	m.idle = 0
}

// isClaudeBackend reports whether a backend is Claude Code: `claude` or a seat alias
// `claude-<role>`, the names run-claude accepts.
func isClaudeBackend(backend string) bool {
	return backend == "claude" || strings.HasPrefix(backend, "claude-")
}

func (m *settledMonitor) silenceRevision() int64 {
	if m.streamFreshnessOnly {
		return m.freshnessRevision
	}
	return m.revision + m.silenceLivenessRevision
}

// initSilenceLiveness captures a baseline process-group CPU signature for every
// backend. A streaming adapter may be silent for a long build while its child
// processes are still consuming CPU, changing membership, or making child exits.
func (m *settledMonitor) initSilenceLiveness() {
	if m.silenceLivenessInitialized {
		return
	}
	cpu, err := m.readLivenessCPU()
	if err != nil || cpu == "" {
		return
	}
	m.lastSilenceCPU = cpu
	m.silenceLivenessInitialized = true
}

// observeSilenceLiveness reports whether the process group was sampled. A failed
// observation is inconclusive, not evidence that a quiet process is idle.
func (m *settledMonitor) observeSilenceLiveness() bool {
	cpu, err := m.readLivenessCPU()
	if err != nil || cpu == "" {
		return false
	}
	if !m.silenceLivenessInitialized {
		m.lastSilenceCPU = cpu
		m.silenceLivenessInitialized = true
		return true
	}
	if cpu != m.lastSilenceCPU {
		m.lastSilenceCPU = cpu
		m.silenceLivenessRevision++
	}
	return true
}

// initBufferedLiveness captures the baseline liveness signals (HEAD commit,
// progress file signature, and process-group CPU snapshot) for a
// buffered-envelope backend so subsequent observe() calls detect forward
// progress even while run.log stays at 0 bytes.
func (m *settledMonitor) initBufferedLiveness() {
	if !m.bufferedEnvelope {
		return
	}
	if m.lastHead == "" {
		m.lastHead = readWorktreeHead(m.workDir)
	}
	m.lastProgressSig = progressFileSignature(m.durable)
	m.lastLivenessCPU = m.sampleLivenessCPU()
	m.livenessInitialized = true
}

func (m *settledMonitor) readLivenessCPU() (string, error) {
	if m.pid <= 0 {
		return "", fmt.Errorf("process group is unknown")
	}
	readCPU := m.cpu
	if readCPU == nil {
		readCPU = groupCPU
	}
	return readCPU(m.pid)
}

func (m *settledMonitor) sampleLivenessCPU() string {
	cpu, _ := m.readLivenessCPU()
	return cpu
}

// observeBufferedLiveness advances m.revision when a buffered-envelope run
// shows real process liveness (a new commit in workDir, a new progress event,
// or active CPU ticks in its process group) so the watchdog does not falsely
// kill an active run whose run.log is still 0 bytes.
func (m *settledMonitor) observeBufferedLiveness() {
	head := readWorktreeHead(m.workDir)
	prog := progressFileSignature(m.durable)
	cpu := m.sampleLivenessCPU()
	if !m.livenessInitialized {
		if m.lastHead != "" && head != "" && head != m.lastHead {
			m.revision++
		}
		m.lastHead = head
		m.lastProgressSig = prog
		m.lastLivenessCPU = cpu
		m.livenessInitialized = true
		return
	}
	if head != "" && head != m.lastHead {
		m.lastHead = head
		m.revision++
	}
	if prog != "" && prog != m.lastProgressSig {
		m.lastProgressSig = prog
		m.revision++
	}
	if cpu != "" && cpu != m.lastLivenessCPU {
		m.lastLivenessCPU = cpu
		m.revision++
	}
}

// providerTurn is the part of a Pi message that says how an assistant turn ended.
type providerTurn struct {
	Role         string `json:"role"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
}

// noteTurn follows completed assistant turns. A snapshot without a stop reason
// is not evidence that the assistant recovered from a provider error.
func (m *settledMonitor) noteTurn(t providerTurn) {
	if t.Role != "assistant" || t.StopReason == "" {
		return
	}
	m.terminalAssistantError = t.StopReason == "error"
	if m.terminalAssistantError {
		m.providerError = providerMessage(t.ErrorMessage, m.providerError)
		return
	}
	m.providerError = ""
}

func providerMessage(message, fallback string) string {
	if text := strings.TrimSpace(message); text != "" {
		return text
	}
	if text := strings.TrimSpace(fallback); text != "" {
		return text
	}
	return "the provider reported an error without a message"
}

// HarnessEndedEvent is the stream event an adapter appends when it ended a harness
// whose session had settled and that did not exit (tillr-run pi-stop-at-gap).
const HarnessEndedEvent = "tillr_harness_ended"

func canonicalToolArgs(raw json.RawMessage) (quoted, digest string) {
	text := "null"
	var args any
	if len(raw) > 0 && json.Unmarshal(raw, &args) == nil {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(args) == nil {
			text = strings.TrimSuffix(b.String(), "\n")
		}
	}
	quoted = text
	if len(quoted) > RepeatingCallArgsLimit {
		quoted = strings.ToValidUTF8(quoted[:RepeatingCallArgsLimit], "") + "…"
	}
	return quoted, fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

// repeatingCall is the record's statement of one `loop_detected` event. The arguments
// are re-encoded with sorted keys and no whitespace, so the digest does not depend on how
// the harness spaced them.
func repeatingCall(tool, action, shape string, raw json.RawMessage, streak int) *RepeatingCall {
	if tool == "" && shape != "no-tool" {
		tool = "unnamed tool"
	}
	quoted, digest := canonicalToolArgs(raw)
	return &RepeatingCall{
		Tool:       tool,
		Args:       quoted,
		ArgsDigest: digest,
		Streak:     streak,
		Action:     action,
		Shape:      shape,
	}
}

func describeHarnessEnded(after, reason string, actions []string, exit *int) string {
	if after == "" {
		after = "an unnamed event"
	}
	text := "ended at " + after
	if reason != "" {
		text += "; " + reason
	}
	if len(actions) > 0 {
		text += "; sent " + strings.Join(actions, ", then ")
	}
	if exit != nil {
		text += fmt.Sprintf("; harness exited %d", *exit)
	}
	return text
}

func resultFooter(b []byte) bool {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	switch strings.TrimSpace(lines[len(lines)-1]) {
	case "RESULT: done", "RESULT: blocked", "RESULT: failed", "RESULT: trunk-broken":
		return true
	}
	return false
}

// reportReady uses the adapter's own dialect reader. A reusable lane report is not
// evidence: the report must be extracted afresh from this execution's stream.
func (m *settledMonitor) reportReady(ctx context.Context) bool {
	if m.settledAt == "" {
		return false
	}
	if m.checkedRevision == m.revision {
		return m.ready
	}
	m.checkedRevision = m.revision
	stream, err := os.ReadFile(m.log)
	if err != nil || m.startOffset > int64(len(stream)) {
		m.ready = false
		return false
	}
	stream = stream[m.startOffset:]
	if m.backendDir == "" { // Raw fixture commands have a plain-text report.
		m.ready = resultFooter(stream)
		return m.ready
	}
	dir := filepath.Join(m.durable, "settled-probe")
	if os.MkdirAll(dir, 0700) != nil {
		m.ready = false
		return false
	}
	if err := os.Remove(filepath.Join(dir, "report.md")); err != nil && !os.IsNotExist(err) {
		m.ready = false
		return false
	}
	probeLog := filepath.Join(dir, "stream.log")
	if os.WriteFile(probeLog, stream, 0600) != nil {
		m.ready = false
		return false
	}
	readSpend(ctx, m.backendDir, m.adapter, m.backend, dir, probeLog, nil, "")
	b, err := os.ReadFile(filepath.Join(dir, "report.md"))
	m.ready = err == nil && resultFooter(b)
	return m.ready
}

// groupCPU describes all members of the harness's private process group, including
// helpers, by pid/start time/CPU ticks. Membership changes count as activity too.
// Linux /proc is required for this rule; unreadable counters never authorize a kill.
func groupCPU(pgid int) (string, error) {
	return groupCPUWithStat(pgid, os.ReadFile)
}

func groupCPUWithStat(pgid int, readStat func(string) ([]byte, error)) (string, error) {
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		raw, err := readStat(filepath.Join("/proc", entry.Name(), "stat"))
		// A process exiting between enumeration and stat can return ESRCH,
		// not just ENOENT. Neither is an unreadable counter for a live process.
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return "", err
		}
		end := strings.LastIndexByte(string(raw), ')')
		if end < 0 {
			return "", fmt.Errorf("invalid proc stat")
		}
		fields := strings.Fields(string(raw[end+1:]))
		if len(fields) < 20 {
			return "", fmt.Errorf("short proc stat")
		}
		group, err := strconv.Atoi(fields[2])
		if err != nil {
			return "", err
		}
		if group == pgid {
			fmt.Fprintf(&out, "%s:%s:%s:%s:%s:%s;", entry.Name(), fields[19], fields[11], fields[12], fields[13], fields[14])
		}
	}
	if out.Len() == 0 {
		return "", fmt.Errorf("harness group disappeared")
	}
	return out.String(), nil
}

func (m *settledMonitor) activity(pid int) (string, error) {
	readCPU := m.cpu
	if readCPU == nil {
		readCPU = groupCPU
	}
	cpu, err := readCPU(pid)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	out.WriteString(cpu)
	for _, path := range []string{m.log, m.stderr} {
		info, err := os.Stat(path)
		if os.IsNotExist(err) && path == m.stderr {
			continue
		}
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "%s:%d:%d;", path, info.Size(), info.ModTime().UnixNano())
	}
	return out.String(), nil
}

func (m *settledMonitor) sample(ctx context.Context, pid int) bool {
	if m.disabled {
		return false
	}
	if m.observe() != nil || !m.reportReady(ctx) {
		m.idle = 0
		m.lastActivity = ""
		return false
	}
	activity, err := m.activity(pid)
	if err != nil {
		m.idle = 0
		m.lastActivity = ""
		return false
	}
	if activity != m.lastActivity {
		m.idle = 0
	} else {
		m.idle++
	}
	m.lastActivity = activity
	return m.idle == SettledIdleSamples
}

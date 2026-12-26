package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-gate/gate"
)

const (
	// Unreadable is the obs.event kind for an artifact a reader could not read.
	Unreadable = "unreadable"

	ExcerptMax = 200

	// GitRetired is the git_state value because git trace2 recording was retired on 2026-11-17.
	GitRetired = "retired"

	// DefaultRuns is how many runs whole-queue aggregates read when --runs is omitted.
	DefaultRuns = 100
)

var (
	credentialRe = regexp.MustCompile(
		`(Bearer\s+\S+` +
			`|sk-[A-Za-z0-9_-]{16,}` +
			`|gh[pousr]_[A-Za-z0-9_]{20,}` +
			`|AKIA[0-9A-Z]{16}` +
			`|(--token|--api-key|--password|--secret)[= ]\S+)`,
	)

	testCommandRe = regexp.MustCompile(
		`(^|[\s;&|])(go test|pytest|py\.test|node --test|python3? [\w./-]*test[\w.-]*\.py` +
			`|just done|uvx? [\w-]+|npm (run )?test)\b`,
	)

	editTools = map[string]bool{"edit": true, "write": true}

	logMarkers = [][]byte{
		[]byte(`"session"`),
		[]byte(`"request_start"`),
		[]byte(`"tool_execution_start"`),
		[]byte(`"tool_execution_end"`),
		[]byte(`"turn_end"`),
		[]byte(`"system"`),
		[]byte(`"assistant"`),
		[]byte(`"user"`),
		[]byte(`"result"`),
		[]byte(`"rate_limit_event"`),
		[]byte(`"init"`),
		[]byte(`"step_update"`),
	}

	turnMarkers = [][]byte{
		[]byte(`"session"`),
		[]byte(`"turn_end"`),
		[]byte(`"system"`),
		[]byte(`"assistant"`),
		[]byte(`"result"`),
		[]byte(`"init"`),
		[]byte(`"step_update"`),
	}

	globalSeq atomic.Int64
)

func nextSeq() int64 {
	return globalSeq.Add(1)
}

func isoFromMs(ms *float64) *string {
	if ms == nil {
		return nil
	}
	v := int64(math.Floor(*ms))
	s := time.UnixMilli(v).UTC().Format("2006-01-02T15:04:05.000Z")
	return &s
}

func isoFromIntMs(ms *int64) *string {
	if ms == nil {
		return nil
	}
	s := time.UnixMilli(*ms).UTC().Format("2006-01-02T15:04:05.000Z")
	return &s
}

func isoFromText(text string) *string {
	if text == "" {
		return nil
	}
	if strings.HasSuffix(text, "Z") && strings.Contains(text, ".") {
		parts := strings.SplitN(text[:len(text)-1], ".", 2)
		frac := parts[1]
		if len(frac) > 3 {
			frac = frac[:3]
		}
		out := parts[0] + "." + frac + "Z"
		return &out
	}
	out := text
	return &out
}

func msFromISO(text string) (int64, bool) {
	if text == "" {
		return 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t, err = time.Parse("2006-01-02T15:04:05.999999999", text)
		if err != nil {
			return 0, false
		}
		t = t.UTC()
	}
	return t.UnixMilli(), true
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	n := 0
	for i := range s {
		if n == limit {
			return s[:i]
		}
		n++
	}
	return s
}

func scrub(text string, limit int) string {
	if text == "" {
		return ""
	}
	cleaned := credentialRe.ReplaceAllString(text, "[REDACTED]")
	return truncateRunes(cleaned, limit)
}

func traceRootDefault() string {
	if override := os.Getenv("TILLR_TRACE_ROOT"); override != "" {
		return override
	}
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = "."
		}
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "tillr-trace", "v1")
}

func marshalJSONNoEscape(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	// Encode appends a trailing newline; trim it.
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return string(b)
}

type TraceContext struct {
	RunID     string
	LaneID    *string
	ItemID    *string
	TickID    *string
	SessionID *string
	RouteID   *string
	SpanID    *string
	Worktree  *string
	Backend   *string
}

func (tc *TraceContext) clone() *TraceContext {
	if tc == nil {
		return &TraceContext{}
	}
	cp := *tc
	return &cp
}

type ObsRow struct {
	ObsID      string
	Seq        int64
	Kind       string
	TsStart    string
	TsEnd      *string
	DurationMs *int64
	Seam       *string
	RunID      string
	LaneID     *string
	ItemID     *string
	TickID     *string
	SessionID  *string
	RouteID    *string
	SpanID     *string
	Summary    *string
	Payload    string
	Source     string
}

type Rows struct {
	Rows    []ObsRow
	Origin  string
	Source  string
	Ordinal int
	slug    string
}

func sourceSlug(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])[:12]
}

func newRows(origin, source string) *Rows {
	return &Rows{
		Origin: origin,
		Source: source,
		slug:   sourceSlug(source),
	}
}

func (r *Rows) add(kind string, trace *TraceContext, tsStart string, tsEnd *string, durationMs *int64, seam *string, spanID *string, summary *string, payload map[string]any) {
	ordinal := r.Ordinal
	r.Ordinal++
	runID := "unattributed"
	if trace != nil && trace.RunID != "" {
		runID = trace.RunID
	}
	var laneID, itemID, tickID, sessionID, routeID, tcSpanID *string
	if trace != nil {
		laneID = trace.LaneID
		itemID = trace.ItemID
		tickID = trace.TickID
		sessionID = trace.SessionID
		routeID = trace.RouteID
		tcSpanID = trace.SpanID
	}
	effSpan := spanID
	if effSpan == nil || *effSpan == "" {
		effSpan = tcSpanID
	}
	if payload == nil {
		payload = map[string]any{}
	}
	r.Rows = append(r.Rows, ObsRow{
		ObsID:      fmt.Sprintf("obs-%s-%s-%06d", runID, r.slug, ordinal),
		Seq:        nextSeq(),
		Kind:       kind,
		TsStart:    tsStart,
		TsEnd:      tsEnd,
		DurationMs: durationMs,
		Seam:       seam,
		RunID:      runID,
		LaneID:     laneID,
		ItemID:     itemID,
		TickID:     tickID,
		SessionID:  sessionID,
		RouteID:    routeID,
		SpanID:     effSpan,
		Summary:    summary,
		Payload:    marshalJSONNoEscape(payload),
		Source:     r.Source,
	})
}

func (r *Rows) addUnreadable(trace *TraceContext, artifact, path, reason string) {
	runID := "unattributed"
	if trace != nil && trace.RunID != "" {
		runID = trace.RunID
	}
	var laneID, itemID, tickID, sessionID *string
	if trace != nil {
		laneID = trace.LaneID
		itemID = trace.ItemID
		tickID = trace.TickID
		sessionID = trace.SessionID
	}
	seam := "reader"
	spanID := "unreadable-" + artifact
	summary := fmt.Sprintf("%s: unreadable (%s)", artifact, reason)
	payload := map[string]any{
		"artifact": artifact,
		"path":     path,
		"reason":   reason,
	}
	r.Rows = append(r.Rows, ObsRow{
		ObsID:      fmt.Sprintf("obs-%s-unreadable-%s", runID, artifact),
		Seq:        nextSeq(),
		Kind:       Unreadable,
		TsStart:    nowISO(),
		TsEnd:      nil,
		DurationMs: nil,
		Seam:       &seam,
		RunID:      runID,
		LaneID:     laneID,
		ItemID:     itemID,
		TickID:     tickID,
		SessionID:  sessionID,
		RouteID:    nil,
		SpanID:     &spanID,
		Summary:    &summary,
		Payload:    marshalJSONNoEscape(payload),
		Source:     r.Source,
	})
}

type LogSummary struct {
	Turns      int
	TokensIn   int64
	TokensOut  int64
	CacheRead  int64
	CacheWrite int64
	Reasoning  int64
	HasTokens  bool
	CostUSD    float64
	HasCost    bool
	ToolCalls  int
	FinalText  string
	Models     []string
}

type Parsed struct {
	Rows    *Rows
	State   string
	Detail  string
	Summary LogSummary
}

type Stream struct {
	Bad       int
	Truncated bool
}

func (s *Stream) feed(parsed, complete bool) bool {
	if !parsed {
		if !complete {
			s.Truncated = true
			return false
		}
		s.Bad++
	}
	return true
}

func (s *Stream) state(rows int) (string, string) {
	if s.Truncated && s.Bad == 0 {
		return "truncated", fmt.Sprintf("%d rows, final line incomplete", rows)
	}
	if s.Bad > 0 {
		return "corrupt", fmt.Sprintf("%d rows, %d unparseable line(s)", rows, s.Bad)
	}
	return "ok", fmt.Sprintf("%d rows", rows)
}

func containsAny(raw []byte, markers [][]byte) bool {
	for _, m := range markers {
		if bytes.Contains(raw, m) {
			return true
		}
	}
	return false
}

func streamJSONL(path string, wanted [][]byte, fn func(obj any, parsed, complete bool) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) == 0 && err == io.EOF {
			break
		}
		complete := bytes.HasSuffix(raw, []byte("\n"))
		if wanted != nil && complete && !containsAny(raw, wanted) {
			if !fn(nil, true, complete) {
				break
			}
			if err == io.EOF {
				break
			}
			continue
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			if !fn(nil, true, complete) {
				break
			}
			if err == io.EOF {
				break
			}
			continue
		}
		var val any
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if jerr := dec.Decode(&val); jerr != nil {
			if !fn(nil, false, complete) {
				break
			}
		} else {
			if !fn(val, true, complete) {
				break
			}
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return err
		}
	}
	return nil
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func asString(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func asFloat(v any) (float64, bool) {
	if v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}

func asInt64(v any) (int64, bool) {
	if v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		if f, err := n.Float64(); err == nil {
			return int64(f), true
		}
		return 0, false
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	default:
		return 0, false
	}
}

func strPtr(v any) *string {
	if s, ok := asString(v); ok {
		return &s
	}
	return nil
}

func int64Ptr(v any) *int64 {
	if n, ok := asInt64(v); ok {
		return &n
	}
	return nil
}

type claudeTurnState struct {
	turnNo     int
	msgID      string
	model      string
	stopReason any
	tsStart    string
	tsEnd      *string
	startMs    int64
	hasStartMs bool
	endMs      int64
	hasEndMs   bool
	tokIn      int64
	tokOut     int64
	tokCacheR  int64
	tokCacheW  int64
	hasTokens  bool
	costUSD    float64
	hasCost    bool
}

type claudeToolState struct {
	callID     string
	rawName    string
	toolName   string
	target     string
	targetAny  any
	command    string
	cmdPreview any
	tsStart    string
	tsStartMs  int64
	hasStartMs bool
	emitted    bool
}

func mapClaudeToolName(name string) string {
	switch name {
	case "Edit", "MultiEdit", "NotebookEdit":
		return "edit"
	case "Write":
		return "write"
	case "Bash":
		return "bash"
	case "Read":
		return "read"
	default:
		if name == "" {
			return "unknown"
		}
		return strings.ToLower(name)
	}
}

func parseRunLog(path string, trace *TraceContext, turnsOnly bool) Parsed {
	rows := newRows("log", path)
	if path == "" {
		return Parsed{Rows: rows, State: "missing", Detail: "no log path recorded"}
	}

	argsByCall := make(map[string]map[string]any)
	turnNo := 0
	finalText := ""
	var anchorMs *float64
	stream := &Stream{}
	markers := logMarkers
	if turnsOnly {
		markers = turnMarkers
	}

	var summary LogSummary
	seam := "pi-log"
	claudeSeam := "claude-log"
	agySeam := "agy-log"
	recognized := false

	modelSeen := make(map[string]bool)
	addModel := func(m string) {
		if m == "" || m == "<synthetic>" || modelSeen[m] {
			return
		}
		modelSeen[m] = true
		summary.Models = append(summary.Models, m)
	}

	// Claude stream state.
	var claudeDefaultModel string
	var claudeTurns []*claudeTurnState
	claudeTurnIdx := make(map[string]int)
	var claudeTools []*claudeToolState
	claudeToolByID := make(map[string]*claudeToolState)
	var hasClaudeResult bool
	var claudeResultIn, claudeResultOut, claudeResultCacheR, claudeResultCacheW int64
	var hasClaudeResultTokens bool
	var claudeResultCost float64
	var hasClaudeResultCost bool

	// AGY stream-json state (`{"event":"init"|"step_update"|"result",...}`).
	var agyModel string
	var agyTurns int
	var hasAgyResult bool
	var agyIn, agyOut, agyCacheR, agyReasoning int64
	var hasAgyTokens bool
	var agyCost float64
	var hasAgyCost bool
	readAgyUsage := func(u map[string]any) {
		if len(u) == 0 {
			return
		}
		var in, out, cacheR, reason int64
		var anyTok bool
		if n, ok := asInt64(u["input_tokens"]); ok {
			in, anyTok = n, true
		}
		if n, ok := asInt64(u["output_tokens"]); ok {
			out, anyTok = n, true
		}
		if n, ok := asInt64(u["cache_read_tokens"]); ok {
			cacheR, anyTok = n, true
		}
		if n, ok := asInt64(u["thinking_tokens"]); ok {
			reason, anyTok = n, true
		}
		if anyTok {
			agyIn, agyOut, agyCacheR, agyReasoning = in, out, cacheR, reason
			hasAgyTokens = true
		}
	}

	err := streamJSONL(path, markers, func(obj any, parsed, complete bool) bool {
		if !stream.feed(parsed, complete) {
			return false
		}
		if !parsed {
			return true
		}
		event, ok := obj.(map[string]any)
		if !ok || event == nil {
			return true
		}
		kind, _ := asString(event["type"])
		if kind == "" {
			if agyEvent, _ := asString(event["event"]); agyEvent != "" {
				switch agyEvent {
				case "init":
					recognized = true
					if convID, ok := asString(event["conversation_id"]); ok && convID != "" && trace.SessionID == nil {
						tc := trace.clone()
						tc.SessionID = &convID
						trace = tc
					}
					if initObj := asMap(event["init"]); len(initObj) > 0 {
						if m, ok := asString(initObj["model"]); ok && m != "" {
							agyModel = m
							addModel(m)
						}
					}
					spanID := "session-header"
					sum := "session agy"
					if trace != nil && trace.SessionID != nil {
						sum = "session " + *trace.SessionID
					}
					rows.add("run.lifecycle", trace, nowISO(), nil, nil, &agySeam, &spanID, &sum, map[string]any{
						"state": "started",
					})
				case "step_update":
					recognized = true
					if stepObj := asMap(event["step_update"]); len(stepObj) > 0 {
						if txt, ok := asString(stepObj["text"]); ok && txt != "" {
							finalText = txt
						}
						readAgyUsage(asMap(stepObj["usage"]))
					}
				case "result":
					recognized = true
					hasAgyResult = true
					resObj := asMap(event["result"])
					if len(resObj) == 0 {
						resObj = event
					}
					if convID, ok := asString(resObj["conversation_id"]); ok && convID != "" && trace.SessionID == nil {
						tc := trace.clone()
						tc.SessionID = &convID
						trace = tc
					}
					if resp, ok := asString(resObj["response"]); ok && resp != "" {
						finalText = resp
					}
					if n, ok := asInt64(resObj["num_turns"]); ok && n > 0 {
						agyTurns = int(n)
					}
					if c, ok := asFloat(resObj["total_cost_usd"]); ok {
						agyCost, hasAgyCost = c, true
					} else if c, ok := asFloat(resObj["cost_usd"]); ok {
						agyCost, hasAgyCost = c, true
					}
					readAgyUsage(asMap(resObj["usage"]))
				}
				return true
			}
		}
		switch kind {
		case "session":
			recognized = true
			tc := trace.clone()
			if tc.SessionID == nil {
				tc.SessionID = strPtr(event["id"])
			}
			tc.Worktree = strPtr(event["cwd"])
			trace = tc
			if tsStr, ok := asString(event["timestamp"]); ok {
				if ms, ok := msFromISO(tsStr); ok {
					f := float64(ms)
					anchorMs = &f
				}
			}
			tsStart := nowISO()
			if tsStr, ok := asString(event["timestamp"]); ok {
				if iso := isoFromText(tsStr); iso != nil {
					tsStart = *iso
				}
			}
			spanID := "session-header"
			idVal := "None"
			if s, ok := asString(event["id"]); ok {
				idVal = s
			}
			sum := "session " + idVal
			rows.add("run.lifecycle", trace, tsStart, nil, nil, &seam, &spanID, &sum, map[string]any{
				"state":   "started",
				"cwd":     event["cwd"],
				"version": event["version"],
			})
		case "request_start":
			recognized = true
			if f, ok := asFloat(event["timestamp"]); ok {
				anchorMs = &f
			}
		case "tool_execution_start":
			recognized = true
			callID, _ := asString(event["toolCallId"])
			argsByCall[callID] = asMap(event["args"])
		case "tool_execution_end":
			recognized = true
			callID, _ := asString(event["toolCallId"])
			args := argsByCall[callID]
			delete(argsByCall, callID)
			if args == nil {
				args = map[string]any{}
			}
			tool, _ := asString(event["toolName"])
			if tool == "" {
				tool = "unknown"
			}
			result := event["result"]
			if result == nil {
				result = map[string]any{}
			}
			structured := asMap(asMap(result)["structuredContent"])
			target, _ := asString(args["path"])
			command, _ := asString(args["command"])
			var targetAny, cmdPreviewAny any
			if target != "" {
				targetAny = target
			} else if args["path"] != nil {
				targetAny = args["path"]
			}
			if command != "" {
				cmdPreviewAny = scrub(command, ExcerptMax)
			}
			tsStart := ""
			tsSource := "unknown"
			if anchorMs != nil {
				if iso := isoFromMs(anchorMs); iso != nil {
					tsStart = *iso
				}
				tsSource = "derived_from_preceding_clock"
			}
			suffix := target
			if suffix == "" {
				suffix = command
			}
			sum := truncateRunes(strings.TrimSpace(tool+" "+suffix), ExcerptMax)
			isError := false
			if b, ok := event["isError"].(bool); ok {
				isError = b
			}
			resultBytes := len(marshalJSONNoEscape(result))
			dur := int64Ptr(event["durationMs"])
			var spanPtr *string
			if callID != "" {
				spanPtr = &callID
			}
			rows.add("tool.call", trace, tsStart, nil, dur, &seam, spanPtr, &sum, map[string]any{
				"tool_call_id":    event["toolCallId"],
				"tool_name":       tool,
				"target_path":     targetAny,
				"command_preview": cmdPreviewAny,
				"repo_rel_cwd":    nil,
				"is_error":        isError,
				"exit_code":       structured["exit_code"],
				"ts_source":       tsSource,
				"result_bytes":    resultBytes,
				"duration_ms":     event["durationMs"],
			})
			summary.ToolCalls++
		case "turn_end":
			recognized = true
			message := asMap(event["message"])
			role, _ := asString(message["role"])
			if role != "assistant" {
				return true
			}
			turnNo++
			if f, ok := asFloat(message["timestamp"]); ok {
				anchorMs = &f
			}
			usage := asMap(message["usage"])
			cost := asMap(usage["cost"])
			provider, _ := asString(message["provider"])
			model, _ := asString(message["model"])
			thinking, _ := asString(message["thinkingLevel"])

			var routeParts []string
			for _, p := range []string{provider, model, thinking} {
				if p != "" {
					routeParts = append(routeParts, p)
				}
			}
			routeID := strings.Join(routeParts, ":")
			turnTrace := trace.clone()
			turnTrace.RouteID = &routeID

			var startedMs, endedMs *float64
			if f, ok := asFloat(message["requestStartedAt"]); ok {
				startedMs = &f
			}
			if f, ok := asFloat(message["timestamp"]); ok {
				endedMs = &f
			}
			tsStart := nowISO()
			if iso := isoFromMs(startedMs); iso != nil {
				tsStart = *iso
			}
			tsEnd := isoFromMs(endedMs)

			respModel, _ := asString(message["responseModel"])
			dispModel := respModel
			if dispModel == "" {
				dispModel = model
			}
			addModel(dispModel)
			provDisp := "None"
			if provider != "" {
				provDisp = provider
			}
			if dispModel == "" {
				dispModel = "None"
			}
			thinkDisp := "None"
			if thinking != "" {
				thinkDisp = thinking
			}
			sum := fmt.Sprintf("%s/%s %s", provDisp, dispModel, thinkDisp)
			spanID := fmt.Sprintf("turn-%03d", turnNo)
			dur := int64Ptr(message["durationMs"])

			tokIn, hasIn := asInt64(usage["input"])
			tokOut, hasOut := asInt64(usage["output"])
			tokCacheR, hasCacheR := asInt64(usage["cacheRead"])
			tokCacheW, hasCacheW := asInt64(usage["cacheWrite"])
			tokReason, hasReason := asInt64(usage["reasoning"])
			_, hasTotalTok := asInt64(usage["totalTokens"])
			if hasIn || hasOut || hasCacheR || hasCacheW || hasReason || hasTotalTok {
				summary.HasTokens = true
			}
			costTotal, hasCost := asFloat(cost["total"])
			if hasCost {
				summary.HasCost = true
			}
			credFP := asMap(message["credential"])["fingerprint"]

			var costField any
			if hasCost {
				costField = costTotal
			}
			rows.add("llm.turn", turnTrace, tsStart, tsEnd, dur, &seam, &spanID, &sum, map[string]any{
				"provider":       message["provider"],
				"model":          message["model"],
				"response_model": message["responseModel"],
				"upstream_route": message["model"],
				"thinking_level": message["thinkingLevel"],
				"tokens": map[string]any{
					"in":          tokIn,
					"out":         tokOut,
					"cache_read":  tokCacheR,
					"cache_write": tokCacheW,
					"reasoning":   tokReason,
				},
				"cost_usd":      costField,
				"credential_fp": credFP,
				"stop_reason":   message["stopReason"],
			})

			summary.Turns++
			summary.TokensIn += tokIn
			summary.TokensOut += tokOut
			summary.CacheRead += tokCacheR
			summary.CacheWrite += tokCacheW
			summary.Reasoning += tokReason
			summary.CostUSD += costTotal

			if content, ok := message["content"].([]any); ok {
				var texts []string
				hasNonEmpty := false
				for _, item := range content {
					part, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if pt, _ := asString(part["type"]); pt == "text" {
						t, _ := asString(part["text"])
						texts = append(texts, t)
						if t != "" {
							hasNonEmpty = true
						}
					}
				}
				if hasNonEmpty {
					finalText = strings.Join(texts, "\n")
				}
			}

		// Claude stream-json events.
		case "system":
			sub, _ := asString(event["subtype"])
			if sub == "" {
				return true
			}
			recognized = true
			if sub == "init" {
				tc := trace.clone()
				if tc.SessionID == nil {
					tc.SessionID = strPtr(event["session_id"])
				}
				if cwd, ok := asString(event["cwd"]); ok && cwd != "" {
					tc.Worktree = &cwd
				}
				trace = tc
				if m, ok := asString(event["model"]); ok && m != "" {
					claudeDefaultModel = m
				}
				if tsStr, ok := asString(event["timestamp"]); ok {
					if ms, ok := msFromISO(tsStr); ok {
						f := float64(ms)
						anchorMs = &f
					}
				}
				if !turnsOnly {
					tsStart := nowISO()
					if tsStr, ok := asString(event["timestamp"]); ok {
						if iso := isoFromText(tsStr); iso != nil {
							tsStart = *iso
						}
					}
					spanID := "session-header"
					idVal := "None"
					if s, ok := asString(event["session_id"]); ok && s != "" {
						idVal = s
					}
					sum := "session " + idVal
					rows.add("run.lifecycle", trace, tsStart, nil, nil, &claudeSeam, &spanID, &sum, map[string]any{
						"state": "started",
						"cwd":   event["cwd"],
						"model": event["model"],
					})
				}
			}
		case "assistant":
			msg := asMap(event["message"])
			if len(msg) == 0 {
				return true
			}
			recognized = true
			if tc := trace; tc != nil && tc.SessionID == nil {
				if sid, ok := asString(event["session_id"]); ok && sid != "" {
					cp := trace.clone()
					cp.SessionID = &sid
					trace = cp
				}
			}
			tsStr, _ := asString(event["timestamp"])
			var eventMs int64
			var hasEventMs bool
			if tsStr != "" {
				if ms, ok := msFromISO(tsStr); ok {
					f := float64(ms)
					anchorMs = &f
					eventMs = ms
					hasEventMs = true
				}
			}
			tsStart := ""
			if tsStr != "" {
				if iso := isoFromText(tsStr); iso != nil {
					tsStart = *iso
				}
			}
			if tsStart == "" && anchorMs != nil {
				if iso := isoFromMs(anchorMs); iso != nil {
					tsStart = *iso
				}
			}
			if tsStart == "" {
				tsStart = nowISO()
			}

			msgID, _ := asString(msg["id"])
			model, _ := asString(msg["model"])
			if model == "" {
				model = claudeDefaultModel
			}
			addModel(model)

			stopReason := msg["stop_reason"]
			if stopReason == nil && event["error"] != nil {
				stopReason = event["error"]
			}

			usage := asMap(msg["usage"])
			tokIn, hasIn := asInt64(usage["input_tokens"])
			tokOut, hasOut := asInt64(usage["output_tokens"])
			tokCacheR, hasCacheR := asInt64(usage["cache_read_input_tokens"])
			tokCacheW, hasCacheW := asInt64(usage["cache_creation_input_tokens"])
			hasUsage := hasIn || hasOut || hasCacheR || hasCacheW
			var turnCost float64
			var hasTurnCost bool
			if c, ok := asFloat(usage["cost_usd"]); ok {
				turnCost, hasTurnCost = c, true
			} else if costMap := asMap(usage["cost"]); len(costMap) > 0 {
				if c, ok := asFloat(costMap["total"]); ok {
					turnCost, hasTurnCost = c, true
				}
			}

			var st *claudeTurnState
			if msgID != "" {
				if idx, exists := claudeTurnIdx[msgID]; exists {
					st = claudeTurns[idx]
				}
			}
			if st == nil {
				st = &claudeTurnState{
					turnNo:     len(claudeTurns) + 1,
					msgID:      msgID,
					model:      model,
					stopReason: stopReason,
					tsStart:    tsStart,
					startMs:    eventMs,
					hasStartMs: hasEventMs,
				}
				if msgID != "" {
					claudeTurnIdx[msgID] = len(claudeTurns)
				}
				claudeTurns = append(claudeTurns, st)
			} else {
				if model != "" {
					st.model = model
				}
				if stopReason != nil {
					st.stopReason = stopReason
				}
				tsEnd := tsStart
				st.tsEnd = &tsEnd
				if hasEventMs {
					st.endMs = eventMs
					st.hasEndMs = true
				}
			}
			if hasUsage {
				st.tokIn = tokIn
				st.tokOut = tokOut
				st.tokCacheR = tokCacheR
				st.tokCacheW = tokCacheW
				st.hasTokens = true
			}
			if hasTurnCost {
				st.costUSD = turnCost
				st.hasCost = true
			}

			if content, ok := msg["content"].([]any); ok {
				var texts []string
				hasNonEmpty := false
				for _, item := range content {
					part, ok := item.(map[string]any)
					if !ok {
						continue
					}
					pt, _ := asString(part["type"])
					switch pt {
					case "text":
						t, _ := asString(part["text"])
						texts = append(texts, t)
						if t != "" {
							hasNonEmpty = true
						}
					case "tool_use":
						if turnsOnly {
							continue
						}
						callID, _ := asString(part["id"])
						rawName, _ := asString(part["name"])
						toolName := mapClaudeToolName(rawName)
						input := asMap(part["input"])
						target, _ := asString(input["file_path"])
						if target == "" {
							target, _ = asString(input["path"])
						}
						var targetAny any
						if target != "" {
							targetAny = target
						} else if input["file_path"] != nil {
							targetAny = input["file_path"]
						} else if input["path"] != nil {
							targetAny = input["path"]
						}
						command, _ := asString(input["command"])
						var cmdPreviewAny any
						if command != "" {
							cmdPreviewAny = scrub(command, ExcerptMax)
						}
						ts := &claudeToolState{
							callID:     callID,
							rawName:    rawName,
							toolName:   toolName,
							target:     target,
							targetAny:  targetAny,
							command:    command,
							cmdPreview: cmdPreviewAny,
							tsStart:    tsStart,
							tsStartMs:  eventMs,
							hasStartMs: hasEventMs,
						}
						claudeTools = append(claudeTools, ts)
						if callID != "" {
							claudeToolByID[callID] = ts
						}
					}
				}
				if hasNonEmpty {
					finalText = strings.Join(texts, "\n")
				}
			}
		case "user":
			msg := asMap(event["message"])
			if len(msg) == 0 {
				return true
			}
			recognized = true
			if turnsOnly {
				return true
			}
			var endMs int64
			var hasEndMs bool
			if tsStr, ok := asString(event["timestamp"]); ok && tsStr != "" {
				if ms, ok := msFromISO(tsStr); ok {
					f := float64(ms)
					anchorMs = &f
					endMs = ms
					hasEndMs = true
				}
			}
			if content, ok := msg["content"].([]any); ok {
				for _, item := range content {
					part, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if pt, _ := asString(part["type"]); pt != "tool_result" {
						continue
					}
					callID, _ := asString(part["tool_use_id"])
					ts, ok := claudeToolByID[callID]
					if !ok || ts.emitted {
						continue
					}
					isError, _ := part["is_error"].(bool)
					resultBytes := len(marshalJSONNoEscape(part["content"]))
					var dur *int64
					if ts.hasStartMs && hasEndMs && endMs >= ts.tsStartMs {
						d := endMs - ts.tsStartMs
						dur = &d
					}
					suffix := ts.target
					if suffix == "" {
						suffix = ts.command
					}
					sum := truncateRunes(strings.TrimSpace(ts.toolName+" "+suffix), ExcerptMax)
					var spanPtr *string
					if ts.callID != "" {
						spanPtr = &ts.callID
					}
					rows.add("tool.call", trace, ts.tsStart, nil, dur, &claudeSeam, spanPtr, &sum, map[string]any{
						"tool_call_id":    ts.callID,
						"tool_name":       ts.toolName,
						"raw_tool_name":   ts.rawName,
						"target_path":     ts.targetAny,
						"command_preview": ts.cmdPreview,
						"repo_rel_cwd":    nil,
						"is_error":        isError,
						"exit_code":       nil,
						"ts_source":       "event_timestamp",
						"result_bytes":    resultBytes,
						"duration_ms":     dur,
					})
					ts.emitted = true
					summary.ToolCalls++
				}
			}
		case "rate_limit_event":
			recognized = true
		case "result":
			recognized = true
			hasClaudeResult = true
			if resText, ok := asString(event["result"]); ok && resText != "" {
				finalText = resText
			}
			if c, ok := asFloat(event["total_cost_usd"]); ok {
				claudeResultCost = c
				hasClaudeResultCost = true
			}
			resUsage := asMap(event["usage"])
			if len(resUsage) > 0 {
				var hasAny bool
				if n, ok := asInt64(resUsage["input_tokens"]); ok {
					claudeResultIn = n
					hasAny = true
				}
				if n, ok := asInt64(resUsage["output_tokens"]); ok {
					claudeResultOut = n
					hasAny = true
				}
				if n, ok := asInt64(resUsage["cache_read_input_tokens"]); ok {
					claudeResultCacheR = n
					hasAny = true
				}
				if n, ok := asInt64(resUsage["cache_creation_input_tokens"]); ok {
					claudeResultCacheW = n
					hasAny = true
				}
				if hasAny {
					hasClaudeResultTokens = true
				}
			}
		}
		return true
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Parsed{Rows: rows, State: "missing", Detail: fmt.Sprintf("no file at %s", path), Summary: summary}
		}
		return Parsed{Rows: rows, State: "unreadable", Detail: err.Error(), Summary: summary}
	}

	if !recognized {
		backendName := "unknown"
		if trace != nil && trace.Backend != nil && *trace.Backend != "" {
			backendName = *trace.Backend
		}
		return Parsed{
			Rows:    newRows("log", path),
			State:   Unreadable,
			Detail:  fmt.Sprintf("unrecognized log shape for backend %s", backendName),
			Summary: summary,
		}
	}

	// Flush deduplicated Claude turns and any tool calls that lacked a tool_result.
	for _, st := range claudeTurns {
		routeID := "claude"
		if st.model != "" {
			routeID = "claude:" + st.model
		}
		turnTrace := trace.clone()
		turnTrace.RouteID = &routeID
		dispModel := st.model
		if dispModel == "" {
			dispModel = "None"
		}
		sum := fmt.Sprintf("claude/%s", dispModel)
		spanID := fmt.Sprintf("turn-%03d", st.turnNo)
		var dur *int64
		if st.hasStartMs && st.hasEndMs && st.endMs >= st.startMs {
			d := st.endMs - st.startMs
			dur = &d
		}
		var costField any
		if st.hasCost {
			costField = st.costUSD
		}
		rows.add("llm.turn", turnTrace, st.tsStart, st.tsEnd, dur, &claudeSeam, &spanID, &sum, map[string]any{
			"provider":       "claude",
			"model":          st.model,
			"response_model": st.model,
			"upstream_route": st.model,
			"thinking_level": nil,
			"tokens": map[string]any{
				"in":          st.tokIn,
				"out":         st.tokOut,
				"cache_read":  st.tokCacheR,
				"cache_write": st.tokCacheW,
				"reasoning":   int64(0),
			},
			"cost_usd":    costField,
			"stop_reason": st.stopReason,
		})
		summary.Turns++
		if !hasClaudeResultTokens && st.hasTokens {
			summary.TokensIn += st.tokIn
			summary.TokensOut += st.tokOut
			summary.CacheRead += st.tokCacheR
			summary.CacheWrite += st.tokCacheW
			summary.HasTokens = true
		}
		if !hasClaudeResultCost && st.hasCost {
			summary.CostUSD += st.costUSD
			summary.HasCost = true
		}
	}
	for _, ts := range claudeTools {
		if ts.emitted {
			continue
		}
		suffix := ts.target
		if suffix == "" {
			suffix = ts.command
		}
		sum := truncateRunes(strings.TrimSpace(ts.toolName+" "+suffix), ExcerptMax)
		var spanPtr *string
		if ts.callID != "" {
			spanPtr = &ts.callID
		}
		rows.add("tool.call", trace, ts.tsStart, nil, nil, &claudeSeam, spanPtr, &sum, map[string]any{
			"tool_call_id":    ts.callID,
			"tool_name":       ts.toolName,
			"raw_tool_name":   ts.rawName,
			"target_path":     ts.targetAny,
			"command_preview": ts.cmdPreview,
			"repo_rel_cwd":    nil,
			"is_error":        false,
			"exit_code":       nil,
			"ts_source":       "event_timestamp",
			"result_bytes":    0,
			"duration_ms":     nil,
		})
		summary.ToolCalls++
	}
	if hasClaudeResult {
		if hasClaudeResultTokens {
			summary.TokensIn = claudeResultIn
			summary.TokensOut = claudeResultOut
			summary.CacheRead = claudeResultCacheR
			summary.CacheWrite = claudeResultCacheW
			summary.HasTokens = true
		}
		if hasClaudeResultCost {
			summary.CostUSD = claudeResultCost
			summary.HasCost = true
		}
	}
	if hasAgyResult || hasAgyTokens {
		routeID := "agy"
		if agyModel != "" {
			routeID = "agy:" + agyModel
		}
		turnTrace := trace.clone()
		turnTrace.RouteID = &routeID
		dispModel := agyModel
		if dispModel == "" {
			dispModel = "None"
		}
		sum := fmt.Sprintf("agy/%s", dispModel)
		spanID := "turn-001"
		var costField any
		if hasAgyCost {
			costField = agyCost
			summary.CostUSD = agyCost
			summary.HasCost = true
		}
		rows.add("llm.turn", turnTrace, nowISO(), nil, nil, &agySeam, &spanID, &sum, map[string]any{
			"provider":       "agy",
			"model":          agyModel,
			"response_model": agyModel,
			"upstream_route": agyModel,
			"thinking_level": nil,
			"tokens": map[string]any{
				"in":          agyIn,
				"out":         agyOut,
				"cache_read":  agyCacheR,
				"cache_write": int64(0),
				"reasoning":   agyReasoning,
			},
			"cost_usd": costField,
		})
		if agyTurns > 0 {
			summary.Turns = agyTurns
		} else if summary.Turns == 0 {
			summary.Turns = 1
		}
		if hasAgyTokens {
			summary.TokensIn = agyIn
			summary.TokensOut = agyOut
			summary.CacheRead = agyCacheR
			summary.Reasoning = agyReasoning
			summary.HasTokens = true
		}
	}

	summary.FinalText = scrub(finalText, 20000)
	state, detail := stream.state(rows.Ordinal)
	return Parsed{Rows: rows, State: state, Detail: detail, Summary: summary}
}

func parseProcExec(path string, trace *TraceContext) Parsed {
	rows := newRows("proc", path)
	if path == "" {
		return Parsed{Rows: rows, State: "missing", Detail: "no proc-exec.jsonl recorded"}
	}
	stream := &Stream{}
	err := streamJSONL(path, nil, func(obj any, parsed, complete bool) bool {
		if !stream.feed(parsed, complete) {
			return false
		}
		if !parsed {
			return true
		}
		event, ok := obj.(map[string]any)
		if !ok || event == nil {
			return true
		}
		procRow(rows, trace, event)
		return true
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Parsed{Rows: rows, State: "missing", Detail: fmt.Sprintf("no file at %s", path)}
		}
		return Parsed{Rows: rows, State: "unreadable", Detail: err.Error()}
	}
	if len(rows.Rows) == 0 {
		return Parsed{Rows: rows, State: "missing", Detail: fmt.Sprintf("%s: no proc.exec rows", path)}
	}
	state, detail := stream.state(rows.Ordinal)
	return Parsed{Rows: rows, State: state, Detail: detail}
}

func procRow(rows *Rows, trace *TraceContext, event map[string]any) {
	var argv []string
	if rawArgv, ok := event["argv"].([]any); ok {
		for _, a := range rawArgv {
			argv = append(argv, fmt.Sprint(a))
		}
	} else if cmd, ok := asString(event["cmd"]); ok && cmd != "" {
		argv = []string{cmd}
	}
	span, _ := asString(event["span_id"])
	if span == "" {
		span = fmt.Sprintf("sh-%05d", rows.Ordinal+1)
	}
	tsRaw, _ := asString(event["ts"])
	if tsRaw == "" {
		tsRaw, _ = asString(event["ts_start"])
	}
	tsStart := nowISO()
	if iso := isoFromText(tsRaw); iso != nil {
		tsStart = *iso
	}
	tsEndRaw, _ := asString(event["ts_end"])
	tsEnd := isoFromText(tsEndRaw)
	seam, _ := asString(event["seam"])
	if seam == "" {
		seam = "bash-shim"
	}
	summary := scrub(strings.Join(argv, " "), 120)
	scrubbedArgv := make([]string, len(argv))
	for i, a := range argv {
		scrubbedArgv[i] = scrub(a, 512)
	}
	exitCode := event["exit_code"]
	if exitCode == nil {
		exitCode = event["rc"]
	}
	tailExcerpt, _ := asString(event["tail_excerpt"])
	dur := int64Ptr(event["duration_ms"])

	rows.add("proc.exec", trace, tsStart, tsEnd, dur, &seam, &span, &summary, map[string]any{
		"argv":          scrubbedArgv,
		"cwd":           event["cwd"],
		"repo_rel_cwd":  event["repo_rel_cwd"],
		"exit_code":     exitCode,
		"signal":        event["signal"],
		"stdout_sha256": event["stdout_sha256"],
		"tail_excerpt":  scrub(tailExcerpt, ExcerptMax),
		"pid":           event["pid"],
	})
}

func parseGateRecord(path string, trace *TraceContext) Parsed {
	base := filepath.Base(path)
	kind := gate.PlanKind
	if strings.HasPrefix(base, "gate.verdict") {
		kind = gate.VerdictKind
	}
	rows := newRows("gate", path)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Parsed{Rows: rows, State: "missing", Detail: fmt.Sprintf("no file at %s", path)}
		}
		reason := fmt.Sprintf("unparseable: %s", err)
		rows.addUnreadable(trace, base, path, reason)
		return Parsed{Rows: rows, State: "corrupt", Detail: reason}
	}

	var spanID, idSuffix, createdAtStr string
	var payloadMap map[string]any

	decodeLegacyEnvelope := func() (string, json.RawMessage, error) {
		var env struct {
			Kind      string          `json:"kind"`
			ID        string          `json:"id"`
			CreatedAt string          `json:"created_at"`
			Payload   json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return "", nil, err
		}
		if env.Kind != kind {
			return "", nil, fmt.Errorf("not a %s record", kind)
		}
		createdAtStr = env.CreatedAt
		return env.ID, env.Payload, nil
	}

	if kind == gate.PlanKind {
		env, plan, decErr := gate.DecodePlan(raw)
		if decErr != nil {
			if strings.Contains(decErr.Error(), `record from another system: ""`) {
				id, rawPayload, legErr := decodeLegacyEnvelope()
				if legErr != nil {
					reason := fmt.Sprintf("unparseable: %v", legErr)
					rows.addUnreadable(trace, base, path, reason)
					return Parsed{Rows: rows, State: "corrupt", Detail: reason}
				}
				if err := json.Unmarshal(rawPayload, &plan); err != nil {
					reason := fmt.Sprintf("%s payload is not an object", kind)
					rows.addUnreadable(trace, base, path, reason)
					return Parsed{Rows: rows, State: "corrupt", Detail: reason}
				}
				spanID = id
			} else {
				reason := fmt.Sprintf("unparseable: %v", decErr)
				rows.addUnreadable(trace, base, path, reason)
				return Parsed{Rows: rows, State: "corrupt", Detail: reason}
			}
		} else {
			spanID = env.ID
			if !env.CreatedAt.IsZero() {
				createdAtStr = env.CreatedAt.UTC().Format(time.RFC3339Nano)
			}
		}
		idSuffix = plan.PlanID
		payloadMap = gatePlanPayload(plan)
	} else {
		env, verdict, decErr := gate.DecodeVerdict(raw)
		if decErr != nil {
			if strings.Contains(decErr.Error(), `record from another system: ""`) {
				id, rawPayload, legErr := decodeLegacyEnvelope()
				if legErr != nil {
					reason := fmt.Sprintf("unparseable: %v", legErr)
					rows.addUnreadable(trace, base, path, reason)
					return Parsed{Rows: rows, State: "corrupt", Detail: reason}
				}
				if err := json.Unmarshal(rawPayload, &verdict); err != nil {
					reason := fmt.Sprintf("%s payload is not an object", kind)
					rows.addUnreadable(trace, base, path, reason)
					return Parsed{Rows: rows, State: "corrupt", Detail: reason}
				}
				spanID = id
			} else {
				reason := fmt.Sprintf("unparseable: %v", decErr)
				rows.addUnreadable(trace, base, path, reason)
				return Parsed{Rows: rows, State: "corrupt", Detail: reason}
			}
		} else {
			spanID = env.ID
			if !env.CreatedAt.IsZero() {
				createdAtStr = env.CreatedAt.UTC().Format(time.RFC3339Nano)
			}
		}
		idSuffix = verdict.PlanID
		if idSuffix == "" {
			idSuffix = verdict.VerdictID
		}
		payloadMap = gateVerdictPayload(verdict)
	}

	tsStart := nowISO()
	if iso := isoFromText(createdAtStr); iso != nil {
		tsStart = *iso
	}
	seam := "tillr-gate"
	if spanID == "" {
		spanID = kind
	}
	sum := strings.TrimSpace(kind + " " + idSuffix)
	rows.add(kind, trace, tsStart, nil, nil, &seam, &spanID, &sum, payloadMap)
	return Parsed{Rows: rows, State: "ok", Detail: fmt.Sprintf("%s read", kind)}
}

func gatePlanPayload(plan gate.PlanPayload) map[string]any {
	checkIDs := make([]string, 0, len(plan.Checks))
	for _, c := range plan.Checks {
		if c.CheckID != "" {
			checkIDs = append(checkIDs, c.CheckID)
		}
	}
	return map[string]any{
		"plan_id":         plan.PlanID,
		"base_sha":        plan.BaseSHA,
		"tree_sha":        plan.TreeSHA,
		"registry_digest": plan.RegistryDigest,
		"check_ids":       checkIDs,
		"checks_count":    len(plan.Checks),
	}
}

func gateVerdictPayload(verdict gate.VerdictPayload) map[string]any {
	checkIDs := make([]string, 0, len(verdict.Checks))
	failed := []string{}
	timings := map[string]any{}
	for _, c := range verdict.Checks {
		if c.CheckID != "" {
			checkIDs = append(checkIDs, c.CheckID)
			timings[c.CheckID] = c.DurationMS
		}
		if c.Result != gate.ResultPass {
			failed = append(failed, c.CheckID)
		}
	}
	return map[string]any{
		"plan_id":          verdict.PlanID,
		"base_sha":         verdict.BaseSHA,
		"tree_sha":         verdict.TreeSHA,
		"registry_digest":  verdict.RegistryDigest,
		"check_ids":        checkIDs,
		"verdict":          verdict.Result,
		"verdict_id":       verdict.VerdictID,
		"failed_check_ids": failed,
		"check_timings_ms": timings,
	}
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

func runArtifact(dirs []string, name string) string {
	for _, dir := range dirs {
		cand := filepath.Join(dir, name)
		if fileExists(cand) {
			return cand
		}
	}
	if len(dirs) > 0 {
		return filepath.Join(dirs[0], name)
	}
	return ""
}

func existingArtifact(dirs []string, name string) *string {
	if len(dirs) == 0 {
		return nil
	}
	p := runArtifact(dirs, name)
	if p != "" && fileExists(p) {
		return &p
	}
	return nil
}

func readJSONMap(path string) map[string]any {
	if path == "" {
		return map[string]any{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

type RunRecordUsage struct {
	Present    bool
	Backend    *string
	LaneID     *string
	Route      *string
	Tokens     *int64
	TokensIn   *int64
	TokensOut  *int64
	CacheRead  *int64
	CacheWrite *int64
	CostUSD    *float64
	Models     []string
}

func parseRunRecord(path string) RunRecordUsage {
	if path == "" || !fileExists(path) {
		return RunRecordUsage{}
	}
	raw := readJSONMap(path)
	if len(raw) == 0 {
		return RunRecordUsage{}
	}
	rec := raw
	if payload, ok := raw["payload"].(map[string]any); ok && payload != nil {
		rec = payload
	}
	out := RunRecordUsage{
		Present: true,
		Backend: strPtr(rec["backend"]),
		LaneID:  strPtr(rec["lane_id"]),
		Route:   strPtr(rec["route"]),
	}
	usage, ok := rec["usage"].(map[string]any)
	if !ok || usage == nil {
		return out
	}
	out.Tokens = int64Ptr(usage["tokens"])
	if c, ok := asFloat(usage["cost_usd"]); ok {
		out.CostUSD = &c
	}
	details, _ := usage["details"].(map[string]any)
	if details != nil {
		modelsRaw, _ := details["models"].([]any)
		var tokIn, tokOut, cacheR, cacheW int64
		var hasIn, hasOut, hasCR, hasCW bool
		seen := make(map[string]bool)
		var nonzeroModels []string
		var allModels []string
		for _, item := range modelsRaw {
			mm, ok := item.(map[string]any)
			if !ok || mm == nil {
				continue
			}
			mName, _ := asString(mm["model"])
			mTok, hasMTok := asInt64(mm["tokens"])
			if n, ok := asInt64(mm["input"]); ok {
				tokIn += n
				hasIn = true
			}
			if n, ok := asInt64(mm["output"]); ok {
				tokOut += n
				hasOut = true
			}
			if n, ok := asInt64(mm["cache_read"]); ok {
				cacheR += n
				hasCR = true
			}
			if n, ok := asInt64(mm["cache_write"]); ok {
				cacheW += n
				hasCW = true
			}
			if mName != "" && !seen[mName] {
				seen[mName] = true
				allModels = append(allModels, mName)
				if !hasMTok || mTok > 0 {
					nonzeroModels = append(nonzeroModels, mName)
				}
			}
		}
		if hasIn {
			out.TokensIn = &tokIn
		}
		if hasOut {
			out.TokensOut = &tokOut
		}
		if hasCR {
			out.CacheRead = &cacheR
		}
		if hasCW {
			out.CacheWrite = &cacheW
		}
		if len(nonzeroModels) > 0 {
			out.Models = nonzeroModels
		} else {
			out.Models = allModels
		}
	}
	return out
}

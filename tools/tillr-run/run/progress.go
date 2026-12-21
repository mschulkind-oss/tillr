package run

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Worker claims are observations of the worker, never criterion verdicts.
type workerRecords struct {
	s                  *store.Store
	req                Request
	dir, log           string
	line               int
	logOffset          int64
	timeoutOffset      int64
	stuckOffset        int64
	offerCheckOffset   int64
	modelTimeouts      int
	reprompts          int
	endingCallFailures int
	offerCheckSeq      int
	itemTitle          string
	endingToolCalls    map[string]string
	recorded           bool
	children           map[string]string
	merged             map[string]childSession
	childOrder         []string
	sessions           map[string]*sessionObservation
	lastError          string
}

type sessionObservation struct {
	offset      int64
	exists      bool
	started     *int64
	lastMessage *int64
	turns       int
	models      []string
	lastModel   string

	messages       []childMessage
	messageIndex   map[string]int
	turnIDs        map[string]struct{}
	toolIDs        map[string]struct{}
	anonymousTools int
}

// firstSight reports whether id is new to this transcript, and remembers it.
func (o *sessionObservation) firstSight(id string) bool {
	if o.turnIDs == nil {
		o.turnIDs = map[string]struct{}{}
	}
	if _, ok := o.turnIDs[id]; ok {
		return false
	}
	o.turnIDs[id] = struct{}{}
	return true
}

func (w *workerRecords) sessionFacts(path string) (*sessionObservation, error) {
	facts := w.sessions[path]
	if facts == nil {
		facts = &sessionObservation{}
		w.sessions[path] = facts
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return facts, nil
	}
	if err != nil {
		return nil, err
	}
	facts.exists = true
	defer f.Close()
	if _, err = f.Seek(facts.offset, io.SeekStart); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		var entry struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				ID        string          `json:"id"`
				Role      string          `json:"role"`
				Timestamp int64           `json:"timestamp"`
				Provider  string          `json:"provider"`
				Model     string          `json:"model"`
				Usage     json.RawMessage `json:"usage"`
				Content   json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if err = json.Unmarshal(raw, &entry); err != nil {
			return nil, fmt.Errorf("reading child transcript %s: %w", path, err)
		}
		facts.offset += int64(len(raw))
		// Pi writes "session" then "message" entries; Claude writes "user" and "assistant"
		// entries with no session header, so its first timestamp is the start.
		isMessage := entry.Type == "message" || entry.Type == "assistant" || entry.Type == "user"
		at, atErr := time.Parse(time.RFC3339Nano, entry.Timestamp)
		if entry.Type == "session" && atErr == nil {
			n := at.UnixMilli()
			facts.started = &n
		}
		if isMessage && atErr == nil {
			n := at.UnixMilli()
			if facts.started == nil && entry.Type != "message" {
				facts.started = &n
			}
			facts.lastMessage = &n
		}
		assistant := (entry.Type == "message" || entry.Type == "assistant") && entry.Message.Role == "assistant"
		if !assistant {
			continue
		}
		if entry.Type == "assistant" {
			// One Claude turn is several lines sharing a message id.
			if entry.Message.ID == "" || facts.firstSight(entry.Message.ID) {
				facts.turns++
			}
		} else if facts.started == nil || entry.Message.Timestamp >= *facts.started {
			facts.turns++
		}
		if m := entry.Message.Model; m != "" {
			full := m
			if entry.Message.Provider != "" {
				full = entry.Message.Provider + "/" + m
			}
			// Distinct models in order of appearance.
			seen := false
			for _, have := range facts.models {
				seen = seen || have == full
			}
			if !seen {
				facts.models = append(facts.models, full)
			}
			facts.lastModel = full
		}
		var fields childUsageFields
		hasUsage := false
		var msg childMessage
		if len(entry.Message.Usage) > 0 && json.Unmarshal(entry.Message.Usage, &fields) == nil {
			msg, hasUsage = fields.measured(entry.Message.Model)
		}
		facts.observeMessage(entry.Message.ID, msg, hasUsage, entry.Message.Content)
	}
	return facts, nil
}

type childSession struct {
	RunID         string   `json:"run_id"`
	ItemID        string   `json:"item_id,omitempty"`
	LaneID        string   `json:"lane_id,omitempty"`
	SessionID     string   `json:"session_id"`
	Role          string   `json:"role,omitempty"`
	StartedAt     *int64   `json:"started_at_ms,omitempty"`
	EndedAt       *int64   `json:"ended_at_ms,omitempty"`
	Turns         *int     `json:"turn_count,omitempty"`
	EndClock      string   `json:"end_clock,omitempty"`
	Model         string   `json:"model,omitempty"`
	Models        []string `json:"models,omitempty"`
	Input         *int64   `json:"input,omitempty"`
	Output        *int64   `json:"output,omitempty"`
	CacheRead     *int64   `json:"cache_read,omitempty"`
	CacheWrite    *int64   `json:"cache_write,omitempty"`
	Tokens        *int64   `json:"tokens,omitempty"`
	ToolCalls     *int     `json:"tool_call_count,omitempty"`
	CostUSD       *float64 `json:"cost_usd,omitempty"`
	Transcript    string   `json:"transcript"`
	closeObserved bool
}

// mergeChild joins two observations of one child transcript: the earliest start, the
// largest turn count, a child-specific close observation over a wrapper end clock and an
// observed end over a derived one (taking the later of two ends of the same rank), and the
// role first recorded. Every rule is commutative and idempotent, so the merge of a fixed
// set of records is the same whatever order they are read in, and merging one of them
// again changes nothing. Partial tool results never erase a clock a live status record
// supplied.
func mergeChild(old, c childSession) childSession {
	if old.Role != "" {
		c.Role = old.Role
	}
	if c.StartedAt == nil || (old.StartedAt != nil && *old.StartedAt < *c.StartedAt) {
		c.StartedAt = old.StartedAt
	}
	if c.Turns == nil || (old.Turns != nil && *old.Turns > *c.Turns) {
		c.Turns = old.Turns
	}
	if c.Model == "" {
		c.Model, c.Models = old.Model, old.Models
	}
	// Usage is a terminal fact read from the whole transcript, so the observation that saw
	// more tokens is the later one; the tool-call count only grows too.
	if c.Tokens == nil || (old.Tokens != nil && *old.Tokens > *c.Tokens) {
		c.Input, c.Output, c.CacheRead, c.CacheWrite, c.Tokens = old.Input, old.Output, old.CacheRead, old.CacheWrite, old.Tokens
		c.CostUSD = old.CostUSD
	}
	if c.CostUSD == nil {
		c.CostUSD = old.CostUSD
	}
	if c.ToolCalls == nil || (old.ToolCalls != nil && *old.ToolCalls > *c.ToolCalls) {
		c.ToolCalls = old.ToolCalls
	}
	rank := func(s childSession) int {
		switch s.EndClock {
		case "observed":
			if s.closeObserved {
				return 3
			}
			return 2
		case "derived":
			return 1
		}
		return 0
	}
	switch {
	case old.EndedAt == nil:
	case c.EndedAt == nil,
		rank(old) > rank(c),
		rank(old) == rank(c) && *old.EndedAt > *c.EndedAt:
		c.EndedAt, c.EndClock, c.closeObserved = old.EndedAt, old.EndClock, old.closeObserved
	}
	return c
}

func newWorkerRecords(ctx context.Context, s *store.Store, req Request, dir, log string) (*workerRecords, error) {
	w := &workerRecords{
		s:               s,
		req:             req,
		dir:             dir,
		log:             log,
		endingToolCalls: map[string]string{},
		children:        map[string]string{},
		merged:          map[string]childSession{},
		sessions:        map[string]*sessionObservation{},
	}
	err := waitBusy(ctx, func() error {
		return s.ReadTx(ctx, func(r *store.Reader) error {
			if req.ItemID != "" {
				var title string
				if err := r.QueryRow(`SELECT COALESCE(title, '') FROM items WHERE item_id = ?`, req.ItemID).Scan(&title); err == nil && title != "" {
					w.itemTitle = title
				}
			}
			rows, err := r.Query(`SELECT kind,payload FROM events WHERE object_type='run' AND object_id=? AND kind IN ('run.progress','run.child-session','run.children-recorded','run.model-timeout','run.reprompt','run.ending-call-failed','run.offer-check') ORDER BY seq`, req.RunID)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var kind, body string
				if err := rows.Scan(&kind, &body); err != nil {
					return err
				}
				switch kind {
				case "run.progress":
					var p struct {
						Line int `json:"source_line"`
					}
					if err := json.Unmarshal([]byte(body), &p); err != nil {
						return err
					}
					if p.Line > w.line {
						w.line = p.Line
					}
				case "run.children-recorded":
					w.recorded = true
				case "run.child-session":
					var c childSession
					if err := json.Unmarshal([]byte(body), &c); err != nil {
						return err
					}
					c.closeObserved = c.EndClock == "observed"
					if _, seen := w.merged[c.Transcript]; !seen {
						w.childOrder = append(w.childOrder, c.Transcript)
					}
					w.merged[c.Transcript] = c
					norm, err := json.Marshal(c)
					if err != nil {
						return err
					}
					w.children[c.Transcript] = string(norm)
				case ModelTimeoutKind:
					var mt struct {
						Count int `json:"count"`
					}
					if err := json.Unmarshal([]byte(body), &mt); err != nil {
						return err
					}
					if mt.Count > w.modelTimeouts {
						w.modelTimeouts = mt.Count
					}
				case RepromptKind:
					var rp struct {
						Count int `json:"count"`
					}
					if err := json.Unmarshal([]byte(body), &rp); err != nil {
						return err
					}
					if rp.Count > w.reprompts {
						w.reprompts = rp.Count
					}
				case EndingCallFailedKind:
					var ef struct {
						Count int `json:"count"`
					}
					if err := json.Unmarshal([]byte(body), &ef); err != nil {
						return err
					}
					if ef.Count > w.endingCallFailures {
						w.endingCallFailures = ef.Count
					}
				case OfferCheckKind:
					var oc struct {
						Seq int `json:"seq"`
					}
					if err := json.Unmarshal([]byte(body), &oc); err != nil {
						return err
					}
					if oc.Seq > w.offerCheckSeq {
						w.offerCheckSeq = oc.Seq
					}
				}
			}
			return rows.Err()
		})
	})
	if err == nil && w.offerCheckSeq > 0 && dir != "" {
		w.offerCheckOffset = resumeOfferCheckOffset(filepath.Join(dir, "offer-checks.jsonl"), w.offerCheckSeq)
	}
	return w, err
}

func (w *workerRecords) append(ctx context.Context, kind string, payload any) error {
	return w.appendAt(ctx, kind, time.Now().UTC(), payload)
}

// appendAt records an event stamped at the given time rather than the current one.
func (w *workerRecords) appendAt(ctx context.Context, kind string, at time.Time, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return w.s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", ObjectID: &w.req.RunID, Payload: body, At: at.UTC()})
		return err
	})
}

// Observation is not execution: a broken recording file never ends the worker.
// Persist failures explicitly and deduplicate repeated samples of the same failure.
func (w *workerRecords) sample(ctx context.Context, final bool) error {
	err := w.observe(ctx, final)
	message := ""
	if err != nil {
		message = err.Error()
	}
	if message != w.lastError {
		if appendErr := w.append(ctx, "run.observation-error", map[string]string{"run_id": w.req.RunID, "item_id": w.req.ItemID, "lane_id": w.req.LaneID, "error": message}); appendErr != nil {
			return appendErr
		}
		w.lastError = message
	}
	return nil
}

func (w *workerRecords) observe(ctx context.Context, final bool) error {
	raw, err := os.ReadFile(filepath.Join(w.dir, "progress"))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading worker progress: %w", err)
	}
	lines := strings.Split(string(raw), "\n")
	if !final || len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	for i, line := range lines {
		if i+1 <= w.line {
			continue
		}
		criterion := strings.TrimSpace(line)
		if criterion != "" {
			if err := w.append(ctx, "run.progress", map[string]any{"run_id": w.req.RunID, "item_id": w.req.ItemID, "lane_id": w.req.LaneID, "criterion_id": criterion, "source_line": i + 1}); err != nil {
				return err
			}
		}
		w.line = i + 1
	}
	if err := w.observeModelTimeouts(ctx); err != nil {
		return err
	}
	if err := w.observeRunStuckEvents(ctx); err != nil {
		return err
	}
	if err := w.observeOfferChecks(ctx); err != nil {
		return err
	}
	marker, err := os.ReadFile(filepath.Join(w.dir, "child-sessions-recorded"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	discovery := strings.TrimSpace(string(marker))
	if discovery != PiChildDiscovery && discovery != ClaudeChildDiscovery {
		return fmt.Errorf("unsupported child-session discovery marker %q", marker)
	}
	if !w.recorded {
		if err := w.append(ctx, "run.children-recorded", map[string]string{"run_id": w.req.RunID, "item_id": w.req.ItemID, "lane_id": w.req.LaneID, "discovery": discovery}); err != nil {
			return err
		}
		w.recorded = true
	}
	if discovery == ClaudeChildDiscovery {
		return w.observeClaudeChildren(ctx, final)
	}
	// The adapter scopes Pi's runtime root to this run. Async status and foreground
	// history name sessionFile explicitly, including nested and workflow children.
	root := filepath.Join(w.dir, "pi-subagents")
	for _, sub := range []string{"async-subagent-runs", "nested-subagent-runs", "async-subagent-results/foreground-history"} {
		err := filepath.WalkDir(filepath.Join(root, sub), func(path string, d fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if d.Name() != "status.json" && sub != "async-subagent-results/foreground-history" {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".json") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var v any
			if err = json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("reading Pi child metadata %s: %w", path, err)
			}
			return w.collect(v, final)
		})
		if err != nil {
			return err
		}
	}
	// Foreground/parallel tool updates and results carry the same sessionFile
	// metadata even when no async status file exists. Read complete stream lines only.
	f, err := os.Open(w.log)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Seek(w.logOffset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var v any
		if json.Unmarshal(raw, &v) != nil {
			w.logOffset += int64(len(raw))
			continue
		}
		if err := w.collect(v, final); err != nil {
			return err
		}
		w.logOffset += int64(len(raw))
	}
	return w.flushChildren(ctx)
}

func (w *workerRecords) discover(ctx context.Context, v any) error {
	if err := w.collect(v, false); err != nil {
		return err
	}
	return w.flushChildren(ctx)
}

func (w *workerRecords) collect(v any, final bool) error {
	switch value := v.(type) {
	case []any:
		for _, v := range value {
			if err := w.collect(v, final); err != nil {
				return err
			}
		}
	case map[string]any:
		path, _ := value["sessionFile"].(string)
		if path != "" && filepath.IsAbs(path) {
			c := childSession{RunID: w.req.RunID, ItemID: w.req.ItemID, LaneID: w.req.LaneID, Transcript: path}
			sum := sha256.Sum256([]byte(path))
			c.SessionID = fmt.Sprintf("%s-child-%x", w.req.RunID, sum[:12])
			c.Role, _ = value["agent"].(string)
			if x, ok := value["startedAt"].(float64); ok {
				n := int64(x)
				c.StartedAt = &n
			}
			if x, ok := value["endedAt"].(float64); ok {
				n := int64(x)
				c.EndedAt = &n
				c.EndClock = "observed"
			}
			// Pi's per-writer process terminal is a child-specific close observation.
			if terminal, ok := value["processTerminal"].(map[string]any); ok {
				if instances, ok := terminal["instances"].([]any); ok {
					for _, instance := range instances {
						if writer, ok := instance.(map[string]any); ok && writer["kind"] == "pi-writer" {
							if x, ok := writer["closeObservedAt"].(float64); ok {
								n := int64(x)
								c.EndedAt = &n
								c.EndClock = "observed"
								c.closeObserved = true
							}
						}
					}
				}
			}
			terminal := false
			switch value["status"] {
			case "completed", "complete", "failed", "stopped":
				terminal = true
			}
			if exit, ok := value["exitCode"].(float64); ok && exit >= 0 {
				terminal = true
			}
			ended := terminal || c.EndedAt != nil || final
			old, seen := w.merged[path]
			var facts *sessionObservation
			if !seen || (c.StartedAt == nil && old.StartedAt == nil) || ended {
				var err error
				facts, err = w.sessionFacts(path)
				if err != nil {
					return err
				}
				if facts.started != nil {
					c.StartedAt = facts.started
				}
			}
			// Record turn_count once the child (or parent run) ends rather than appending
			// a store event on every live assistant turn; active readers inspect the live
			// transcript file directly until the terminal child record is written.
			if ended {
				if x, ok := value["turnCount"].(float64); ok {
					n := int(x)
					c.Turns = &n
				}
				if usage, ok := value["usage"].(map[string]any); ok && c.Turns == nil {
					if x, ok := usage["turns"].(float64); ok {
						n := int(x)
						c.Turns = &n
					}
				}
				if facts != nil && facts.started != nil && (c.Turns == nil || facts.turns > *c.Turns) {
					n := facts.turns
					c.Turns = &n
				}
				if c.EndedAt == nil && terminal && facts != nil && facts.lastMessage != nil {
					// Older foreground history stores only a batch clock. Use this child's
					// last recorded message as a derived end, never the batch completion.
					c.EndedAt = facts.lastMessage
					c.EndClock = "derived"
				}
			}
			// Model and cost are terminal facts, like turn_count: read from the child's own
			// assistant messages, falling back to the tool-result metadata's model.
			if ended {
				if facts != nil && facts.lastModel != "" {
					c.Model = facts.lastModel
					if len(facts.models) > 1 {
						c.Models = append([]string(nil), facts.models...)
					}
				} else if m, ok := value["model"].(string); ok && m != "" {
					c.Model = m
				}
				if facts != nil && facts.exists {
					t := facts.totals()
					c.Input, c.Output, c.CacheRead, c.CacheWrite, c.Tokens, c.CostUSD = t.input, t.output, t.cacheRead, t.cacheWrite, t.tokens, t.cost
					n := t.toolCalls
					c.ToolCalls = &n
				}
			}
			// Skip unstarted pending steps that have neither a start clock nor a transcript file yet.
			if seen || ended || c.StartedAt != nil || (facts != nil && facts.exists) {
				if seen {
					c = mergeChild(old, c)
				} else {
					w.childOrder = append(w.childOrder, path)
				}
				w.merged[path] = c
			}
		}
		for _, key := range []string{"steps", "children", "results", "details", "result", "partialResult", "message"} {
			if v, ok := value[key]; ok {
				if err := w.collect(v, final); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (w *workerRecords) flushChildren(ctx context.Context) error {
	type pendingWrite struct {
		path string
		body []byte
	}
	var pending []pendingWrite
	for _, path := range w.childOrder {
		c := w.merged[path]
		body, err := json.Marshal(c)
		if err != nil {
			return err
		}
		if w.children[path] != string(body) {
			pending = append(pending, pendingWrite{path: path, body: body})
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if err := w.s.WriteTx(ctx, func(tx *store.Tx) error {
		now := time.Now().UTC()
		for _, item := range pending {
			if _, err := tx.Append(event.Event{Kind: "run.child-session", ObjectType: "run", ObjectID: &w.req.RunID, Payload: item.body, At: now}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, item := range pending {
		w.children[item.path] = string(item.body)
	}
	return nil
}

func isModelTimeoutError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "request timed out") ||
		strings.Contains(lower, "request timeout") ||
		strings.Contains(lower, "body timeout") ||
		strings.Contains(lower, "und_err_body_timeout")
}

// observeModelTimeouts scans complete JSONL stream lines appended to w.log since
// w.timeoutOffset and records one run.model-timeout event per assistant message_end
// whose error is a request timeout or body timeout.
func (w *workerRecords) observeModelTimeouts(ctx context.Context) error {
	if w.log == "" {
		return nil
	}
	f, err := os.Open(w.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Seek(w.timeoutOffset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var entry struct {
			Type    string `json:"type"`
			Message struct {
				Role         string `json:"role"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &entry) == nil &&
			entry.Type == "message_end" &&
			entry.Message.Role == "assistant" &&
			entry.Message.StopReason == "error" &&
			isModelTimeoutError(entry.Message.ErrorMessage) {
			count := w.modelTimeouts + 1
			payload := map[string]any{
				"run_id": w.req.RunID,
				"error":  strings.TrimSpace(entry.Message.ErrorMessage),
				"count":  count,
			}
			if w.req.ItemID != "" {
				payload["item_id"] = w.req.ItemID
			}
			if w.req.LaneID != "" {
				payload["lane_id"] = w.req.LaneID
			}
			if w.req.Backend != "" {
				payload["backend"] = w.req.Backend
			}
			if w.req.Node != "" {
				payload["node"] = w.req.Node
			}
			if err := w.append(ctx, ModelTimeoutKind, payload); err != nil {
				return err
			}
			w.modelTimeouts = count
		}
		w.timeoutOffset += int64(len(raw))
	}
	return nil
}

func normalizeEndingToolName(name string) string {
	switch name {
	case "land", "mcp__tillr__land":
		return "land"
	case "obstacle", "mcp__tillr__obstacle":
		return "obstacle"
	case "no_change", "mcp__tillr__no_change":
		return "no_change"
	case "surface_work", "mcp__tillr__surface_work":
		return "surface_work"
	default:
		return ""
	}
}

// isGateAnswer reports whether a land or obstacle result is one of the loop's answers
// (refused, conflict, reverted, design-answer) or a pre-call hook refusal. The call settled and the worker can act
// on it, so it is not a failed call even where the harness marks the result as an error.
func isGateAnswer(text string) bool {
	first := firstNonEmptyLine(text)
	return strings.HasPrefix(first, "ANSWER:") || isHookRefusal(first)
}

// isHookRefusal reports whether a result is the pre-call landing hook refusing the call with
// an instruction (for example, merge the staged base) that the worker can act on. A hook that
// itself failed says "the adapter's hook failed" and stays a failed call.
func isHookRefusal(first string) bool {
	return strings.HasPrefix(first, "PreToolUse:") && strings.Contains(first, " hook error: ") &&
		!strings.Contains(first, "the adapter's hook failed")
}

func firstNonEmptyLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func extractJSONText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if (b.Type == "" || b.Type == "text") && b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (w *workerRecords) baseRunEventPayload() map[string]any {
	payload := map[string]any{
		"run_id": w.req.RunID,
	}
	if w.req.ItemID != "" {
		payload["item_id"] = w.req.ItemID
		if w.itemTitle != "" {
			payload["item_title"] = w.itemTitle
		} else {
			payload["item_title"] = w.req.ItemID
		}
	}
	if w.req.LaneID != "" {
		payload["lane_id"] = w.req.LaneID
	}
	if w.req.Backend != "" {
		payload["backend"] = w.req.Backend
	}
	if w.req.Node != "" {
		payload["node"] = w.req.Node
	}
	return payload
}

// observeRunStuckEvents scans complete JSONL stream lines appended to w.log since
// w.stuckOffset and records run.reprompt and run.ending-call-failed events.
func (w *workerRecords) observeRunStuckEvents(ctx context.Context) error {
	if w.log == "" {
		return nil
	}
	f, err := os.Open(w.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Seek(w.stuckOffset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var entry struct {
			Type       string          `json:"type"`
			ToolName   string          `json:"toolName"`
			IsError    bool            `json:"isError"`
			Error      string          `json:"error"`
			Content    json.RawMessage `json:"content"`
			ResultText string          `json:"result_text"`
			HookOutput string          `json:"hook_output"`
			Result     struct {
				Content json.RawMessage `json:"content"`
				Text    string          `json:"text"`
			} `json:"result"`
			Message struct {
				Role       string          `json:"role"`
				CustomType string          `json:"customType"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &entry) == nil {
			switch entry.Type {
			case "message_end":
				if entry.Message.Role != "assistant" && (entry.Message.CustomType == "tillr-goal" || entry.Message.Role == "custom" || entry.Message.Role == "user") {
					if text := extractJSONText(entry.Message.Content); strings.Contains(text, "ended without calling") {
						count := w.reprompts + 1
						payload := w.baseRunEventPayload()
						payload["count"] = count
						payload["message"] = firstNonEmptyLine(text)
						if err := w.append(ctx, RepromptKind, payload); err != nil {
							return err
						}
						w.reprompts = count
					}
				}
			case "tool_execution_end":
				if entry.IsError {
					if tool := normalizeEndingToolName(entry.ToolName); tool != "" {
						errText := extractJSONText(entry.Result.Content)
						if errText == "" {
							errText = entry.Result.Text
						}
						if errText == "" {
							errText = entry.Error
						}
						if isGateAnswer(errText) {
							break
						}
						count := w.endingCallFailures + 1
						payload := w.baseRunEventPayload()
						payload["tool"] = tool
						payload["error"] = firstNonEmptyLine(errText)
						payload["count"] = count
						if err := w.append(ctx, EndingCallFailedKind, payload); err != nil {
							return err
						}
						w.endingCallFailures = count
					}
				}
			case "assistant":
				var blocks []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				}
				if json.Unmarshal(entry.Message.Content, &blocks) == nil {
					for _, b := range blocks {
						if b.Type == "tool_use" && b.ID != "" {
							if tool := normalizeEndingToolName(b.Name); tool != "" {
								w.endingToolCalls[b.ID] = tool
							}
						}
					}
				}
			case "user", "system":
				if entry.Type == "user" {
					var blocks []struct {
						Type      string          `json:"type"`
						ToolUseID string          `json:"tool_use_id"`
						IsError   bool            `json:"is_error"`
						Content   json.RawMessage `json:"content"`
					}
					if json.Unmarshal(entry.Message.Content, &blocks) == nil {
						for _, b := range blocks {
							if b.Type == "tool_result" && b.IsError {
								if tool := w.endingToolCalls[b.ToolUseID]; tool != "" {
									errText := extractJSONText(b.Content)
									if isGateAnswer(errText) {
										continue
									}
									count := w.endingCallFailures + 1
									payload := w.baseRunEventPayload()
									payload["tool"] = tool
									payload["error"] = firstNonEmptyLine(errText)
									payload["count"] = count
									if err := w.append(ctx, EndingCallFailedKind, payload); err != nil {
										return err
									}
									w.endingCallFailures = count
								}
							}
						}
					}
				}
				if entry.Message.Role != "assistant" {
					for _, candidate := range []string{
						extractJSONText(entry.Message.Content),
						extractJSONText(entry.Content),
						entry.HookOutput,
						entry.ResultText,
					} {
						if strings.Contains(candidate, "ended without calling") {
							count := w.reprompts + 1
							payload := w.baseRunEventPayload()
							payload["count"] = count
							payload["message"] = firstNonEmptyLine(candidate)
							if err := w.append(ctx, RepromptKind, payload); err != nil {
								return err
							}
							w.reprompts = count
							break
						}
					}
				}
			}
		}
		w.stuckOffset += int64(len(raw))
	}
	return nil
}

func resumeOfferCheckOffset(path string, ingestedSeq int) int64 {
	if ingestedSeq <= 0 || path == "" {
		return 0
	}
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	var offset int64
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) == 0 && err == io.EOF {
			break
		}
		if err == io.EOF && raw[len(raw)-1] != '\n' {
			break
		}
		var entry struct {
			Seq int `json:"seq"`
		}
		if json.Unmarshal(raw, &entry) != nil || entry.Seq > ingestedSeq {
			break
		}
		offset += int64(len(raw))
		if err != nil {
			break
		}
	}
	return offset
}

// observeOfferChecks scans complete JSONL lines appended to <dir>/offer-checks.jsonl
// since w.offerCheckOffset and records one run.offer-check event per new line.
func (w *workerRecords) observeOfferChecks(ctx context.Context) error {
	if w.dir == "" {
		return nil
	}
	path := filepath.Join(w.dir, "offer-checks.jsonl")
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = f.Seek(w.offerCheckOffset, io.SeekStart); err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		var entry map[string]any
		if json.Unmarshal(raw, &entry) != nil || entry == nil {
			w.offerCheckOffset += int64(len(raw))
			continue
		}
		seq := 0
		if rawSeq, ok := entry["seq"].(float64); ok {
			seq = int(rawSeq)
		}
		if seq > 0 && seq <= w.offerCheckSeq {
			w.offerCheckOffset += int64(len(raw))
			continue
		}
		payload := w.baseRunEventPayload()
		for k, v := range entry {
			payload[k] = v
		}
		if err := w.append(ctx, OfferCheckKind, payload); err != nil {
			return err
		}
		if seq > w.offerCheckSeq {
			w.offerCheckSeq = seq
		}
		w.offerCheckOffset += int64(len(raw))
	}
	return nil
}

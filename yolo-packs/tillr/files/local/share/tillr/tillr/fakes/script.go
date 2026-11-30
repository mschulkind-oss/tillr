// Package fakes holds the scripted fakes that let tillr's real loop run with no
// live model: the model.script engine, the workspace tool executor, the
// deterministic barrier files and the loopback fake provider
// (docs/design/tillr-scripted-fakes.md §2).
package fakes

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// RecordVersion is the only model.script schema version this package reads.
const RecordVersion = 1

// Script is one parsed model.script: an ordered list of rules, the first
// matching one of which answers each model turn.
type Script struct {
	RecordVersion int    `json:"record_version"`
	Seat          string `json:"seat,omitempty"`
	Rules         []Rule `json:"rules"`
}

// Rule is one scripted model decision and the predicate that selects it.
type Rule struct {
	ID           string        `json:"id"`
	When         When          `json:"when"`
	Thinking     string        `json:"thinking,omitempty"`
	Text         string        `json:"text,omitempty"`
	ToolCalls    []ToolCall    `json:"tool_calls,omitempty"`
	End          *End          `json:"end,omitempty"`
	Refusal      *Refusal      `json:"refusal,omitempty"`
	RepeatCall   *RepeatCall   `json:"repeat_call,omitempty"`
	QuotaWindow  *QuotaWindow  `json:"quota_window,omitempty"`
	PauseBarrier *PauseBarrier `json:"pause_barrier,omitempty"`
	Stall        *Stall        `json:"stall,omitempty"`
	Crash        *Crash        `json:"crash,omitempty"`
	Usage        *UsageSpec    `json:"usage,omitempty"`
	MaxMatches   MaxMatches    `json:"max_matches,omitempty"`
}

// When is a rule's match predicate. Every field set must hold; a zero When
// matches any turn. Pointers distinguish "turn 0 is not asked" from a value.
type When struct {
	Seat                   string        `json:"seat,omitempty"`
	Node                   string        `json:"node,omitempty"`
	SessionMode            string        `json:"session_mode,omitempty"`
	Invocation             *int          `json:"invocation,omitempty"`
	Turn                   *int          `json:"turn,omitempty"`
	PromptContains         string        `json:"prompt_contains,omitempty"`
	LastToolResultContains string        `json:"last_tool_result_contains,omitempty"`
	LastToolIsError        *bool         `json:"last_tool_is_error,omitempty"`
	HasRefusal             *bool         `json:"has_refusal,omitempty"`
	WorktreeFileContains   *FileContains `json:"worktree_file_contains,omitempty"`
}

// FileContains holds when Path (relative to the worktree) exists and contains
// Contains.
type FileContains struct {
	Path     string `json:"path"`
	Contains string `json:"contains"`
}

// ToolCall is one canonical workspace tool call. Which fields apply depends on
// Tool; unknown JSON keys are refused at parse time.
type ToolCall struct {
	Tool            string   `json:"tool"`
	Path            string   `json:"path,omitempty"`
	Content         string   `json:"content,omitempty"`
	OldString       string   `json:"old_string,omitempty"`
	NewString       string   `json:"new_string,omitempty"`
	Edits           []Edit   `json:"edits,omitempty"`
	Command         string   `json:"command,omitempty"`
	TimeoutSeconds  int      `json:"timeout_seconds,omitempty"`
	Pattern         string   `json:"pattern,omitempty"`
	Glob            string   `json:"glob,omitempty"`
	Literal         bool     `json:"literal,omitempty"`
	CaseInsensitive bool     `json:"case_insensitive,omitempty"`
	Offset          int      `json:"offset,omitempty"`
	Limit           int      `json:"limit,omitempty"`
	Criterion       string   `json:"criterion,omitempty"`
	Criteria        []string `json:"criteria,omitempty"`
	Name            string   `json:"name,omitempty"`
}

// Edit is one exact text replacement inside an edit_file call.
type Edit struct {
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
}

// End is an abstract ending the fake lowers per the adapter's declared ending
// capability: a landing/obstacle/no_change call, or a RESULT footer.
type End struct {
	Kind         string            `json:"kind"`
	Summary      string            `json:"summary,omitempty"`
	ObstacleKind string            `json:"obstacle_kind,omitempty"`
	Fields       map[string]string `json:"fields,omitempty"`
	Cause        string            `json:"cause,omitempty"`
	Evidence     string            `json:"evidence,omitempty"`
	WhyNoChange  string            `json:"why_no_change,omitempty"`
	Footer       string            `json:"footer,omitempty"`
}

// Refusal is a model turn that refuses: prose with no tool call and no footer.
type Refusal struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// RepeatCall answers Count consecutive turns with the identical tool call.
type RepeatCall struct {
	ToolCall ToolCall `json:"tool_call"`
	Count    int      `json:"count"`
}

// QuotaWindow answers a turn with a provider quota or rate-limit refusal.
type QuotaWindow struct {
	Kind          string  `json:"kind"`
	Utilization   float64 `json:"utilization"`
	Status        string  `json:"status"`
	ResetAfterSec int     `json:"reset_after_sec"`
	RetryAfterMs  int     `json:"retry_after_ms"`
	Terminal      bool    `json:"terminal"`
}

// PauseBarrier signals a barrier file, then waits for its release.
type PauseBarrier struct {
	Barrier string `json:"barrier"`
}

// Stall holds the response open at Phase (headers, body or after_settled).
type Stall struct {
	Phase string `json:"phase"`
}

// Crash drops the connection mid-response (or answers HTTP HTTPStatus when
// set). The CLI-only fields are carried for the CLI harness.
type Crash struct {
	ExitCode         int    `json:"exit_code,omitempty"`
	Signal           string `json:"signal,omitempty"`
	LeaveOpenToolUse bool   `json:"leave_open_tool_use,omitempty"`
	CorruptLine      string `json:"corrupt_line,omitempty"`
	HTTPStatus       int    `json:"http_status,omitempty"`
}

// UsageSpec is the token and cost receipt a scripted turn reports.
type UsageSpec struct {
	Input     int64    `json:"input,omitempty"`
	Output    int64    `json:"output,omitempty"`
	CacheRead int64    `json:"cache_read,omitempty"`
	Reasoning int64    `json:"reasoning,omitempty"`
	CostUSD   *float64 `json:"cost_usd,omitempty"`
}

// MaxMatches bounds how often a rule may match per invocation: a number, or
// "unbounded". The zero value means the default of 1.
type MaxMatches struct {
	N         int
	Unbounded bool
}

// UnmarshalJSON accepts a positive integer or the string "unbounded".
func (m *MaxMatches) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		if s != "unbounded" {
			return fmt.Errorf("max_matches %q: want a positive integer or \"unbounded\"", s)
		}
		*m = MaxMatches{Unbounded: true}
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil || n < 1 {
		return fmt.Errorf("max_matches %s: want a positive integer or \"unbounded\"", b)
	}
	*m = MaxMatches{N: n}
	return nil
}

// MarshalJSON mirrors UnmarshalJSON.
func (m MaxMatches) MarshalJSON() ([]byte, error) {
	if m.Unbounded {
		return []byte(`"unbounded"`), nil
	}
	return json.Marshal(m.N)
}

func (m MaxMatches) limit() int {
	if m.N == 0 {
		return 1
	}
	return m.N
}

var knownTools = map[string]bool{
	"read_file": true, "write_file": true, "edit_file": true, "list_files": true,
	"search_files": true, "bash": true, "report_progress": true, "write_output": true,
}

// ParseScript strictly decodes a model.script: unknown keys, a wrong
// record_version, a rule without an id, a duplicate id, an unknown tool or an
// unknown end/stall kind are all refused.
func ParseScript(data []byte) (*Script, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s Script
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("model.script: %w", err)
	}
	if dec.More() {
		return nil, errors.New("model.script: trailing data after the script object")
	}
	if s.RecordVersion != RecordVersion {
		return nil, fmt.Errorf("model.script: record_version %d, want %d", s.RecordVersion, RecordVersion)
	}
	if len(s.Rules) == 0 {
		return nil, errors.New("model.script: rules must not be empty")
	}
	seen := map[string]bool{}
	for i, r := range s.Rules {
		if err := r.validate(); err != nil {
			return nil, fmt.Errorf("model.script: rule %d (%q): %w", i, r.ID, err)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("model.script: duplicate rule id %q", r.ID)
		}
		seen[r.ID] = true
	}
	return &s, nil
}

func (r Rule) validate() error {
	if strings.TrimSpace(r.ID) == "" {
		return errors.New("id is required")
	}
	if m := r.When.SessionMode; m != "" && m != "new" && m != "resume" {
		return fmt.Errorf("when.session_mode %q: want new or resume", m)
	}
	calls := append([]ToolCall(nil), r.ToolCalls...)
	if r.RepeatCall != nil {
		if r.RepeatCall.Count < 1 {
			return errors.New("repeat_call.count must be at least 1")
		}
		calls = append(calls, r.RepeatCall.ToolCall)
	}
	for _, c := range calls {
		if !knownTools[c.Tool] {
			return fmt.Errorf("unknown tool %q", c.Tool)
		}
		if c.Tool == "write_output" && !safeName(c.Name) {
			return fmt.Errorf("write_output name %q is not a plain file name", c.Name)
		}
	}
	if e := r.End; e != nil {
		switch e.Kind {
		case "done", "no_change", "footer":
		case "obstacle":
			if e.ObstacleKind == "" {
				return errors.New("end obstacle needs obstacle_kind")
			}
		default:
			return fmt.Errorf("unknown end kind %q", e.Kind)
		}
		if e.Kind == "footer" {
			switch e.Footer {
			case "done", "blocked", "failed", "trunk-broken", "omit":
			default:
				return fmt.Errorf("unknown footer %q", e.Footer)
			}
		}
	}
	if r.Refusal != nil {
		switch r.Refusal.Kind {
		case "content_refusal", "uncommitted_end_turn", "adapter_preflight":
		default:
			return fmt.Errorf("unknown refusal kind %q", r.Refusal.Kind)
		}
	}
	if s := r.Stall; s != nil && s.Phase != "headers" && s.Phase != "body" && s.Phase != "after_settled" {
		return fmt.Errorf("unknown stall phase %q", s.Phase)
	}
	if r.PauseBarrier != nil && !safeName(r.PauseBarrier.Barrier) {
		return fmt.Errorf("barrier name %q is not a plain file name", r.PauseBarrier.Barrier)
	}
	return nil
}

// TurnContext is the live view of one model turn a rule is matched against.
type TurnContext struct {
	Seat            string
	Node            string
	SessionMode     string
	Prompt          string
	LastToolResult  string
	LastToolIsError bool
	HasRefusal      bool
	WorkDir         string

	// Filled by the engine from its cursor.
	Invocation int
	Turn       int
}

// UnmatchedError reports a turn no rule answers. The fake fails closed on it
// so an under-scripted scenario never silently passes or loops.
type UnmatchedError struct {
	ItemID, RunID string
	Turn          TurnContext
}

func (e *UnmatchedError) Error() string {
	return fmt.Sprintf("fake: no model.script rule matched (item_id=%s, run_id=%s, seat=%s, node=%s, session_mode=%s, invocation=%d, turn=%d)",
		e.ItemID, e.RunID, e.Turn.Seat, e.Turn.Node, e.Turn.SessionMode, e.Turn.Invocation, e.Turn.Turn)
}

// cursor is the engine state persisted between turns and fake restarts.
type cursor struct {
	Invocation int            `json:"invocation"`
	Turn       int            `json:"turn"`
	Matches    map[string]int `json:"matches"`
	PendingEnd *PendingEnd    `json:"pending_end,omitempty"`
}

// PendingEnd is an ending owed on the turn after a rule's tool calls ran: a
// landing or obstacle call must stand alone in its turn, and a footer must
// follow the tool results it reports on.
type PendingEnd struct {
	Text  string         `json:"text,omitempty"`
	Tool  string         `json:"tool,omitempty"`
	Input map[string]any `json:"input,omitempty"`
}

// Engine evaluates a Script turn by turn and persists its cursor under
// <state>/cursors/<key>.json so a restarted fake resumes where it stopped.
type Engine struct {
	mu     sync.Mutex
	script *Script
	path   string
	cur    cursor

	// ItemID and RunID only label an UnmatchedError.
	ItemID, RunID string
}

// NewEngine builds an engine over script. A non-empty stateDir enables cursor
// persistence under <stateDir>/cursors/<key>.json, loading any cursor there.
func NewEngine(script *Script, stateDir, key string) (*Engine, error) {
	e := &Engine{script: script, cur: cursor{Matches: map[string]int{}}}
	if stateDir == "" {
		return e, nil
	}
	if !safeName(key) {
		return nil, fmt.Errorf("cursor key %q is not a plain file name", key)
	}
	dir := filepath.Join(stateDir, "cursors")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	e.path = filepath.Join(dir, key+".json")
	raw, err := os.ReadFile(e.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &e.cur); err != nil {
			return nil, fmt.Errorf("reading cursor %s: %w", e.path, err)
		}
		if e.cur.Matches == nil {
			e.cur.Matches = map[string]int{}
		}
	}
	return e, nil
}

// BeginInvocation starts a new model invocation: the turn counter and the
// per-invocation match counts reset.
func (e *Engine) BeginInvocation() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cur.Invocation++
	e.cur.Turn = 0
	e.cur.Matches = map[string]int{}
	e.cur.PendingEnd = nil
	return e.save()
}

// Next advances the turn counter and returns the first rule matching t, or an
// *UnmatchedError. The cursor is saved before it returns.
func (e *Engine) Next(t TurnContext) (*Rule, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cur.Invocation == 0 {
		e.cur.Invocation = 1
	}
	e.cur.Turn++
	t.Invocation, t.Turn = e.cur.Invocation, e.cur.Turn
	for i := range e.script.Rules {
		r := &e.script.Rules[i]
		if !r.matches(t) {
			continue
		}
		if !r.hasBudget(e.cur.Matches[r.ID]) {
			continue
		}
		e.cur.Matches[r.ID]++
		return r, e.save()
	}
	_ = e.save()
	return nil, &UnmatchedError{ItemID: e.ItemID, RunID: e.RunID, Turn: t}
}

// TakePendingEnd returns and clears the ending a rule deferred past its tool
// calls, counting the turn it answers.
func (e *Engine) TakePendingEnd() (*PendingEnd, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cur.PendingEnd == nil {
		return nil, nil
	}
	p := e.cur.PendingEnd
	e.cur.PendingEnd = nil
	e.cur.Turn++
	return p, e.save()
}

// SetPendingEnd records the ending the next turn must return.
func (e *Engine) SetPendingEnd(p PendingEnd) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cur.PendingEnd = &p
	return e.save()
}

// Position returns the current invocation and turn.
func (e *Engine) Position() (invocation, turn int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cur.Invocation, e.cur.Turn
}

func (r *Rule) hasBudget(used int) bool {
	if r.RepeatCall != nil {
		return used < r.RepeatCall.Count
	}
	return r.MaxMatches.Unbounded || used < r.MaxMatches.limit()
}

func (r *Rule) matches(t TurnContext) bool {
	w := r.When
	switch {
	case w.Seat != "" && w.Seat != t.Seat,
		w.Node != "" && w.Node != t.Node,
		w.SessionMode != "" && w.SessionMode != t.SessionMode,
		w.Invocation != nil && *w.Invocation != t.Invocation,
		w.Turn != nil && *w.Turn != t.Turn,
		w.PromptContains != "" && !strings.Contains(t.Prompt, w.PromptContains),
		w.LastToolResultContains != "" && !strings.Contains(t.LastToolResult, w.LastToolResultContains),
		w.LastToolIsError != nil && *w.LastToolIsError != t.LastToolIsError,
		w.HasRefusal != nil && *w.HasRefusal != t.HasRefusal:
		return false
	}
	if f := w.WorktreeFileContains; f != nil {
		raw, err := os.ReadFile(filepath.Join(t.WorkDir, filepath.FromSlash(f.Path)))
		if err != nil || !strings.Contains(string(raw), f.Contains) {
			return false
		}
	}
	return true
}

func (e *Engine) save() error {
	if e.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(e.cur, "", "  ")
	if err != nil {
		return err
	}
	tmp := e.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, e.path)
}

// safeName reports whether s is a plain, non-hidden file name.
func safeName(s string) bool {
	if s == "" || strings.HasPrefix(s, ".") || strings.ContainsAny(s, `/\`) {
		return false
	}
	for _, r := range s {
		if !(r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

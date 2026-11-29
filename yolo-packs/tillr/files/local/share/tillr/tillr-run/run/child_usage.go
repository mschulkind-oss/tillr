package run

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ChildCostEstimator prices a child's usage when its transcript carries no cost of its
// own. The extract package registers its pricing table here, so a child's estimate and a
// parent's come from one table; run cannot import extract, which imports run. It stays nil
// in a process that never loads extract, and a child with no reported cost then has none.
var ChildCostEstimator func(model string, u ModelUsage) (float64, bool)

// childMessage is one assistant message's measured usage.
type childMessage struct {
	model string
	usage ModelUsage
	cost  *float64
}

// childUsageFields reads the token counters of both transcript dialects: Pi names them
// input, output, cacheRead, cacheWrite and totalTokens, Claude names them input_tokens,
// output_tokens, cache_read_input_tokens and cache_creation_input_tokens.
type childUsageFields struct {
	Input         *int64 `json:"input"`
	Output        *int64 `json:"output"`
	CacheRead     *int64 `json:"cacheRead"`
	CacheWrite    *int64 `json:"cacheWrite"`
	TotalTokens   *int64 `json:"totalTokens"`
	InputTokens   *int64 `json:"input_tokens"`
	OutputTokens  *int64 `json:"output_tokens"`
	CacheReadIn   *int64 `json:"cache_read_input_tokens"`
	CacheCreation *int64 `json:"cache_creation_input_tokens"`
	Cost          struct {
		Total *float64 `json:"total"`
	} `json:"cost"`
}

func first(a, b *int64) *int64 {
	if a != nil {
		return a
	}
	return b
}

func nonNeg(n *int64) *int64 {
	if n == nil || *n < 0 {
		return nil
	}
	return n
}

// measured answers the message's usage, or false when the message carried none.
func (f childUsageFields) measured(model string) (childMessage, bool) {
	m := childMessage{model: model}
	m.usage.Input = nonNeg(first(f.Input, f.InputTokens))
	m.usage.Output = nonNeg(first(f.Output, f.OutputTokens))
	m.usage.CacheRead = nonNeg(first(f.CacheRead, f.CacheReadIn))
	m.usage.CacheWrite = nonNeg(first(f.CacheWrite, f.CacheCreation))
	if t := nonNeg(f.TotalTokens); t != nil {
		m.usage.Tokens = t
	} else {
		var sum int64
		saw := false
		for _, n := range []*int64{m.usage.Input, m.usage.Output, m.usage.CacheRead, m.usage.CacheWrite} {
			if n != nil {
				sum += *n
				saw = true
			}
		}
		if saw {
			m.usage.Tokens = &sum
		}
	}
	m.cost = f.Cost.Total
	has := m.cost != nil || m.usage.Tokens != nil
	return m, has
}

// childToolBlocks lists the tool-call ids in an assistant message's content, for both
// dialects ("toolCall" in Pi, "tool_use" in Claude). A block with no id is counted once per
// appearance. Content that is not a block list (a plain string) has none.
func childToolBlocks(content json.RawMessage) (ids []string, anonymous int) {
	var blocks []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	if len(content) == 0 || json.Unmarshal(content, &blocks) != nil {
		return nil, 0
	}
	for _, b := range blocks {
		if b.Type != "toolCall" && b.Type != "tool_use" {
			continue
		}
		if b.ID == "" {
			anonymous++
		} else {
			ids = append(ids, b.ID)
		}
	}
	return ids, anonymous
}

// observeMessage folds one assistant message into the observation. Claude writes one
// transcript line per content block with the same message id and growing usage, so a
// repeated id replaces the earlier measurement rather than adding to it.
func (o *sessionObservation) observeMessage(id string, msg childMessage, hasUsage bool, content json.RawMessage) {
	if hasUsage {
		if i, ok := o.messageIndex[id]; ok && id != "" {
			o.messages[i] = msg
		} else {
			if id != "" {
				if o.messageIndex == nil {
					o.messageIndex = map[string]int{}
				}
				o.messageIndex[id] = len(o.messages)
			}
			o.messages = append(o.messages, msg)
		}
	}
	ids, anonymous := childToolBlocks(content)
	for _, tool := range ids {
		if o.toolIDs == nil {
			o.toolIDs = map[string]struct{}{}
		}
		o.toolIDs[tool] = struct{}{}
	}
	o.anonymousTools += anonymous
}

// childTotals is a transcript's measured spend.
type childTotals struct {
	input, output, cacheRead, cacheWrite, tokens *int64
	cost                                         *float64
	toolCalls                                    int
}

// totals sums the observed messages. A counter no message reported stays nil, and the cost
// is nil unless every measured message either reported a cost or could be priced: a partial
// sum would read as the child's whole spend.
func (o *sessionObservation) totals() childTotals {
	var t childTotals
	sum := func(get func(ModelUsage) *int64) *int64 {
		var total int64
		saw := false
		for _, m := range o.messages {
			if n := get(m.usage); n != nil {
				total += *n
				saw = true
			}
		}
		if !saw {
			return nil
		}
		return &total
	}
	t.input = sum(func(u ModelUsage) *int64 { return u.Input })
	t.output = sum(func(u ModelUsage) *int64 { return u.Output })
	t.cacheRead = sum(func(u ModelUsage) *int64 { return u.CacheRead })
	t.cacheWrite = sum(func(u ModelUsage) *int64 { return u.CacheWrite })
	t.tokens = sum(func(u ModelUsage) *int64 { return u.Tokens })
	var cost float64
	priced := len(o.messages) > 0
	for _, m := range o.messages {
		switch {
		case m.cost != nil:
			cost += *m.cost
		case ChildCostEstimator != nil && strings.TrimSpace(m.model) != "":
			c, ok := ChildCostEstimator(m.model, m.usage)
			if !ok {
				priced = false
			}
			cost += c
		default:
			priced = false
		}
	}
	if priced {
		t.cost = &cost
	}
	t.toolCalls = len(o.toolIDs) + o.anonymousTools
	return t
}

// ChildRollup is what a run's children measured: how many were recorded and the spend
// they reported. Tokens and Cost are nil until some child reported one.
type ChildRollup struct {
	Runs   int
	Tokens *int64
	Cost   *float64
}

// childRollup sums the merged child records. It is a pure function of the records, so a
// resumed run that re-reads earlier segments' children rolls up the same totals.
func (w *workerRecords) childRollup() ChildRollup {
	var r ChildRollup
	for _, path := range w.childOrder {
		c := w.merged[path]
		r.Runs++
		if c.Tokens != nil {
			n := *c.Tokens
			if r.Tokens != nil {
				n += *r.Tokens
			}
			r.Tokens = &n
		}
		if c.CostUSD != nil {
			n := *c.CostUSD
			if r.Cost != nil {
				n += *r.Cost
			}
			r.Cost = &n
		}
	}
	return r
}

// RollChildren records the children's spend beside the parent's. Tokens and CostUSD become
// the run's total (parent plus known child) only when the parent itself reported that
// number, so an unreported parent never turns a child's figure into the whole run's; the
// parent's own figures stay in ParentTokens and ParentCostUSD and the child's in the
// Child fields. recorded says the adapter recorded children at all, which makes zero
// children a measurement rather than an absence.
func RollChildren(u *Usage, r ChildRollup, recorded bool) *Usage {
	if !recorded && r.Runs == 0 {
		return u
	}
	if u == nil {
		u = &Usage{}
	}
	runs := r.Runs
	u.ChildRuns = &runs
	u.ChildTokens, u.ChildCostUSD = r.Tokens, r.Cost
	if u.Tokens != nil {
		parent := *u.Tokens
		u.ParentTokens = &parent
		if r.Tokens != nil {
			total := parent + *r.Tokens
			u.Tokens = &total
		}
	}
	if u.CostUSD != nil {
		parent := *u.CostUSD
		u.ParentCostUSD = &parent
		if r.Cost != nil {
			total := parent + *r.Cost
			u.CostUSD = &total
		}
	}
	return u
}

// The child-session discovery markers an adapter writes to TILLR_CHILD_SESSIONS_MARKER.
const (
	// PiChildDiscovery says Pi's subagent runtime root, scoped to this run, names every
	// child's session file.
	PiChildDiscovery = "pi-subagents-v1"
	// ClaudeChildDiscovery says the Claude adapter wrote ClaudeSessionFile under
	// TILLR_CHILD_SESSIONS_ROOT, naming where Claude Code keeps this run's subagent
	// transcripts.
	ClaudeChildDiscovery = "claude-subagents-v1"
	// ClaudeSessionFile holds two lines: Claude Code's projects directory and the session id.
	ClaudeSessionFile = "claude-session"
	// childRootName is the directory under the run's scratch that TILLR_CHILD_SESSIONS_ROOT names.
	childRootName = "pi-subagents"
)

// observeClaudeChildren records each subagent transcript Claude Code wrote for this run's
// session, at <projects>/<project>/<session>/subagents/agent-<id>.jsonl, with the role from
// its agent-<id>.meta.json when present. A child is complete only when the run is: Claude
// keeps no per-child status file, and a live transcript's usage is not a terminal fact.
func (w *workerRecords) observeClaudeChildren(ctx context.Context, final bool) error {
	raw, err := os.ReadFile(filepath.Join(w.dir, childRootName, ClaudeSessionFile))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) == "" || strings.TrimSpace(lines[1]) == "" {
		return fmt.Errorf("reading %s: want a projects directory and a session id", ClaudeSessionFile)
	}
	projects, session := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	if strings.ContainsAny(session, `/\`) || session == "." || session == ".." {
		return fmt.Errorf("reading %s: session id %q is not a file name", ClaudeSessionFile, session)
	}
	paths, err := filepath.Glob(filepath.Join(projects, "*", session, "subagents", "agent-*.jsonl"))
	if err != nil {
		return err
	}
	sort.Strings(paths)
	status := "running"
	if final {
		status = "completed"
	}
	children := make([]any, 0, len(paths))
	for _, path := range paths {
		child := map[string]any{"sessionFile": path, "status": status}
		if meta, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil {
			var m struct {
				AgentType string `json:"agentType"`
			}
			if json.Unmarshal(meta, &m) == nil && m.AgentType != "" {
				child["agent"] = m.AgentType
			}
		}
		children = append(children, child)
	}
	if err := w.collect(map[string]any{"children": children}, final); err != nil {
		return err
	}
	return w.flushChildren(ctx)
}

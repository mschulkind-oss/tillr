package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// modelRateTier holds API-equivalent USD rates per 1M tokens.
type modelRateTier struct {
	Input      float64
	Output     float64
	CacheRead  float64
	CacheWrite float64
}

type modelRateSpec struct {
	Base           modelRateTier
	HighInputLimit int64
	HighTier       *modelRateTier
	Expensive      bool
}

// apiModelRates matches Pi's provider catalog / Token Badger (USD per 1M tokens, clearly labeled "est.").
var apiModelRates = map[string]modelRateSpec{
	"gemini-4-neon": {
		Base:      modelRateTier{Input: 3.0, Output: 15.0, CacheRead: 0.15, CacheWrite: 0},
		Expensive: true,
	},
	"gemini-4-hydrogen": {
		Base:      modelRateTier{Input: 1.5, Output: 7.5, CacheRead: 0.075, CacheWrite: 0},
		Expensive: true,
	},
	"gemini-4-carbon": {
		Base:      modelRateTier{Input: 4.0, Output: 20.0, CacheRead: 0.20, CacheWrite: 0},
		Expensive: true,
	},
	"claude-haiku-5.5": {
		Base:           modelRateTier{Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125},
		HighInputLimit: 100_000,
		HighTier:       &modelRateTier{Input: 0.50, Output: 2.50, CacheRead: 0.05, CacheWrite: 0.625},
		Expensive:      false,
	},
	"claude-sonnet-5.5": {
		Base:      modelRateTier{Input: 2.0, Output: 10.0, CacheRead: 0.10, CacheWrite: 2.50},
		Expensive: true,
	},
	"claude-opus-5.5": {
		Base:      modelRateTier{Input: 4.0, Output: 20.0, CacheRead: 0.20, CacheWrite: 5.0},
		Expensive: true,
	},
	"mai-code-2": {
		Base:      modelRateTier{Input: 0.50, Output: 2.50, CacheRead: 0.025, CacheWrite: 0},
		Expensive: false,
	},
	"mai-code-2-flash": {
		Base:      modelRateTier{Input: 0.05, Output: 0.25, CacheRead: 0.005, CacheWrite: 0},
		Expensive: false,
	},
	"gpt-6-luna": {
		Base:           modelRateTier{Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125},
		HighInputLimit: 272_000,
		HighTier:       &modelRateTier{Input: 0.20, Output: 0.75, CacheRead: 0.02, CacheWrite: 0.25},
		Expensive:      false,
	},
	"gemini-3.8-flash": {
		Base:      modelRateTier{Input: 0.75, Output: 3.75, CacheRead: 0.075, CacheWrite: 0},
		Expensive: false,
	},
}

// normalizeModelID strips provider prefixes like "github-copilot/" and normalizes casing.
func normalizeModelID(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if idx := strings.LastIndex(s, "/"); idx >= 0 {
		s = s[idx+1:]
	}
	return s
}

func isExpensiveModel(raw string) bool {
	spec, ok := apiModelRates[normalizeModelID(raw)]
	return ok && spec.Expensive
}

// estimateModelCostUSD computes the estimated API-equivalent cost in USD for one turn or aggregate usage.
func estimateModelCostUSD(rawModel string, input, output, cacheRead, cacheWrite int64) (float64, bool) {
	spec, ok := apiModelRates[normalizeModelID(rawModel)]
	if !ok {
		return 0, false
	}
	tier := spec.Base
	if spec.HighTier != nil && spec.HighInputLimit > 0 && (input+cacheRead) > spec.HighInputLimit {
		tier = *spec.HighTier
	}
	cost := (float64(input)*tier.Input +
		float64(output)*tier.Output +
		float64(cacheRead)*tier.CacheRead +
		float64(cacheWrite)*tier.CacheWrite) / 1_000_000.0
	return cost, true
}

func roundUSD(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func roundPct(v float64) float64 {
	return math.Round(v*10) / 10
}

type traceModelBreakdown struct {
	Model        string  `json:"model"`
	Expensive    bool    `json:"expensive"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheRead    int64   `json:"cache_read"`
	CacheWrite   int64   `json:"cache_write"`
	TotalTokens  int64   `json:"total_tokens"`
	EstCostUSD   float64 `json:"est_cost_usd"`
	CostShare    float64 `json:"cost_share"`
	Turns        int     `json:"turns"`
	Runs         int     `json:"runs"`
}

type traceSeatBreakdown struct {
	Seat        string  `json:"seat"`
	Runs        int     `json:"runs"`
	Turns       int     `json:"turns"`
	WallMS      int64   `json:"wall_ms"`
	TotalTokens int64   `json:"total_tokens"`
	EstCostUSD  float64 `json:"est_cost_usd"`
	CostShare   float64 `json:"cost_share"`
}

// traceSpendRow is one Model or (Seat, Model) line of an item's spend breakdown.
// The *_pct fields are shares of the item totals for price, tokens and wall time.
// A run's wall time is split across its models in proportion to their tokens.
type traceSpendRow struct {
	Seat        string  `json:"seat,omitempty"`
	Model       string  `json:"model"`
	Expensive   bool    `json:"expensive"`
	Runs        int     `json:"runs"`
	Turns       int     `json:"turns"`
	WallMS      int64   `json:"wall_ms"`
	TotalTokens int64   `json:"total_tokens"`
	EstCostUSD  float64 `json:"est_cost_usd"`
	PricePct    float64 `json:"price_pct"`
	TokensPct   float64 `json:"tokens_pct"`
	WorkPct     float64 `json:"work_pct"`
}

type traceItemRow struct {
	ItemID             string                `json:"item_id"`
	Title              string                `json:"title"`
	State              string                `json:"state"`
	Kind               string                `json:"kind,omitempty"`
	RunCount           int                   `json:"run_count"`
	Turns              int                   `json:"turns"`
	WallMS             int64                 `json:"wall_ms"`
	InputTokens        int64                 `json:"input_tokens"`
	OutputTokens       int64                 `json:"output_tokens"`
	CacheRead          int64                 `json:"cache_read"`
	CacheWrite         int64                 `json:"cache_write"`
	TotalTokens        int64                 `json:"total_tokens"`
	CacheHitRate       float64               `json:"cache_hit_rate"`
	EstCostUSD         float64               `json:"est_cost_usd"`
	ExpensiveCostUSD   float64               `json:"expensive_cost_usd"`
	ExpensiveCostShare float64               `json:"expensive_cost_share"`
	Models             []traceModelBreakdown `json:"models"`
	LastRunAtMS        int64                 `json:"last_run_at_ms"`
	UpdatedAtMS        int64                 `json:"updated_at_ms"`
	IsSplitParent      bool                  `json:"is_split_parent"`
	IsSplitChild       bool                  `json:"is_split_child"`
	SplitChildCount    int                   `json:"split_child_count"`
	BlockedByCount     int                   `json:"blocked_by_count"`
	BlocksCount        int                   `json:"blocks_count"`
}

type traceItemsResponse struct {
	Items      []traceItemRow `json:"items"`
	TotalCount int            `json:"total_count"`
}

type traceRelatedItem struct {
	ItemID string `json:"item_id"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Label  string `json:"label,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

type traceSplitInfo struct {
	IsParent  bool               `json:"is_parent"`
	IsChild   bool               `json:"is_child"`
	Parent    *traceRelatedItem  `json:"parent,omitempty"`
	Children  []traceRelatedItem `json:"children"`
	BlockedBy []traceRelatedItem `json:"blocked_by"`
	Blocks    []traceRelatedItem `json:"blocks"`
	Note      string             `json:"note,omitempty"`
}

type traceDagNode struct {
	ID                string                `json:"id"`
	RunID             string                `json:"run_id"`
	Attempt           int                   `json:"attempt"`
	ReusedFromAttempt int                   `json:"reused_from_attempt,omitempty"`
	Stage             string                `json:"stage"`
	Kind              string                `json:"kind"`
	Seat              string                `json:"seat"`
	Backend           string                `json:"backend"`
	Model             string                `json:"model"`
	Expensive         bool                  `json:"expensive"`
	Status            string                `json:"status"`
	EndCause          string                `json:"end_cause,omitempty"`
	StartedAtMS       int64                 `json:"started_at_ms"`
	FinishedAtMS      int64                 `json:"finished_at_ms"`
	WallMS            int64                 `json:"wall_ms"`
	Turns             int                   `json:"turns"`
	InputTokens       int64                 `json:"input_tokens"`
	OutputTokens      int64                 `json:"output_tokens"`
	CacheRead         int64                 `json:"cache_read"`
	CacheWrite        int64                 `json:"cache_write"`
	TotalTokens       int64                 `json:"total_tokens"`
	EstCostUSD        float64               `json:"est_cost_usd"`
	CostShare         float64               `json:"cost_share"`
	Models            []traceModelBreakdown `json:"models"`
	LogPresent        bool                  `json:"log_present"`
}

type traceDagEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
}

type traceDag struct {
	Nodes []traceDagNode `json:"nodes"`
	Edges []traceDagEdge `json:"edges"`
}

type traceItemDetailResponse struct {
	Item             traceItemRow         `json:"item"`
	SplitInfo        traceSplitInfo       `json:"split_info"`
	ModelSummary     []traceSpendRow      `json:"model_summary"`
	SeatSummary      []traceSeatBreakdown `json:"seat_summary"`
	SeatModelSummary []traceSpendRow      `json:"seat_model_summary"`
	DAG              traceDag             `json:"dag"`
}

type traceTimeBreakdown struct {
	TotalWallMS  int64 `json:"total_wall_ms"`
	ModelThinkMS int64 `json:"model_think_ms"`
	ToolWaitMS   int64 `json:"tool_wait_ms"`
	OverheadMS   int64 `json:"overhead_ms"`
}

type traceSpan struct {
	ID            string  `json:"id"`
	ParentID      string  `json:"parent_id,omitempty"`
	TurnIndex     int     `json:"turn_index"`
	Kind          string  `json:"kind"` // "llm_turn" | "tool_call"
	Name          string  `json:"name"`
	Label         string  `json:"label"`
	Model         string  `json:"model,omitempty"`
	Expensive     bool    `json:"expensive,omitempty"`
	StartedAtMS   int64   `json:"started_at_ms"`
	FinishedAtMS  int64   `json:"finished_at_ms"`
	DurationMS    int64   `json:"duration_ms"`
	OffsetMS      int64   `json:"offset_ms"`
	IsError       bool    `json:"is_error,omitempty"`
	IsSlowest     bool    `json:"is_slowest,omitempty"`
	EstCostUSD    float64 `json:"est_cost_usd,omitempty"`
	InputTokens   int64   `json:"input_tokens,omitempty"`
	OutputTokens  int64   `json:"output_tokens,omitempty"`
	CacheRead     int64   `json:"cache_read,omitempty"`
	ArgsPreview   string  `json:"args_preview,omitempty"`
	ResultPreview string  `json:"result_preview,omitempty"`
}

type traceContextRead struct {
	Path          string   `json:"path"`
	ReadCount     int      `json:"read_count"`
	LinesRead     int      `json:"lines_read"`
	BytesRead     int64    `json:"bytes_read"`
	FileSizeBytes *int64   `json:"file_size_bytes"`
	PctOfFile     *float64 `json:"pct_of_file"`
	FileExists    bool     `json:"file_exists"`
	Tools         []string `json:"tools"`
	TurnIndices   []int    `json:"turn_indices"`
}

type traceTurnSeriesPoint struct {
	TurnIndex         int     `json:"turn_index"`
	Model             string  `json:"model"`
	Expensive         bool    `json:"expensive"`
	CacheRead         int64   `json:"cache_read"`
	FreshInput        int64   `json:"fresh_input"`
	Output            int64   `json:"output"`
	CacheWrite        int64   `json:"cache_write"`
	TotalTokens       int64   `json:"total_tokens"`
	TurnCostUSD       float64 `json:"turn_cost_usd"`
	CumulativeCostUSD float64 `json:"cumulative_cost_usd"`
	DurationMS        int64   `json:"duration_ms"`
}

type traceToolCallDetail struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Arguments   string `json:"arguments"`
	Result      string `json:"result"`
	ResultBytes int    `json:"result_bytes"`
	Truncated   bool   `json:"truncated,omitempty"`
	IsError     bool   `json:"is_error,omitempty"`
	DurationMS  int64  `json:"duration_ms"`
}

type traceTurnTranscript struct {
	TurnIndex    int                   `json:"turn_index"`
	Model        string                `json:"model"`
	Expensive    bool                  `json:"expensive"`
	StartedAtMS  int64                 `json:"started_at_ms"`
	FinishedAtMS int64                 `json:"finished_at_ms"`
	DurationMS   int64                 `json:"duration_ms"`
	EstCostUSD   float64               `json:"est_cost_usd"`
	InputTokens  int64                 `json:"input_tokens"`
	OutputTokens int64                 `json:"output_tokens"`
	CacheRead    int64                 `json:"cache_read"`
	CacheWrite   int64                 `json:"cache_write"`
	Thinking     string                `json:"thinking,omitempty"`
	Text         string                `json:"text,omitempty"`
	ToolCalls    []traceToolCallDetail `json:"tool_calls"`
}

type traceRunDetailResponse struct {
	RunID         string                 `json:"run_id"`
	ItemID        string                 `json:"item_id"`
	Stage         string                 `json:"stage"`
	Seat          string                 `json:"seat"`
	Backend       string                 `json:"backend"`
	Model         string                 `json:"model"`
	Expensive     bool                   `json:"expensive"`
	Status        string                 `json:"status"`
	StartedAtMS   int64                  `json:"started_at_ms"`
	FinishedAtMS  int64                  `json:"finished_at_ms"`
	LogStatus     string                 `json:"log_status"` // "present" | "absent" | "empty" | "unreadable"
	LogNote       string                 `json:"log_note,omitempty"`
	TimeBreakdown traceTimeBreakdown     `json:"time_breakdown"`
	Spans         []traceSpan            `json:"spans"`
	ContextReads  []traceContextRead     `json:"context_reads"`
	Series        []traceTurnSeriesPoint `json:"series"`
	Turns         []traceTurnTranscript  `json:"turns"`
}

type runCostSummary struct {
	Models       map[string]*traceModelBreakdown
	Turns        int
	InputTokens  int64
	OutputTokens int64
	CacheRead    int64
	CacheWrite   int64
	TotalTokens  int64
	EstCostUSD   float64
	PrimaryModel string
}

// readUsageBatch loads run.finish usage payloads for many runs in chunked SQL queries.
func readUsageBatch(r *store.Reader, runs []storeRun) (map[string]runUsage, error) {
	out := make(map[string]runUsage, len(runs))
	var seqs []int64
	seqToRuns := make(map[int64][]storeRun)
	var fallbackIDs []string
	fallbackRuns := make(map[string]storeRun)

	for _, run := range runs {
		out[run.RunID] = runUsage{Backend: run.Backend, Tokens: run.UsageTokens, Models: []modelUsage{}, Turns: []turnUsage{}}
		if run.EventSeq > 0 {
			if _, ok := seqToRuns[run.EventSeq]; !ok {
				seqs = append(seqs, run.EventSeq)
			}
			seqToRuns[run.EventSeq] = append(seqToRuns[run.EventSeq], run)
		} else if run.RunID != "" {
			if _, ok := fallbackRuns[run.RunID]; !ok {
				fallbackIDs = append(fallbackIDs, run.RunID)
				fallbackRuns[run.RunID] = run
			}
		}
	}

	applyPayload := func(run storeRun, body []byte) {
		u := out[run.RunID]
		if len(body) > 0 {
			var finish struct {
				SpendStatus string `json:"spend_status"`
				Usage       *struct {
					Details *runUsage `json:"details"`
				} `json:"usage"`
			}
			if json.Unmarshal(body, &finish) == nil {
				u.SpendStatus = finish.SpendStatus
				if finish.Usage != nil && finish.Usage.Details != nil {
					d := finish.Usage.Details
					u.Models = append([]modelUsage(nil), d.Models...)
					u.Turns = append([]turnUsage(nil), d.Turns...)
					u.FirstOutputMS = d.FirstOutputMS
					u.OutputTPS = d.OutputTPS
				}
			}
		}
		for i := range u.Models {
			u.Models[i].Backend = run.Backend
			if len(u.Models) == 1 && u.Models[i].Tokens == nil {
				u.Models[i].Tokens = u.Tokens
			}
		}
		for i := range u.Turns {
			u.Turns[i].Backend = run.Backend
		}
		if len(u.Models) == 0 && run.UsageTokens != nil {
			u.Models = append(u.Models, modelUsage{Backend: run.Backend, Tokens: run.UsageTokens})
		}
		out[run.RunID] = u
	}

	const chunk = 400
	for start := 0; start < len(seqs); start += chunk {
		end := start + chunk
		if end > len(seqs) {
			end = len(seqs)
		}
		batch := seqs[start:end]
		args := make([]any, len(batch))
		for i, s := range batch {
			args[i] = s
		}
		rows, err := r.Query(`SELECT seq, payload FROM events WHERE seq IN (`+sqlPlaceholders(len(batch))+`) AND kind='run.finish'`, args...)
		if isMissingTable(err) {
			break
		}
		if err != nil {
			return nil, err
		}
		seen := make(map[int64]bool, len(batch))
		for rows.Next() {
			var seq int64
			var body []byte
			if err := rows.Scan(&seq, &body); err != nil {
				rows.Close()
				return nil, err
			}
			seen[seq] = true
			for _, run := range seqToRuns[seq] {
				applyPayload(run, body)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, seq := range batch {
			if !seen[seq] {
				for _, run := range seqToRuns[seq] {
					applyPayload(run, nil)
				}
			}
		}
	}

	for start := 0; start < len(fallbackIDs); start += chunk {
		end := start + chunk
		if end > len(fallbackIDs) {
			end = len(fallbackIDs)
		}
		batch := fallbackIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(`SELECT object_id, payload FROM events WHERE object_type='run' AND object_id IN (`+sqlPlaceholders(len(batch))+`) AND kind='run.finish' ORDER BY seq ASC`, args...)
		if isMissingTable(err) {
			break
		}
		if err != nil {
			return nil, err
		}
		latest := make(map[string][]byte, len(batch))
		for rows.Next() {
			var id string
			var body []byte
			if err := rows.Scan(&id, &body); err != nil {
				rows.Close()
				return nil, err
			}
			latest[id] = append([]byte(nil), body...)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		for _, id := range batch {
			applyPayload(fallbackRuns[id], latest[id])
		}
	}

	return out, nil
}

func int64Val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func summarizeRunCost(run storeRun, u runUsage) runCostSummary {
	res := runCostSummary{
		Models: make(map[string]*traceModelBreakdown),
	}
	addModel := func(rawModel string, inTok, outTok, crTok, cwTok, totTok int64, turns int) float64 {
		model := normalizeModelID(rawModel)
		if model == "" {
			if run.Backend != "" {
				model = run.Backend + " (unknown)"
			} else {
				model = "unknown"
			}
		}
		if totTok == 0 {
			totTok = inTok + outTok + crTok + cwTok
		}
		cost, known := estimateModelCostUSD(model, inTok, outTok, crTok, cwTok)
		b, ok := res.Models[model]
		if !ok {
			b = &traceModelBreakdown{
				Model:     model,
				Expensive: isExpensiveModel(model),
				Runs:      1,
			}
			res.Models[model] = b
		}
		b.InputTokens += inTok
		b.OutputTokens += outTok
		b.CacheRead += crTok
		b.CacheWrite += cwTok
		b.TotalTokens += totTok
		b.Turns += turns
		if known {
			b.EstCostUSD += cost
		}
		res.InputTokens += inTok
		res.OutputTokens += outTok
		res.CacheRead += crTok
		res.CacheWrite += cwTok
		res.TotalTokens += totTok
		res.Turns += turns
		return cost
	}

	if len(u.Turns) > 0 {
		for _, t := range u.Turns {
			m := ""
			if t.Model != nil {
				m = *t.Model
			}
			res.EstCostUSD += addModel(m, int64Val(t.Input), int64Val(t.Output), int64Val(t.CacheRead), int64Val(t.CacheWrite), int64Val(t.Tokens), 1)
		}
	} else if len(u.Models) > 0 {
		for _, m := range u.Models {
			name := ""
			if m.Model != nil {
				name = *m.Model
			}
			res.EstCostUSD += addModel(name, int64Val(m.Input), int64Val(m.Output), int64Val(m.CacheRead), int64Val(m.CacheWrite), int64Val(m.Tokens), 0)
		}
	}

	// If rate table had no match (e.g. unknown model) and store recorded CostUSD, preserve it.
	if res.EstCostUSD == 0 && run.CostUSD != nil && *run.CostUSD > 0 {
		res.EstCostUSD = *run.CostUSD
		if len(res.Models) == 1 {
			for _, b := range res.Models {
				b.EstCostUSD = *run.CostUSD
			}
		}
	}

	// Choose primary model by highest cost, then highest tokens.
	var best *traceModelBreakdown
	for _, b := range res.Models {
		if best == nil || b.EstCostUSD > best.EstCostUSD || (b.EstCostUSD == best.EstCostUSD && b.TotalTokens > best.TotalTokens) {
			best = b
		}
	}
	if best != nil {
		res.PrimaryModel = best.Model
	}
	return res
}

func finalizeModelBreakdowns(m map[string]*traceModelBreakdown, totalCost float64) []traceModelBreakdown {
	out := make([]traceModelBreakdown, 0, len(m))
	for _, b := range m {
		cp := *b
		cp.EstCostUSD = roundUSD(cp.EstCostUSD)
		if totalCost > 0 {
			cp.CostShare = roundPct((b.EstCostUSD / totalCost) * 100.0)
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EstCostUSD != out[j].EstCostUSD {
			return out[i].EstCostUSD > out[j].EstCostUSD
		}
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		return out[i].Model < out[j].Model
	})
	return out
}

// spendCell accumulates one Model or (Seat, Model) line before shares are computed.
type spendCell struct {
	row    traceSpendRow
	wallMS float64
}

// modelWallShare is the fraction of a run's wall time attributed to one of its models.
// It follows the model's token share; a run with no tokens charges its primary model.
func modelWallShare(rc runCostSummary, model string) float64 {
	if rc.TotalTokens > 0 {
		return float64(rc.Models[model].TotalTokens) / float64(rc.TotalTokens)
	}
	if model == rc.PrimaryModel {
		return 1
	}
	return 0
}

// addSpendCell adds one run's usage for a model into the cell keyed by seat and model.
func addSpendCell(cells map[string]*spendCell, seat, model string, b *traceModelBreakdown, wallMS float64) {
	key := seat + "\x00" + model
	c, ok := cells[key]
	if !ok {
		c = &spendCell{row: traceSpendRow{Seat: seat, Model: model, Expensive: b.Expensive}}
		cells[key] = c
	}
	c.row.Runs += b.Runs
	c.row.Turns += b.Turns
	c.row.TotalTokens += b.TotalTokens
	c.row.EstCostUSD += b.EstCostUSD
	c.wallMS += wallMS
}

// finalizeSpendRows turns cells into rows sorted by price share, then token share.
// Shares are taken against the item totals on itemRow.
func finalizeSpendRows(cells map[string]*spendCell, itemRow traceItemRow) []traceSpendRow {
	out := make([]traceSpendRow, 0, len(cells))
	for _, c := range cells {
		row := c.row
		row.WallMS = int64(math.Round(c.wallMS))
		row.EstCostUSD = roundUSD(row.EstCostUSD)
		if itemRow.EstCostUSD > 0 {
			row.PricePct = roundPct((c.row.EstCostUSD / itemRow.EstCostUSD) * 100.0)
		}
		if itemRow.TotalTokens > 0 {
			row.TokensPct = roundPct((float64(row.TotalTokens) / float64(itemRow.TotalTokens)) * 100.0)
		}
		if itemRow.WallMS > 0 {
			row.WorkPct = roundPct((float64(row.WallMS) / float64(itemRow.WallMS)) * 100.0)
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EstCostUSD != out[j].EstCostUSD {
			return out[i].EstCostUSD > out[j].EstCostUSD
		}
		if out[i].TotalTokens != out[j].TotalTokens {
			return out[i].TotalTokens > out[j].TotalTokens
		}
		if out[i].Seat != out[j].Seat {
			return out[i].Seat < out[j].Seat
		}
		return out[i].Model < out[j].Model
	})
	return out
}

func runWallMS(run storeRun, nowMS int64) int64 {
	if run.StartedAtMS <= 0 {
		return 0
	}
	end := run.FinishedAtMS
	if end <= 0 {
		end = nowMS
	}
	if end < run.StartedAtMS {
		return 0
	}
	return end - run.StartedAtMS
}

// traceItemsPayload serves GET /api/v1/trace/items.
func (s *server) traceItemsPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	items, err := readItems(r)
	if err != nil {
		return nil, unreadable(err)
	}
	runs, err := readUsageRuns(r)
	if err != nil {
		return nil, unreadable(err)
	}
	splits, err := readAllSplits(r)
	if err != nil {
		return nil, unreadable(err)
	}
	partIdx := splitPartIndex(splits)
	allEdges, err := readAllEdges(r)
	if err != nil {
		return nil, unreadable(err)
	}
	blocksCount := make(map[string]int)
	for _, edges := range allEdges {
		for _, e := range edges {
			blocksCount[e.BlockedBy]++
		}
	}

	runsByItem := make(map[string][]storeRun)
	var itemRunsFlat []storeRun
	for _, run := range runs {
		if run.ItemID == "" {
			continue
		}
		runsByItem[run.ItemID] = append(runsByItem[run.ItemID], run)
		itemRunsFlat = append(itemRunsFlat, run)
	}

	usageMap, err := readUsageBatch(r, itemRunsFlat)
	if err != nil {
		return nil, unreadable(err)
	}

	nowMS := s.clock().UnixMilli()
	q := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("q")))
	sortBy := req.URL.Query().Get("sort")
	if sortBy == "" {
		sortBy = "cost"
	}
	limit := 200
	if raw := req.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 1000 {
			limit = n
		}
	}

	rows := make([]traceItemRow, 0, len(runsByItem))
	for _, item := range items {
		iruns := runsByItem[item.ItemID]
		if len(iruns) == 0 {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(item.ItemID), q) && !strings.Contains(strings.ToLower(item.Title), q) {
			continue
		}
		row := buildTraceItemRow(item, iruns, usageMap, splits, partIdx, allEdges[item.ItemID], blocksCount[item.ItemID], nowMS)
		rows = append(rows, row)
	}

	switch sortBy {
	case "slowest":
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].WallMS != rows[j].WallMS {
				return rows[i].WallMS > rows[j].WallMS
			}
			return rows[i].EstCostUSD > rows[j].EstCostUSD
		})
	case "recent":
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].LastRunAtMS != rows[j].LastRunAtMS {
				return rows[i].LastRunAtMS > rows[j].LastRunAtMS
			}
			return rows[i].EstCostUSD > rows[j].EstCostUSD
		})
	default: // "cost"
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].EstCostUSD != rows[j].EstCostUSD {
				return rows[i].EstCostUSD > rows[j].EstCostUSD
			}
			if rows[i].WallMS != rows[j].WallMS {
				return rows[i].WallMS > rows[j].WallMS
			}
			return rows[i].ItemID < rows[j].ItemID
		})
	}

	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return precleaned{raw: traceItemsResponse{Items: rows, TotalCount: total}}, nil
}

func buildTraceItemRow(
	item storeItem,
	iruns []storeRun,
	usageMap map[string]runUsage,
	splits map[string]splitStatement,
	partIdx map[string]splitPartMembership,
	blockedBy []storeEdge,
	blocksCount int,
	nowMS int64,
) traceItemRow {
	row := traceItemRow{
		ItemID:         item.ItemID,
		Title:          item.Title,
		State:          item.State,
		Kind:           item.Kind,
		RunCount:       len(iruns),
		UpdatedAtMS:    item.UpdatedAtMS,
		BlockedByCount: len(blockedBy),
		BlocksCount:    blocksCount,
	}
	if st, ok := splits[item.ItemID]; ok {
		row.IsSplitParent = true
		row.SplitChildCount = len(st.Parts)
	}
	if _, ok := partIdx[item.ItemID]; ok {
		row.IsSplitChild = true
	}

	models := make(map[string]*traceModelBreakdown)
	var totalCost, expensiveCost float64
	for _, run := range iruns {
		row.WallMS += runWallMS(run, nowMS)
		if run.StartedAtMS > row.LastRunAtMS {
			row.LastRunAtMS = run.StartedAtMS
		}
		rc := summarizeRunCost(run, usageMap[run.RunID])
		row.Turns += rc.Turns
		row.InputTokens += rc.InputTokens
		row.OutputTokens += rc.OutputTokens
		row.CacheRead += rc.CacheRead
		row.CacheWrite += rc.CacheWrite
		row.TotalTokens += rc.TotalTokens
		totalCost += rc.EstCostUSD
		for name, b := range rc.Models {
			agg, ok := models[name]
			if !ok {
				agg = &traceModelBreakdown{Model: name, Expensive: b.Expensive}
				models[name] = agg
			}
			agg.InputTokens += b.InputTokens
			agg.OutputTokens += b.OutputTokens
			agg.CacheRead += b.CacheRead
			agg.CacheWrite += b.CacheWrite
			agg.TotalTokens += b.TotalTokens
			agg.EstCostUSD += b.EstCostUSD
			agg.Turns += b.Turns
			agg.Runs += b.Runs
			if b.Expensive {
				expensiveCost += b.EstCostUSD
			}
		}
	}
	row.EstCostUSD = roundUSD(totalCost)
	row.ExpensiveCostUSD = roundUSD(expensiveCost)
	if totalCost > 0 {
		row.ExpensiveCostShare = roundPct((expensiveCost / totalCost) * 100.0)
	}
	if denom := row.InputTokens + row.CacheRead; denom > 0 {
		row.CacheHitRate = roundPct((float64(row.CacheRead) / float64(denom)) * 100.0)
	}
	row.Models = finalizeModelBreakdowns(models, totalCost)
	return row
}

// traceItemPayload serves GET /api/v1/trace/items/{id}.
func (s *server) traceItemPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	id := req.PathValue("id")
	items, err := readItems(r)
	if err != nil {
		return nil, unreadable(err)
	}
	itemsByID := make(map[string]storeItem, len(items))
	for _, it := range items {
		itemsByID[it.ItemID] = it
	}
	item, found := itemsByID[id]
	if !found {
		return nil, itemNotFound(id)
	}

	allRuns, err := readUsageRuns(r)
	if err != nil {
		return nil, unreadable(err)
	}
	var iruns []storeRun
	for _, run := range allRuns {
		if run.ItemID == id {
			iruns = append(iruns, run)
		}
	}
	sort.Slice(iruns, func(i, j int) bool {
		if iruns[i].StartedAtMS != iruns[j].StartedAtMS {
			return iruns[i].StartedAtMS < iruns[j].StartedAtMS
		}
		return iruns[i].RunID < iruns[j].RunID
	})

	usageMap, err := readUsageBatch(r, iruns)
	if err != nil {
		return nil, unreadable(err)
	}
	splits, err := readAllSplits(r)
	if err != nil {
		return nil, unreadable(err)
	}
	partIdx := splitPartIndex(splits)
	allEdges, err := readAllEdges(r)
	if err != nil {
		return nil, unreadable(err)
	}

	splitInfo := traceSplitInfo{
		Children:  []traceRelatedItem{},
		BlockedBy: []traceRelatedItem{},
		Blocks:    []traceRelatedItem{},
	}
	if st, ok := splits[id]; ok {
		splitInfo.IsParent = true
		for _, p := range st.Parts {
			cid := splitPartID(id, p.Label)
			rel := traceRelatedItem{ItemID: cid, Title: p.Title, Label: p.Label}
			if child, exists := itemsByID[cid]; exists {
				rel.Title = child.Title
				rel.State = child.State
			}
			splitInfo.Children = append(splitInfo.Children, rel)
		}
	}
	if mem, ok := partIdx[id]; ok {
		splitInfo.IsChild = true
		rel := traceRelatedItem{ItemID: mem.ParentID, Label: mem.Label}
		if parent, exists := itemsByID[mem.ParentID]; exists {
			rel.Title = parent.Title
			rel.State = parent.State
		}
		splitInfo.Parent = &rel
	}
	for _, e := range allEdges[id] {
		rel := traceRelatedItem{ItemID: e.BlockedBy, Kind: e.Kind}
		if target, exists := itemsByID[e.BlockedBy]; exists {
			rel.Title = target.Title
			rel.State = target.State
		}
		splitInfo.BlockedBy = append(splitInfo.BlockedBy, rel)
	}
	for srcID, edges := range allEdges {
		for _, e := range edges {
			if e.BlockedBy == id {
				rel := traceRelatedItem{ItemID: srcID, Kind: e.Kind}
				if src, exists := itemsByID[srcID]; exists {
					rel.Title = src.Title
					rel.State = src.State
				}
				splitInfo.Blocks = append(splitInfo.Blocks, rel)
			}
		}
	}
	sort.Slice(splitInfo.Blocks, func(i, j int) bool { return splitInfo.Blocks[i].ItemID < splitInfo.Blocks[j].ItemID })
	if splitInfo.IsParent || splitInfo.IsChild || len(splitInfo.BlockedBy) > 0 || len(splitInfo.Blocks) > 0 {
		splitInfo.Note = "Multi-item split-graph view is not yet built in v1; click any linked item to inspect its trace and cost individually."
	}

	nowMS := s.clock().UnixMilli()
	itemRow := buildTraceItemRow(item, iruns, usageMap, splits, partIdx, allEdges[id], len(splitInfo.Blocks), nowMS)

	// Seat, model and (seat, model) spend across all runs, in one pass over the runs.
	seatMap := make(map[string]*traceSeatBreakdown)
	modelCells := make(map[string]*spendCell)
	seatModelCells := make(map[string]*spendCell)
	for _, run := range iruns {
		seat := run.Seat
		if seat == "" {
			if run.Node != "" {
				seat = run.Node
			} else {
				seat = "worker"
			}
		}
		sb, ok := seatMap[seat]
		if !ok {
			sb = &traceSeatBreakdown{Seat: seat}
			seatMap[seat] = sb
		}
		rc := summarizeRunCost(run, usageMap[run.RunID])
		wallMS := runWallMS(run, nowMS)
		sb.Runs++
		sb.Turns += rc.Turns
		sb.WallMS += wallMS
		sb.TotalTokens += rc.TotalTokens
		sb.EstCostUSD += rc.EstCostUSD
		for name, b := range rc.Models {
			share := modelWallShare(rc, name)
			addSpendCell(modelCells, "", name, b, float64(wallMS)*share)
			addSpendCell(seatModelCells, seat, name, b, float64(wallMS)*share)
		}
	}
	seatSummary := make([]traceSeatBreakdown, 0, len(seatMap))
	for _, sb := range seatMap {
		cp := *sb
		cp.EstCostUSD = roundUSD(cp.EstCostUSD)
		if itemRow.EstCostUSD > 0 {
			cp.CostShare = roundPct((sb.EstCostUSD / itemRow.EstCostUSD) * 100.0)
		}
		seatSummary = append(seatSummary, cp)
	}
	sort.Slice(seatSummary, func(i, j int) bool {
		if seatSummary[i].EstCostUSD != seatSummary[j].EstCostUSD {
			return seatSummary[i].EstCostUSD > seatSummary[j].EstCostUSD
		}
		return seatSummary[i].Seat < seatSummary[j].Seat
	})
	modelSummary := finalizeSpendRows(modelCells, itemRow)
	seatModelSummary := finalizeSpendRows(seatModelCells, itemRow)

	// Build Execution DAG from item graph attempts + any standalone runs.
	attempts, _ := readItemGraphIn(r, id, "", iruns, nil, s.loopDir())
	dag := s.buildTraceDAG(iruns, attempts, usageMap, itemRow.EstCostUSD, nowMS)

	return precleaned{raw: traceItemDetailResponse{
		Item:             itemRow,
		SplitInfo:        splitInfo,
		ModelSummary:     modelSummary,
		SeatSummary:      seatSummary,
		SeatModelSummary: seatModelSummary,
		DAG:              dag,
	}}, nil
}

func (s *server) buildTraceDAG(
	runs []storeRun,
	attempts []itemGraphAttempt,
	usageMap map[string]runUsage,
	itemTotalCost float64,
	nowMS int64,
) traceDag {
	dag := traceDag{
		Nodes: []traceDagNode{},
		Edges: []traceDagEdge{},
	}
	runsByID := make(map[string]storeRun, len(runs))
	for _, run := range runs {
		runsByID[run.RunID] = run
	}

	makeNode := func(nodeID string, attempt int, stage, kind, seat, fallbackStatus string, run *storeRun) traceDagNode {
		n := traceDagNode{
			ID:      nodeID,
			Attempt: attempt,
			Stage:   stage,
			Kind:    kind,
			Seat:    seat,
			Status:  fallbackStatus,
			Models:  []traceModelBreakdown{},
		}
		if run != nil {
			n.RunID = run.RunID
			n.Backend = run.Backend
			if run.Seat != "" {
				n.Seat = run.Seat
			}
			if run.Node != "" && (n.Stage == "" || n.Stage == "worker") {
				n.Stage = run.Node
			}
			n.Status = singleRunState(*run)
			n.EndCause = run.EndCause
			n.StartedAtMS = run.StartedAtMS
			n.FinishedAtMS = run.FinishedAtMS
			n.WallMS = runWallMS(*run, nowMS)
			rc := summarizeRunCost(*run, usageMap[run.RunID])
			n.Turns = rc.Turns
			n.InputTokens = rc.InputTokens
			n.OutputTokens = rc.OutputTokens
			n.CacheRead = rc.CacheRead
			n.CacheWrite = rc.CacheWrite
			n.TotalTokens = rc.TotalTokens
			n.EstCostUSD = roundUSD(rc.EstCostUSD)
			if itemTotalCost > 0 {
				n.CostShare = roundPct((rc.EstCostUSD / itemTotalCost) * 100.0)
			}
			n.Model = rc.PrimaryModel
			n.Expensive = isExpensiveModel(rc.PrimaryModel)
			n.Models = finalizeModelBreakdowns(rc.Models, rc.EstCostUSD)
			logPath := s.resolveRunLogPath(*run)
			if logPath != "" {
				if info, err := os.Stat(logPath); err == nil && !info.IsDir() && info.Size() > 0 {
					n.LogPresent = true
				}
			}
		}
		if n.Stage == "" {
			if n.Seat != "" {
				n.Stage = n.Seat
			} else {
				n.Stage = "work"
			}
		}
		return n
	}

	// Sort attempts ascending (1, 2, ...) so DAG flows left-to-right chronologically.
	sortedAttempts := append([]itemGraphAttempt(nil), attempts...)
	sort.Slice(sortedAttempts, func(i, j int) bool { return sortedAttempts[i].Attempt < sortedAttempts[j].Attempt })

	usedRuns := make(map[string]bool)
	var prevAttemptLastNodes []string
	edgeSeq := 0
	addEdge := func(src, dst, kind string) {
		if src == "" || dst == "" || src == dst {
			return
		}
		edgeSeq++
		dag.Edges = append(dag.Edges, traceDagEdge{
			ID:     fmt.Sprintf("e-%d", edgeSeq),
			Source: src,
			Target: dst,
			Kind:   kind,
		})
	}

	for _, att := range sortedAttempts {
		byLevel := make(map[int][]string)
		var levels []int
		seenLevel := make(map[int]bool)
		var firstNodes, lastNodes []string

		for _, gn := range att.Nodes {
			if len(gn.Runs) == 0 {
				// Skip unstarted ghost nodes if the attempt actually has runs on other nodes,
				// or include if it's a real recorded stage.
				if gn.State == "not started" && len(runs) > 0 {
					continue
				}
				nid := fmt.Sprintf("a%d-%s", att.Attempt, gn.ID)
				dag.Nodes = append(dag.Nodes, makeNode(nid, att.Attempt, gn.ID, gn.Kind, gn.Seat, gn.State, nil))
				if !seenLevel[gn.Level] {
					seenLevel[gn.Level] = true
					levels = append(levels, gn.Level)
				}
				byLevel[gn.Level] = append(byLevel[gn.Level], nid)
				continue
			}
			var prevRunNode string
			for idx, rid := range gn.Runs {
				run, ok := runsByID[rid]
				if !ok {
					continue
				}
				usedRuns[rid] = true
				nid := rid
				if idx > 0 {
					nid = fmt.Sprintf("%s-a%d-%s", rid, att.Attempt, gn.ID)
				}
				reusedFrom := 0
				if owner := runAttemptFromID(rid); owner > 0 && owner != att.Attempt {
					// A reused run keeps its owning attempt's ID; this attempt gets a distinct node.
					reusedFrom = owner
					nid = fmt.Sprintf("a%d-reused-%s", att.Attempt, rid)
				}
				node := makeNode(nid, att.Attempt, gn.ID, gn.Kind, gn.Seat, gn.State, &run)
				node.ReusedFromAttempt = reusedFrom
				dag.Nodes = append(dag.Nodes, node)
				if prevRunNode != "" {
					addEdge(prevRunNode, nid, "retry")
				} else {
					if !seenLevel[gn.Level] {
						seenLevel[gn.Level] = true
						levels = append(levels, gn.Level)
					}
					byLevel[gn.Level] = append(byLevel[gn.Level], nid)
				}
				prevRunNode = nid
			}
		}

		sort.Ints(levels)
		for i, lvl := range levels {
			if i == 0 {
				firstNodes = byLevel[lvl]
			}
			if i == len(levels)-1 {
				lastNodes = byLevel[lvl]
			}
			if i > 0 {
				prevLvl := levels[i-1]
				for _, src := range byLevel[prevLvl] {
					for _, dst := range byLevel[lvl] {
						addEdge(src, dst, "stage")
					}
				}
			}
		}
		if len(prevAttemptLastNodes) > 0 && len(firstNodes) > 0 {
			for _, src := range prevAttemptLastNodes {
				for _, dst := range firstNodes {
					addEdge(src, dst, "retry")
				}
			}
		}
		if len(lastNodes) > 0 {
			prevAttemptLastNodes = lastNodes
		}
	}

	// Include any runs not placed by itemGraphAttempts so no run is ever invisible.
	var lastExtra string
	if len(prevAttemptLastNodes) > 0 {
		lastExtra = prevAttemptLastNodes[len(prevAttemptLastNodes)-1]
	}
	for _, run := range runs {
		if usedRuns[run.RunID] {
			continue
		}
		stage := run.Node
		if stage == "" {
			stage = run.Seat
		}
		if stage == "" {
			stage = "work"
		}
		kind := "agent"
		if run.Backend == "command" {
			kind = "command"
		}
		attempt := runAttemptFromID(run.RunID)
		if attempt == 0 {
			attempt = 1
		}
		dag.Nodes = append(dag.Nodes, makeNode(run.RunID, attempt, stage, kind, run.Seat, singleRunState(run), &run))
		if lastExtra != "" {
			addEdge(lastExtra, run.RunID, "sequence")
		}
		lastExtra = run.RunID
	}

	return dag
}

// runAttemptPattern matches the attempt segment of a tillr run ID: "-a<N>" at the end or before "-".
var runAttemptPattern = regexp.MustCompile(`-a([0-9]+)(?:-|$)`)

// runAttemptFromID returns the attempt number encoded in a run ID, or 0 when the ID carries none.
func runAttemptFromID(runID string) int {
	m := runAttemptPattern.FindStringSubmatch(runID)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

func (s *server) resolveRunLogPath(run storeRun) string {
	if run.TranscriptPath != "" {
		return run.TranscriptPath
	}
	if s.obs == nil {
		return ""
	}
	return runLogPath(s.obs.laneRoot, run.LaneID, run.RunID)
}

type traceRunTxState struct {
	run   storeRun
	usage runUsage
}

// traceRunRead validates and loads the run row inside ReadTx.
func (s *server) traceRunRead(r *store.Reader, req *http.Request) (any, *apiFailure) {
	runID := req.PathValue("runId")
	run, found, err := readRunOrLiveIn(r, runID, s.loopDir())
	if err != nil {
		return nil, unreadable(err)
	}
	if !found {
		return nil, runNotFound(runID)
	}
	usage, err := readUsage(r, run)
	if err != nil {
		return nil, unreadable(err)
	}
	return &traceRunTxState{run: run, usage: usage}, nil
}

// traceRunPost parses the run's JSONL log outside ReadTx.
func (s *server) traceRunPost(raw any, _ *http.Request) (any, *apiFailure) {
	st := raw.(*traceRunTxState)
	run := st.run
	logPath := s.resolveRunLogPath(run)
	resp := parseTraceRunLog(run, st.usage, logPath, s.root, s.clock().UnixMilli())
	return precleaned{raw: resp}, nil
}

const traceMaxDetailBytes = 16 << 10 // 16 KB per tool result in drill-down payload

func parseTraceRunLog(run storeRun, storeUsage runUsage, logPath, repoRoot string, nowMS int64) traceRunDetailResponse {
	stage := run.Node
	if stage == "" {
		stage = run.Seat
	}
	if stage == "" {
		stage = "work"
	}
	rc := summarizeRunCost(run, storeUsage)
	resp := traceRunDetailResponse{
		RunID:        run.RunID,
		ItemID:       run.ItemID,
		Stage:        stage,
		Seat:         run.Seat,
		Backend:      run.Backend,
		Model:        rc.PrimaryModel,
		Expensive:    isExpensiveModel(rc.PrimaryModel),
		Status:       singleRunState(run),
		StartedAtMS:  run.StartedAtMS,
		FinishedAtMS: run.FinishedAtMS,
		Spans:        []traceSpan{},
		ContextReads: []traceContextRead{},
		Series:       []traceTurnSeriesPoint{},
		Turns:        []traceTurnTranscript{},
	}
	resp.TimeBreakdown.TotalWallMS = runWallMS(run, nowMS)

	if logPath == "" {
		resp.LogStatus = stateAbsent
		resp.LogNote = "No log path is configured for this run."
		populateFallbackSeries(&resp, storeUsage)
		return resp
	}
	f, err := os.Open(logPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			resp.LogStatus = stateAbsent
			resp.LogNote = fmt.Sprintf("Run log not found on disk (%s); it may have been pruned or not written yet.", filepath.Base(logPath))
		} else {
			resp.LogStatus = stateUnreadable
			resp.LogNote = fmt.Sprintf("Run log could not be read: %v", err)
		}
		populateFallbackSeries(&resp, storeUsage)
		return resp
	}
	defer f.Close()

	info, statErr := f.Stat()
	if statErr == nil && info.Size() == 0 {
		resp.LogStatus = stateEmpty
		resp.LogNote = "Run log exists on disk but is empty (0 bytes)."
		populateFallbackSeries(&resp, storeUsage)
		return resp
	}

	resp.LogStatus = statePresent
	parseTraceStream(f, &resp, repoRoot, nowMS)
	if len(resp.Series) == 0 && len(storeUsage.Turns) > 0 {
		populateFallbackSeries(&resp, storeUsage)
	}
	return resp
}

func populateFallbackSeries(resp *traceRunDetailResponse, u runUsage) {
	if len(u.Turns) == 0 {
		return
	}
	var cum float64
	for i, t := range u.Turns {
		model := ""
		if t.Model != nil {
			model = normalizeModelID(*t.Model)
		}
		if model == "" {
			model = resp.Model
		}
		inTok := int64Val(t.Input)
		outTok := int64Val(t.Output)
		crTok := int64Val(t.CacheRead)
		cwTok := int64Val(t.CacheWrite)
		tot := int64Val(t.Tokens)
		if tot == 0 {
			tot = inTok + outTok + crTok + cwTok
		}
		cost, _ := estimateModelCostUSD(model, inTok, outTok, crTok, cwTok)
		cum += cost
		var dur int64
		if t.StartedMS != nil && t.FinishedMS != nil && *t.FinishedMS >= *t.StartedMS {
			dur = int64(*t.FinishedMS - *t.StartedMS)
		}
		resp.Series = append(resp.Series, traceTurnSeriesPoint{
			TurnIndex:         i + 1,
			Model:             model,
			Expensive:         isExpensiveModel(model),
			CacheRead:         crTok,
			FreshInput:        inTok,
			Output:            outTok,
			CacheWrite:        cwTok,
			TotalTokens:       tot,
			TurnCostUSD:       roundUSD(cost),
			CumulativeCostUSD: roundUSD(cum),
			DurationMS:        dur,
		})
	}
}

type piStreamLine struct {
	Type        string          `json:"type"`
	Cwd         string          `json:"cwd"`
	Timestamp   json.RawMessage `json:"timestamp"`
	Message     *piStreamMsg    `json:"message"`
	ToolResults []piStreamMsg   `json:"toolResults"`
}

type piStreamMsg struct {
	Role             string         `json:"role"`
	Model            string         `json:"model"`
	Timestamp        int64          `json:"timestamp"`
	RequestStartedAt int64          `json:"requestStartedAt"`
	DurationMS       int64          `json:"durationMs"`
	ToolCallID       string         `json:"toolCallId"`
	ToolName         string         `json:"toolName"`
	IsError          bool           `json:"isError"`
	Content          logContent     `json:"content"`
	Usage            *piStreamUsage `json:"usage"`
}

type piStreamUsage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cacheRead"`
	CacheWrite  int64 `json:"cacheWrite"`
	TotalTokens int64 `json:"totalTokens"`
	// Snake_case variants for Claude stream-json compatibility.
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

func (u *piStreamUsage) normalized() (inTok, outTok, crTok, cwTok, totTok int64) {
	if u == nil {
		return 0, 0, 0, 0, 0
	}
	inTok = u.Input
	if inTok == 0 {
		inTok = u.InputTokens
	}
	outTok = u.Output
	if outTok == 0 {
		outTok = u.OutputTokens
	}
	crTok = u.CacheRead
	if crTok == 0 {
		crTok = u.CacheReadInputTokens
	}
	cwTok = u.CacheWrite
	if cwTok == 0 {
		cwTok = u.CacheCreationInputTokens
	}
	totTok = u.TotalTokens
	if totTok == 0 {
		totTok = inTok + outTok + crTok + cwTok
	}
	return inTok, outTok, crTok, cwTok, totTok
}

type contextReadAgg struct {
	path        string
	readCount   int
	linesRead   int
	bytesRead   int64
	tools       map[string]bool
	turnIndices map[int]bool
}

func parseTraceStream(r io.Reader, resp *traceRunDetailResponse, repoRoot string, nowMS int64) {
	reader := bufio.NewReaderSize(r, 1<<20)
	var (
		sessionCwd   string
		turnIndex    int
		cumCost      float64
		modelWindows []msInterval
		toolWindows  []msInterval
		firstClockMS int64
		lastClockMS  int64
		// prevEventMS is the end of the last event that handed control to the model: the run
		// start, a user message, or a tool result. Pi stamps each assistant message only once,
		// at its end, so an LLM turn with no request start runs from here to its timestamp.
		prevEventMS         = resp.StartedAtMS
		sawTurnEnd          bool
		pendingAssistantMsg *piStreamMsg
		pendingToolResults  []piStreamMsg
		readAggs            = make(map[string]*contextReadAgg)
		toolByID            = make(map[string]*traceToolCallDetail)
		toolSpanByID        = make(map[string]int) // index in resp.Spans
		toolTurnByID        = make(map[string]int)
	)

	recordClock := func(ms int64) {
		if ms <= 0 {
			return
		}
		if firstClockMS == 0 || ms < firstClockMS {
			firstClockMS = ms
		}
		if ms > lastClockMS {
			lastClockMS = ms
		}
	}

	recordContextRead := func(rawPath, toolName string, turnIdx int, resultText string, limitLines int) {
		p := cleanContextPath(rawPath, sessionCwd, repoRoot)
		if p == "" {
			return
		}
		agg, ok := readAggs[p]
		if !ok {
			agg = &contextReadAgg{
				path:        p,
				tools:       make(map[string]bool),
				turnIndices: make(map[int]bool),
			}
			readAggs[p] = agg
		}
		agg.readCount++
		agg.tools[toolName] = true
		agg.turnIndices[turnIdx] = true
		agg.bytesRead += int64(len(resultText))
		lines := countTextLines(resultText)
		if lines == 0 && limitLines > 0 {
			lines = limitLines
		}
		agg.linesRead += lines
	}

	processToolResult := func(turnIdx int, tr piStreamMsg) {
		if tr.Timestamp > prevEventMS {
			prevEventMS = tr.Timestamp
		}
		resText := tr.Content.Text
		if resText == "" && len(tr.Content.Blocks) > 0 {
			resText = blocksText(tr.Content.Blocks)
		}
		resBytes := len(resText)
		trunc := resBytes > traceMaxDetailBytes
		storedText := truncateUTF8(resText, traceMaxDetailBytes)
		preview := truncateUTF8(strings.ReplaceAll(resText, "\n", " "), 160)

		if tc, ok := toolByID[tr.ToolCallID]; ok {
			tc.Result = storedText
			tc.ResultBytes = resBytes
			tc.Truncated = trunc
			tc.IsError = tr.IsError
			if tr.DurationMS > 0 {
				tc.DurationMS = tr.DurationMS
			}
			// Record context reads once we have the tool result bytes/lines.
			extractContextReads(tc.Name, tc.Arguments, resText, turnIdx, recordContextRead)
		}
		if spanIdx, ok := toolSpanByID[tr.ToolCallID]; ok {
			sp := &resp.Spans[spanIdx]
			sp.IsError = tr.IsError
			sp.ResultPreview = preview
			if tr.Timestamp > 0 {
				recordClock(tr.Timestamp)
				sp.FinishedAtMS = tr.Timestamp
				if tr.DurationMS > 0 {
					sp.DurationMS = tr.DurationMS
					sp.StartedAtMS = tr.Timestamp - tr.DurationMS
				} else if sp.StartedAtMS > 0 && tr.Timestamp >= sp.StartedAtMS {
					sp.DurationMS = tr.Timestamp - sp.StartedAtMS
				}
			} else if tr.DurationMS > 0 {
				sp.DurationMS = tr.DurationMS
				if sp.StartedAtMS > 0 {
					sp.FinishedAtMS = sp.StartedAtMS + tr.DurationMS
				}
			}
			if sp.StartedAtMS > 0 && sp.FinishedAtMS > sp.StartedAtMS {
				toolWindows = append(toolWindows, msInterval{start: sp.StartedAtMS, end: sp.FinishedAtMS})
			}
		}
	}

	processAssistantTurn := func(msg *piStreamMsg, toolResults []piStreamMsg) {
		turnIndex++
		model := normalizeModelID(msg.Model)
		if model == "" {
			model = resp.Model
		}
		if resp.Model == "" && model != "" {
			resp.Model = model
			resp.Expensive = isExpensiveModel(model)
		}
		inTok, outTok, crTok, cwTok, totTok := msg.Usage.normalized()
		turnCost, _ := estimateModelCostUSD(model, inTok, outTok, crTok, cwTok)
		cumCost += turnCost

		endMS := msg.Timestamp
		startMS := msg.RequestStartedAt
		durMS := msg.DurationMS
		if startMS > 0 && durMS > 0 {
			// Pi stamps message.timestamp at message_start (~a few ms after requestStartedAt),
			// while durationMs records the full LLM request duration from requestStartedAt.
			endMS = startMS + durMS
		} else if startMS == 0 && endMS > 0 && durMS > 0 {
			if prevEventMS > 0 && endMS-durMS < prevEventMS {
				startMS = endMS
				endMS = startMS + durMS
			} else {
				startMS = endMS - durMS
			}
		} else if startMS == 0 && durMS == 0 && prevEventMS > 0 && endMS >= prevEventMS {
			startMS = prevEventMS
		}
		if durMS == 0 && startMS > 0 && endMS > startMS {
			durMS = endMS - startMS
		}
		if startMS == 0 && endMS > 0 {
			startMS = endMS
		}
		if endMS == 0 && startMS > 0 && durMS > 0 {
			endMS = startMS + durMS
		}
		recordClock(startMS)
		recordClock(endMS)
		if startMS > 0 && endMS > startMS {
			modelWindows = append(modelWindows, msInterval{start: startMS, end: endMS})
		}

		turnSpanID := fmt.Sprintf("turn-%d", turnIndex)
		resp.Spans = append(resp.Spans, traceSpan{
			ID:           turnSpanID,
			TurnIndex:    turnIndex,
			Kind:         "llm_turn",
			Name:         fmt.Sprintf("Turn %d", turnIndex),
			Label:        fmt.Sprintf("Turn %d · %s", turnIndex, model),
			Model:        model,
			Expensive:    isExpensiveModel(model),
			StartedAtMS:  startMS,
			FinishedAtMS: endMS,
			DurationMS:   durMS,
			EstCostUSD:   roundUSD(turnCost),
			InputTokens:  inTok,
			OutputTokens: outTok,
			CacheRead:    crTok,
		})

		var thinkingParts, textParts []string
		var toolCalls []traceToolCallDetail
		if msg.Content.Text != "" {
			textParts = append(textParts, msg.Content.Text)
		}
		for _, blk := range msg.Content.Blocks {
			switch blk.Type {
			case "thinking":
				if blk.Thinking != "" {
					thinkingParts = append(thinkingParts, blk.Thinking)
				}
			case "text":
				if blk.Text != "" {
					textParts = append(textParts, blk.Text)
				}
			case "toolCall", "tool_use":
				rawArgs := blk.Arguments
				if len(rawArgs) == 0 {
					rawArgs = blk.Input
				}
				argsStr := strings.TrimSpace(string(rawArgs))
				callID := blk.ID
				if callID == "" {
					callID = fmt.Sprintf("tc-%d-%d", turnIndex, len(toolCalls)+1)
				}
				toolCalls = append(toolCalls, traceToolCallDetail{
					ID:        callID,
					Name:      blk.Name,
					Arguments: truncateUTF8(argsStr, traceMaxDetailBytes),
				})
				tcStart := endMS
				if tcStart == 0 {
					tcStart = startMS
				}
				spanIdx := len(resp.Spans)
				resp.Spans = append(resp.Spans, traceSpan{
					ID:          "tool-" + callID,
					ParentID:    turnSpanID,
					TurnIndex:   turnIndex,
					Kind:        "tool_call",
					Name:        blk.Name,
					Label:       toolSpanLabel(blk.Name, argsStr),
					StartedAtMS: tcStart,
					ArgsPreview: truncateUTF8(argsStr, 160),
				})
				toolSpanByID[callID] = spanIdx
				toolTurnByID[callID] = turnIndex
			}
		}

		turnTranscript := traceTurnTranscript{
			TurnIndex:    turnIndex,
			Model:        model,
			Expensive:    isExpensiveModel(model),
			StartedAtMS:  startMS,
			FinishedAtMS: endMS,
			DurationMS:   durMS,
			EstCostUSD:   roundUSD(turnCost),
			InputTokens:  inTok,
			OutputTokens: outTok,
			CacheRead:    crTok,
			CacheWrite:   cwTok,
			Thinking:     truncateUTF8(strings.Join(thinkingParts, "\n\n"), traceMaxDetailBytes),
			Text:         truncateUTF8(strings.Join(textParts, "\n\n"), traceMaxDetailBytes),
			ToolCalls:    toolCalls,
		}
		if turnTranscript.ToolCalls == nil {
			turnTranscript.ToolCalls = []traceToolCallDetail{}
		}
		resp.Turns = append(resp.Turns, turnTranscript)
		// Point toolByID at the stored slice elements inside resp.Turns.
		stored := &resp.Turns[len(resp.Turns)-1]
		for i := range stored.ToolCalls {
			toolByID[stored.ToolCalls[i].ID] = &stored.ToolCalls[i]
		}

		resp.Series = append(resp.Series, traceTurnSeriesPoint{
			TurnIndex:         turnIndex,
			Model:             model,
			Expensive:         isExpensiveModel(model),
			CacheRead:         crTok,
			FreshInput:        inTok,
			Output:            outTok,
			CacheWrite:        cwTok,
			TotalTokens:       totTok,
			TurnCostUSD:       roundUSD(turnCost),
			CumulativeCostUSD: roundUSD(cumCost),
			DurationMS:        durMS,
		})

		for _, tr := range toolResults {
			processToolResult(turnIndex, tr)
		}
		if endMS > prevEventMS {
			prevEventMS = endMS
		}
	}

	flushPendingAssistant := func() {
		if pendingAssistantMsg != nil {
			processAssistantTurn(pendingAssistantMsg, pendingToolResults)
			pendingAssistantMsg = nil
			pendingToolResults = nil
		}
	}

	for {
		line, err := readBoundedLine(reader, liveSpendMaxLine)
		if len(line) > 0 {
			var ev piStreamLine
			if json.Unmarshal(line, &ev) == nil {
				switch ev.Type {
				case "session":
					if ev.Cwd != "" {
						sessionCwd = ev.Cwd
					}
				case "turn_end":
					sawTurnEnd = true
					pendingAssistantMsg = nil
					pendingToolResults = nil
					if ev.Message != nil {
						processAssistantTurn(ev.Message, ev.ToolResults)
					}
				case "assistant":
					// Claude stream-json assistant turn
					flushPendingAssistant()
					if ev.Message != nil {
						processAssistantTurn(ev.Message, nil)
					}
				case "user":
					// Claude stream-json tool_result blocks
					if ev.Message != nil {
						for _, blk := range ev.Message.Content.Blocks {
							if blk.Type == "tool_result" && blk.ToolUseID != "" {
								tIdx := toolTurnByID[blk.ToolUseID]
								tr := piStreamMsg{
									Role:       "toolResult",
									ToolCallID: blk.ToolUseID,
									IsError:    blk.IsError,
									Timestamp:  ev.Message.Timestamp,
									Content:    logContent{Text: strings.Trim(string(blk.Result), `"`)},
								}
								processToolResult(tIdx, tr)
							}
						}
					}
				case "message_end", "message":
					// Pi session JSONL without turn_end, or a streaming turn interrupted before turn_end:
					// buffer the assistant message until either turn_end supersedes it or the next
					// assistant message / EOF flushes it, preventing duplicate Turn 1 entries.
					if ev.Message != nil {
						if ev.Message.Role == "toolResult" && ev.Message.ToolCallID != "" {
							if pendingAssistantMsg != nil {
								pendingToolResults = append(pendingToolResults, *ev.Message)
							} else if tc, ok := toolByID[ev.Message.ToolCallID]; ok && tc.ResultBytes == 0 && tc.Result == "" {
								processToolResult(toolTurnByID[ev.Message.ToolCallID], *ev.Message)
							}
						} else if ev.Message.Role == "assistant" {
							if !sawTurnEnd || ev.Type == "message_end" {
								flushPendingAssistant()
								msgCopy := *ev.Message
								pendingAssistantMsg = &msgCopy
							}
						} else if ev.Message.Role == "user" && ev.Message.Timestamp > prevEventMS {
							prevEventMS = ev.Message.Timestamp
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	flushPendingAssistant()

	// Capture any read/rg/bash calls whose tool result was never received (e.g. interrupted run).
	for _, t := range resp.Turns {
		for _, tc := range t.ToolCalls {
			if tc.ResultBytes == 0 && tc.Result == "" {
				extractContextReads(tc.Name, tc.Arguments, "", t.TurnIndex, recordContextRead)
			}
		}
	}

	// Compute time offsets & time breakdown.
	originMS := resp.StartedAtMS
	if originMS <= 0 || (firstClockMS > 0 && firstClockMS < originMS) {
		originMS = firstClockMS
	}
	endMS := resp.FinishedAtMS
	if endMS <= 0 {
		endMS = lastClockMS
	}
	if endMS <= 0 && originMS > 0 {
		endMS = nowMS
	}
	if resp.TimeBreakdown.TotalWallMS == 0 && originMS > 0 && endMS > originMS {
		resp.TimeBreakdown.TotalWallMS = endMS - originMS
	}

	mergedModel := mergeIntervals(modelWindows)
	mergedTool := mergeIntervals(toolWindows)
	modelMS := sumIntervals(mergedModel)
	toolMS := sumIntervals(mergedTool)
	// Fallback if timestamps were missing but DurationMS was present on spans.
	if modelMS == 0 {
		for _, sp := range resp.Spans {
			if sp.Kind == "llm_turn" {
				modelMS += sp.DurationMS
			}
		}
	}
	if toolMS == 0 {
		for _, sp := range resp.Spans {
			if sp.Kind == "tool_call" {
				toolMS += sp.DurationMS
			}
		}
	}
	if resp.TimeBreakdown.TotalWallMS < modelMS+toolMS && resp.TimeBreakdown.TotalWallMS == 0 {
		resp.TimeBreakdown.TotalWallMS = modelMS + toolMS
	}
	overheadMS := resp.TimeBreakdown.TotalWallMS - modelMS - toolMS
	if overheadMS < 0 {
		overheadMS = 0
	}
	resp.TimeBreakdown.ModelThinkMS = modelMS
	resp.TimeBreakdown.ToolWaitMS = toolMS
	resp.TimeBreakdown.OverheadMS = overheadMS

	// Compute offset_ms and highlight slowest spans (top 3 longest or >= 20% of wall time).
	var maxDur int64
	for i := range resp.Spans {
		if originMS > 0 && resp.Spans[i].StartedAtMS >= originMS {
			resp.Spans[i].OffsetMS = resp.Spans[i].StartedAtMS - originMS
		}
		if resp.Spans[i].DurationMS > maxDur {
			maxDur = resp.Spans[i].DurationMS
		}
	}
	if maxDur > 0 {
		threshold := maxDur / 2
		if threshold < 1000 {
			threshold = maxDur
		}
		for i := range resp.Spans {
			if resp.Spans[i].DurationMS >= threshold && resp.Spans[i].DurationMS > 0 {
				resp.Spans[i].IsSlowest = true
			}
		}
	}

	// Build sorted Context Read Manifest with on-disk file sizes.
	reads := make([]traceContextRead, 0, len(readAggs))
	for _, agg := range readAggs {
		tools := make([]string, 0, len(agg.tools))
		for t := range agg.tools {
			tools = append(tools, t)
		}
		sort.Strings(tools)
		turns := make([]int, 0, len(agg.turnIndices))
		for ti := range agg.turnIndices {
			turns = append(turns, ti)
		}
		sort.Ints(turns)

		entry := traceContextRead{
			Path:        agg.path,
			ReadCount:   agg.readCount,
			LinesRead:   agg.linesRead,
			BytesRead:   agg.bytesRead,
			Tools:       tools,
			TurnIndices: turns,
		}
		if sz, ok := statContextFile(agg.path, sessionCwd, repoRoot); ok {
			entry.FileExists = true
			entry.FileSizeBytes = &sz
			if sz > 0 {
				pct := roundPct((float64(agg.bytesRead) / float64(sz)) * 100.0)
				entry.PctOfFile = &pct
			}
		}
		reads = append(reads, entry)
	}
	sort.Slice(reads, func(i, j int) bool {
		if reads[i].BytesRead != reads[j].BytesRead {
			return reads[i].BytesRead > reads[j].BytesRead
		}
		if reads[i].ReadCount != reads[j].ReadCount {
			return reads[i].ReadCount > reads[j].ReadCount
		}
		return reads[i].Path < reads[j].Path
	})
	resp.ContextReads = reads
}

func toolSpanLabel(name, argsStr string) string {
	var m map[string]any
	if json.Unmarshal([]byte(argsStr), &m) == nil {
		for _, k := range []string{"path", "file_path", "command", "pattern"} {
			if v, ok := m[k].(string); ok && v != "" {
				short := v
				if len(short) > 64 {
					short = short[:61] + "..."
				}
				return fmt.Sprintf("%s: %s", name, short)
			}
		}
	}
	return name
}

func extractContextReads(
	toolName, argsStr, resultText string,
	turnIdx int,
	record func(rawPath, toolName string, turnIdx int, resultText string, limitLines int),
) {
	lower := strings.ToLower(toolName)
	var m map[string]any
	_ = json.Unmarshal([]byte(argsStr), &m)

	switch lower {
	case "read", "view_file":
		p := firstString(m, "path", "file_path")
		lim := firstInt(m, "limit")
		if p != "" {
			record(p, "read", turnIdx, resultText, lim)
		}
	case "rg", "grep", "grep_search":
		p := firstString(m, "path", "file_path")
		if p != "" {
			record(p, lower, turnIdx, resultText, 0)
		}
	case "bash", "shell":
		cmd := firstString(m, "command")
		if cmd == "" {
			return
		}
		for _, p := range extractBashReadPaths(cmd) {
			record(p, "bash", turnIdx, resultText, 0)
		}
	}
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok && v > 0 {
			return int(v)
		}
	}
	return 0
}

var bashReadCmds = map[string]bool{
	"cat": true, "head": true, "tail": true, "sed": true,
	"awk": true, "nl": true, "rg": true, "grep": true,
	"less": true, "more": true,
}

func extractBashReadPaths(cmd string) []string {
	var paths []string
	seen := make(map[string]bool)
	for _, seg := range shellSegmentSplit.Split(cmd, -1) {
		fields := strings.Fields(strings.TrimSpace(seg))
		if len(fields) < 2 {
			continue
		}
		bin := filepath.Base(fields[0])
		if !bashReadCmds[bin] {
			continue
		}
		skipNext := false
		startIdx := 1
		// For rg/grep/sed/awk, the first non-flag argument is usually the pattern/script.
		needsPattern := bin == "rg" || bin == "grep" || bin == "sed" || bin == "awk"
		patternSeen := false
		for i := startIdx; i < len(fields); i++ {
			tok := strings.Trim(fields[i], `"'`)
			if skipNext {
				skipNext = false
				continue
			}
			if tok == "" || strings.HasPrefix(tok, ">") || strings.HasPrefix(tok, "<") || strings.HasPrefix(tok, "2>") {
				break
			}
			if strings.HasPrefix(tok, "-") {
				// Flags that take a separate argument.
				if tok == "-n" || tok == "-c" || tok == "-e" || tok == "-f" || tok == "-g" || tok == "-A" || tok == "-B" || tok == "-C" || tok == "-m" {
					skipNext = true
				}
				continue
			}
			if needsPattern && !patternSeen {
				patternSeen = true
				continue
			}
			if looksLikeFilePath(tok) && !seen[tok] {
				seen[tok] = true
				paths = append(paths, tok)
			}
		}
	}
	return paths
}

func looksLikeFilePath(tok string) bool {
	if tok == "." || tok == ".." || tok == "-" || strings.HasPrefix(tok, "$") {
		return false
	}
	return strings.Contains(tok, "/") || strings.Contains(tok, ".")
}

func cleanContextPath(raw, sessionCwd, repoRoot string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	if filepath.IsAbs(p) {
		for _, base := range []string{repoRoot, sessionCwd} {
			if base != "" {
				absBase, err := filepath.Abs(base)
				if err == nil {
					if rel, err := filepath.Rel(absBase, p); err == nil && !strings.HasPrefix(rel, "..") {
						return filepath.ToSlash(rel)
					}
				}
			}
		}
	}
	return filepath.ToSlash(p)
}

func statContextFile(cleanPath, sessionCwd, repoRoot string) (int64, bool) {
	candidates := []string{cleanPath}
	if !filepath.IsAbs(cleanPath) {
		if repoRoot != "" {
			candidates = append(candidates, filepath.Join(repoRoot, cleanPath))
		}
		if sessionCwd != "" {
			candidates = append(candidates, filepath.Join(sessionCwd, cleanPath))
		}
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return info.Size(), true
		}
	}
	return 0, false
}

func countTextLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}

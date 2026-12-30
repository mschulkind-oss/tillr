package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/mschulkind-oss/tillr/store"
)

// These read-only payloads mirror the adapter's measurements, not its prices.
type modelUsage struct {
	Backend    string  `json:"backend"`
	Model      *string `json:"model"`
	Tokens     *int64  `json:"tokens,omitempty"`
	Input      *int64  `json:"input,omitempty"`
	Output     *int64  `json:"output,omitempty"`
	CacheRead  *int64  `json:"cache_read,omitempty"`
	CacheWrite *int64  `json:"cache_write,omitempty"`
}
type turnUsage struct {
	modelUsage
	ID            string   `json:"id"`
	StartedMS     *float64 `json:"started_at_ms,omitempty"`
	FinishedMS    *float64 `json:"finished_at_ms,omitempty"`
	FirstOutputMS *float64 `json:"first_output_ms,omitempty"`
	OutputTPS     *float64 `json:"output_tokens_per_second,omitempty"`
}
type runUsage struct {
	Backend       string       `json:"backend"`
	SpendStatus   string       `json:"spend_status,omitempty"`
	Tokens        *int64       `json:"tokens"`
	Models        []modelUsage `json:"models"`
	Turns         []turnUsage  `json:"turns"`
	FirstOutputMS *float64     `json:"first_output_ms,omitempty"`
	OutputTPS     *float64     `json:"output_tokens_per_second,omitempty"`
}
type usageSum struct {
	Tokens             *int64       `json:"tokens"`
	CostUSD            *float64     `json:"cost_usd"`
	CostUnrecordedRuns int          `json:"cost_unrecorded_runs"`
	Models             []modelUsage `json:"models"`
	UnrecordedRuns     int          `json:"unrecorded_runs"`
	LowerBound         bool         `json:"lower_bound"`
}

func readUsage(r *store.Reader, run storeRun) (runUsage, error) {
	out := runUsage{Backend: run.Backend, Tokens: run.UsageTokens, Models: []modelUsage{}, Turns: []turnUsage{}}
	var body []byte
	var rows *sql.Rows
	var err error
	if run.EventSeq > 0 {
		// Old fixtures may have an event_seq naming another event or none at all.
		rows, err = r.Query(`SELECT payload FROM events WHERE seq=? AND kind='run.finish'`, run.EventSeq)
	} else if run.RunID != "" {
		rows, err = r.Query(`SELECT payload FROM events WHERE object_type='run' AND object_id=? AND kind='run.finish' ORDER BY seq DESC LIMIT 1`, run.RunID)
	}
	if err != nil {
		return out, err
	}
	if rows != nil {
		if rows.Next() {
			err = rows.Scan(&body)
		}
		closeErr := rows.Close()
		if err != nil {
			return out, err
		}
		if closeErr != nil {
			return out, closeErr
		}
		if len(body) > 0 {
			var finish struct {
				SpendStatus string `json:"spend_status"`
				Usage       *struct {
					Details *runUsage `json:"details"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(body, &finish); err != nil {
				return out, fmt.Errorf("reading run %s usage: %w", run.RunID, err)
			}
			out.SpendStatus = finish.SpendStatus
			if finish.Usage != nil && finish.Usage.Details != nil {
				d := finish.Usage.Details
				out.Models, out.Turns, out.FirstOutputMS, out.OutputTPS = d.Models, d.Turns, d.FirstOutputMS, d.OutputTPS
			}
		}
	}
	for i := range out.Models {
		out.Models[i].Backend = run.Backend
		if len(out.Models) == 1 && out.Models[i].Tokens == nil {
			out.Models[i].Tokens = out.Tokens
		}
	}
	for i := range out.Turns {
		out.Turns[i].Backend = run.Backend
	}
	if len(out.Models) == 0 && run.UsageTokens != nil {
		// Historical aggregate tokens have no known kinds or wire model.
		out.Models = append(out.Models, modelUsage{Backend: run.Backend, Tokens: run.UsageTokens})
	}
	return out, nil
}

// Allocated runs with no terminal row are unrecorded, not free. Include them
// even after a lease is lost: absence of a finish is exactly a missing measurement.
func readUsageRuns(r *store.Reader) ([]storeRun, error) {
	runs, err := readRuns(r)
	if err != nil {
		return nil, err
	}
	allocated, err := readAllocations(r)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, run := range runs {
		known[run.RunID] = true
	}
	for id, a := range allocated {
		if !known[id] {
			runs = append(runs, storeRun{RunID: id, ItemID: a.ItemID, LaneID: a.LaneID, Backend: a.Backend, Seat: a.Seat, Workflow: a.Workflow, Node: a.Node, StartedAtMS: a.StartedAtMS})
		}
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].RunID < runs[j].RunID })
	return runs, nil
}

func usageClock(v *float64) *int64 {
	if v == nil {
		return nil
	}
	n := int64(*v)
	return &n
}
func usageInRange(ms int64, p performanceRange) bool {
	if (p.FromMS != nil || p.ToMS != nil) && ms <= 0 {
		return false
	}
	return (p.FromMS == nil || ms >= *p.FromMS) && (p.ToMS == nil || ms < *p.ToMS)
}

func addToken(a, b *int64) *int64 {
	if b == nil {
		return a
	}
	v := *b
	if a != nil {
		v += *a
	}
	return &v
}
func readSpendNotApplicable(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT DISTINCT object_id FROM events WHERE kind='run.finish' AND object_type='run' AND json_extract(payload, '$.spend_status') = 'not-applicable'`)
	if isMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// readSpendNotApplicableFor scopes the spend_status='not-applicable' lookup to runs
// that actually have nil CostUSD, using primary-key seq lookups or idx_events_object_kind_seq
// instead of scanning every historical run.finish payload.
func readSpendNotApplicableFor(r *store.Reader, runs []storeRun) (map[string]bool, error) {
	out := map[string]bool{}
	var seqs []int64
	var runIDs []string
	seenSeq := map[int64]bool{}
	seenID := map[string]bool{}
	for _, run := range runs {
		if run.CostUSD != nil {
			continue
		}
		if run.EventSeq > 0 {
			if !seenSeq[run.EventSeq] {
				seenSeq[run.EventSeq] = true
				seqs = append(seqs, run.EventSeq)
			}
		} else if run.RunID != "" && !seenID[run.RunID] {
			seenID[run.RunID] = true
			runIDs = append(runIDs, run.RunID)
		}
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
		rows, err := r.Query(
			`SELECT object_id FROM events WHERE seq IN (`+sqlPlaceholders(len(batch))+`) AND kind='run.finish' AND object_type='run' AND json_extract(payload, '$.spend_status') = 'not-applicable'`,
			args...,
		)
		if isMissingTable(err) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	for start := 0; start < len(runIDs); start += chunk {
		end := start + chunk
		if end > len(runIDs) {
			end = len(runIDs)
		}
		batch := runIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := r.Query(
			`SELECT DISTINCT object_id FROM events WHERE object_id IN (`+sqlPlaceholders(len(batch))+`) AND kind='run.finish' AND object_type='run' AND json_extract(payload, '$.spend_status') = 'not-applicable'`,
			args...,
		)
		if isMissingTable(err) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func sumUsage(r *store.Reader, runs []storeRun) (usageSum, error) {
	out := usageSum{Models: []modelUsage{}}
	groups := map[string][]modelUsage{}
	for _, run := range runs {
		u, err := readUsage(r, run)
		if err != nil {
			return out, err
		}
		if u.Tokens == nil {
			if u.SpendStatus != "not-applicable" {
				out.UnrecordedRuns++
			}
		} else {
			out.Tokens = addToken(out.Tokens, u.Tokens)
		}
		if run.CostUSD != nil {
			if out.CostUSD == nil {
				out.CostUSD = new(float64)
			}
			*out.CostUSD += *run.CostUSD
		} else if u.SpendStatus != "not-applicable" && run.Backend != "command" {
			out.CostUnrecordedRuns++
		}
		for _, m := range u.Models {
			name := ""
			if m.Model != nil {
				name = *m.Model
			}
			key := m.Backend + "\x00" + name
			groups[key] = append(groups[key], m)
		}
	}
	keys := []string{}
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		ms := groups[key]
		m := modelUsage{Backend: ms[0].Backend, Model: ms[0].Model}
		fields := []struct {
			get  func(modelUsage) *int64
			dest **int64
		}{
			{func(m modelUsage) *int64 { return m.Tokens }, &m.Tokens},
			{func(m modelUsage) *int64 { return m.Input }, &m.Input},
			{func(m modelUsage) *int64 { return m.Output }, &m.Output},
			{func(m modelUsage) *int64 { return m.CacheRead }, &m.CacheRead},
			{func(m modelUsage) *int64 { return m.CacheWrite }, &m.CacheWrite},
		}
		for _, f := range fields {
			complete := true
			for _, part := range ms {
				n := f.get(part)
				if n == nil {
					complete = false
					break
				}
				*f.dest = addToken(*f.dest, n)
			}
			if !complete {
				*f.dest = nil
			}
		}
		out.Models = append(out.Models, m)
	}
	out.LowerBound = out.UnrecordedRuns > 0
	return out, nil
}

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// shimLogName is the file the lane shims append to, beside proc-exec.jsonl.
const shimLogName = "shim-refusals.jsonl"

// ShimRecord is one `shim.refusal` or `shim.bypass` line of shim-refusals.jsonl.
type ShimRecord struct {
	Kind   string   `json:"kind"`
	TS     float64  `json:"ts"`
	RunID  string   `json:"run_id"`
	LaneID string   `json:"lane_id"`
	ItemID string   `json:"item_id"`
	Tool   string   `json:"tool"`
	Rule   string   `json:"rule"`
	Reason string   `json:"reason,omitempty"`
	Cwd    string   `json:"cwd,omitempty"`
	Argv   []string `json:"argv,omitempty"`
	Target string   `json:"target,omitempty"`
}

// readShimLog parses one shim-refusals.jsonl; a missing file or a bad line yields nothing.
func readShimLog(path string) (refusals, bypasses []ShimRecord) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec ShimRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		switch rec.Kind {
		case "shim.refusal":
			refusals = append(refusals, rec)
		case "shim.bypass":
			bypasses = append(bypasses, rec)
		}
	}
	return refusals, bypasses
}

// runShimRecords reads the shim log from the first of dirs that has one, filling run_id when absent.
func runShimRecords(runID string, dirs []string) (refusals, bypasses []ShimRecord) {
	for _, d := range dirs {
		p := filepath.Join(d, shimLogName)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		refusals, bypasses = readShimLog(p)
		break
	}
	for i := range refusals {
		if refusals[i].RunID == "" {
			refusals[i].RunID = runID
		}
	}
	for i := range bypasses {
		if bypasses[i].RunID == "" {
			bypasses[i].RunID = runID
		}
	}
	if refusals == nil {
		refusals = []ShimRecord{}
	}
	if bypasses == nil {
		bypasses = []ShimRecord{}
	}
	return refusals, bypasses
}

// RefusalGroup is the count of one (tool, rule) across the runs read.
type RefusalGroup struct {
	Tool  string   `json:"tool"`
	Rule  string   `json:"rule"`
	Count int      `json:"count"`
	Runs  []string `json:"runs"`
	Lanes []string `json:"lanes"`
	Items []string `json:"items"`
}

// RefusalsReport is what `tillr-trace refusals` answers.
type RefusalsReport struct {
	RunsScanned int            `json:"runs_scanned"`
	Refusals    []RefusalGroup `json:"refusals"`
	Bypasses    []ShimRecord   `json:"bypasses"`
}

func addUniq(s []string, v string) []string {
	if v == "" {
		return s
	}
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// qRefusals scans <loopDir>/run-*/shim-refusals.jsonl, newest runs first, up to limit runs (0 = all).
func qRefusals(loopDir string, limit int) RefusalsReport {
	matches, _ := filepath.Glob(filepath.Join(loopDir, "run-*", shimLogName))
	type entry struct {
		path string
		mod  int64
	}
	var entries []entry
	for _, m := range matches {
		var mod int64
		if info, err := os.Stat(m); err == nil {
			mod = info.ModTime().UnixNano()
		}
		entries = append(entries, entry{m, mod})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].mod != entries[j].mod {
			return entries[i].mod > entries[j].mod
		}
		return entries[i].path > entries[j].path
	})
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	report := RefusalsReport{Refusals: []RefusalGroup{}, Bypasses: []ShimRecord{}}
	groups := map[string]*RefusalGroup{}
	for _, e := range entries {
		runID := filepath.Base(filepath.Dir(e.path))
		report.RunsScanned++
		refs, byps := readShimLog(e.path)
		for _, r := range refs {
			if r.RunID == "" {
				r.RunID = runID
			}
			key := r.Tool + "\x00" + r.Rule
			g := groups[key]
			if g == nil {
				g = &RefusalGroup{Tool: r.Tool, Rule: r.Rule, Runs: []string{}, Lanes: []string{}, Items: []string{}}
				groups[key] = g
			}
			g.Count++
			g.Runs = addUniq(g.Runs, r.RunID)
			g.Lanes = addUniq(g.Lanes, r.LaneID)
			g.Items = addUniq(g.Items, r.ItemID)
		}
		for _, b := range byps {
			if b.RunID == "" {
				b.RunID = runID
			}
			report.Bypasses = append(report.Bypasses, b)
		}
	}
	for _, g := range groups {
		sort.Strings(g.Runs)
		sort.Strings(g.Lanes)
		sort.Strings(g.Items)
		report.Refusals = append(report.Refusals, *g)
	}
	sort.Slice(report.Refusals, func(i, j int) bool {
		a, b := report.Refusals[i], report.Refusals[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Tool != b.Tool {
			return a.Tool < b.Tool
		}
		return a.Rule < b.Rule
	})
	sort.SliceStable(report.Bypasses, func(i, j int) bool { return report.Bypasses[i].TS < report.Bypasses[j].TS })
	return report
}

func renderRefusals(r RefusalsReport) string {
	lines := []string{fmt.Sprintf("refusals: %d run(s) with a shim log", r.RunsScanned)}
	if len(r.Refusals) == 0 {
		lines = append(lines, "  no shim.refusal recorded")
	} else {
		lines = append(lines, fmt.Sprintf("  %-12s %-24s %5s %5s  %s", "tool", "rule", "count", "runs", "lanes / items"))
		for _, g := range r.Refusals {
			lines = append(lines, fmt.Sprintf("  %-12s %-24s %5d %5d  %s / %s",
				g.Tool, g.Rule, g.Count, len(g.Runs), strings.Join(g.Lanes, ","), strings.Join(g.Items, ",")))
		}
	}
	lines = append(lines, fmt.Sprintf("bypasses: %d", len(r.Bypasses)))
	for _, b := range r.Bypasses {
		lines = append(lines, fmt.Sprintf("  %s %s/%s lane=%s item=%s — %s", b.RunID, b.Tool, b.Rule, b.LaneID, b.ItemID, b.Reason))
	}
	return strings.Join(lines, "\n")
}

func renderShimLines(refusals, bypasses []ShimRecord) []string {
	var lines []string
	if len(refusals) > 0 {
		counts := map[string]int{}
		var keys []string
		for _, r := range refusals {
			k := r.Tool + "/" + r.Rule
			if counts[k] == 0 {
				keys = append(keys, k)
			}
			counts[k]++
		}
		sort.Strings(keys)
		lines = append(lines, "  shim refusals:")
		for _, k := range keys {
			lines = append(lines, fmt.Sprintf("    %-32s x%d", k, counts[k]))
		}
	}
	if len(bypasses) > 0 {
		lines = append(lines, "  shim bypasses:")
		for _, b := range bypasses {
			lines = append(lines, fmt.Sprintf("    %s/%s — %s", b.Tool, b.Rule, b.Reason))
		}
	}
	return lines
}

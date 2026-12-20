package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

// cutoffPlannerAsk is the planner call the cutoff split is read from. The live path is
// askPlannerAt; a test replaces it with a fake planner and records the calls it receives.
var cutoffPlannerAsk = askPlannerAt

// cutoffActive is the one test for a milestone cutoff being active: the status face and the
// waiting --history face both read the split only while it holds.
func cutoffActive(rm heavy.CutoffState) bool {
	return rm.Cutoff != nil && rm.Cutoff.Rank != ""
}

// historyCutoffSplit reads the cutoff split for `waiting --history`. The rows still come from
// recorded decisions. Only while a milestone cutoff is active is the planner asked; without one it
// makes no planner call and returns neither a split nor a fault. A split the planner cannot give
// is returned as a fault reason, so the face prints it rather than dropping it silently.
func historyCutoffSplit(ctx context.Context, storePath string, ask func() (json.RawMessage, []waitingRow, error)) (*cutoffSplit, string) {
	rm, err := heavy.ReadCutoff(ctx, storePath)
	if err != nil || !cutoffActive(rm) {
		return nil, ""
	}
	return cutoffSplitFrom(ask)
}

// cutoffSplitFrom reads the split from one planner ask. It returns the split, or the reason it
// could not be read: the planner error, or an answer with no above_cutoff.
func cutoffSplitFrom(ask func() (json.RawMessage, []waitingRow, error)) (*cutoffSplit, string) {
	raw, _, err := ask()
	if err != nil {
		return nil, err.Error()
	}
	split := cutoffSplitOf(raw)
	if split == nil {
		return nil, "planner answer has no above_cutoff"
	}
	return split, ""
}

// writeCutoffSplitText prints the split line and, when stuck holds remain above the cutoff, the
// banner. When the split could not be read it prints the unavailable line with its reason. With
// neither a split nor a fault (no active cutoff) it prints nothing.
func writeCutoffSplitText(w io.Writer, split *cutoffSplit, fault string) error {
	if split == nil {
		if fault == "" {
			return nil
		}
		_, err := fmt.Fprintf(w, "Cutoff split unavailable: %s\n", fault)
		return err
	}
	if _, err := fmt.Fprintln(w, split.line()); err != nil {
		return err
	}
	if banner := split.banner(); banner != "" {
		_, err := fmt.Fprintln(w, banner)
		return err
	}
	return nil
}

// cutoffAbove is the above-cutoff half of a planner summary's split.
type cutoffAbove struct {
	Running      int      `json:"running"`
	Ready        int      `json:"ready"`
	StuckHeld    int      `json:"stuck_held"`
	Blocked      int      `json:"blocked"`
	StuckHeldIDs []string `json:"stuck_held_ids,omitempty"`
}

// cutoffBelow is the below-cutoff half of a planner summary's split.
type cutoffBelow struct {
	Held int `json:"held"`
}

// cutoffSplit is the split a planner `why --json` summary carries while a milestone cutoff is active.
// Banner is the Cutoff NOT reached line, set only while stuck holds remain above the cutoff.
type cutoffSplit struct {
	AboveCutoff *cutoffAbove `json:"above_cutoff"`
	BelowCutoff *cutoffBelow `json:"below_cutoff"`
	Banner      string       `json:"banner,omitempty"`
}

// stuckBanner is the Cutoff NOT reached line for n stuck holds, or "" when none remain above.
// It matches the planner's cutoffsplit.AboveCounts.Banner text, used when an older planner's
// summary omits cutoff_banner.
func stuckBanner(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("Cutoff NOT reached: %d items stuck in holds above cutoff", n)
}

// cutoffSplitOf reads summary.above_cutoff and summary.below_cutoff from a planner `why --json`
// answer. It is nil when no milestone cutoff is active (the keys are absent) or on a malformed answer.
func cutoffSplitOf(raw json.RawMessage) *cutoffSplit {
	var answer struct {
		Summary struct {
			AboveCutoff  *cutoffAbove `json:"above_cutoff"`
			BelowCutoff  *cutoffBelow `json:"below_cutoff"`
			CutoffBanner string       `json:"cutoff_banner"`
		} `json:"summary"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Summary.AboveCutoff == nil {
		return nil
	}
	split := &cutoffSplit{AboveCutoff: answer.Summary.AboveCutoff, BelowCutoff: answer.Summary.BelowCutoff}
	if split.BelowCutoff == nil {
		split.BelowCutoff = &cutoffBelow{}
	}
	split.Banner = answer.Summary.CutoffBanner
	if split.AboveCutoff.StuckHeld == 0 {
		split.Banner = ""
	} else if split.Banner == "" {
		split.Banner = stuckBanner(split.AboveCutoff.StuckHeld)
	}
	return split
}

// aboveCutoffStuckHeld reads summary.above_cutoff.stuck_held from a planner `why --json`
// answer. It is 0 when no milestone cutoff is active or on a malformed answer.
func aboveCutoffStuckHeld(raw json.RawMessage) int {
	if split := cutoffSplitOf(raw); split != nil {
		return split.AboveCutoff.StuckHeld
	}
	return 0
}

// line names the split for the text faces: above-cutoff and below-cutoff counts.
func (c *cutoffSplit) line() string {
	a := c.AboveCutoff
	return fmt.Sprintf("Cutoff split: above cutoff [running %d, ready %d, stuck %d, blocked %d]; below cutoff [held %d]", a.Running, a.Ready, a.StuckHeld, a.Blocked, c.BelowCutoff.Held)
}

// banner is the Cutoff NOT reached line, or "" when no stuck holds remain above the cutoff.
func (c *cutoffSplit) banner() string {
	if c.AboveCutoff.StuckHeld == 0 {
		return ""
	}
	if c.Banner != "" {
		return c.Banner
	}
	return stuckBanner(c.AboveCutoff.StuckHeld)
}

// waitingCutoffEnvelope is the `waiting --json` answer while a milestone cutoff is active: the
// waiting rows plus the above- and below-cutoff split, or the reason the split is unavailable.
type waitingCutoffEnvelope struct {
	CutoffSplit      *cutoffSplit `json:"cutoff_split"`
	CutoffSplitFault string       `json:"cutoff_split_fault,omitempty"`
	Rows             []waitingRow `json:"rows"`
}

// encodeWaitingJSON writes the `waiting --json` answer: the bare row array without a cutoff, or
// the cutoff envelope while a cutoff is active, carrying the split or the fault.
func encodeWaitingJSON(w io.Writer, split *cutoffSplit, fault string, rows []waitingRow) error {
	if split == nil && fault == "" {
		return json.NewEncoder(w).Encode(rows)
	}
	return json.NewEncoder(w).Encode(waitingCutoffEnvelope{CutoffSplit: split, CutoffSplitFault: fault, Rows: rows})
}

package main

import (
	"encoding/json"
	"fmt"
	"io"
)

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

// cutoffSplit is the split a planner `why --json` summary carries while a release cutoff is active.
type cutoffSplit struct {
	AboveCutoff *cutoffAbove `json:"above_cutoff"`
	BelowCutoff *cutoffBelow `json:"below_cutoff"`
}

// cutoffSplitOf reads summary.above_cutoff and summary.below_cutoff from a planner `why --json`
// answer. It is nil when no release cutoff is active (the keys are absent) or on a malformed answer.
func cutoffSplitOf(raw json.RawMessage) *cutoffSplit {
	var answer struct {
		Summary cutoffSplit `json:"summary"`
	}
	if json.Unmarshal(raw, &answer) != nil || answer.Summary.AboveCutoff == nil {
		return nil
	}
	if answer.Summary.BelowCutoff == nil {
		answer.Summary.BelowCutoff = &cutoffBelow{}
	}
	return &answer.Summary
}

// aboveCutoffStuckHeld reads summary.above_cutoff.stuck_held from a planner `why --json`
// answer. It is 0 when no release cutoff is active or on a malformed answer.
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
	return fmt.Sprintf("Cutoff NOT reached: %d items stuck in holds above cutoff", c.AboveCutoff.StuckHeld)
}

// waitingCutoffEnvelope is the `waiting --json` answer while a release cutoff is active: the
// waiting rows plus the above- and below-cutoff split. Without a cutoff the answer stays a bare
// row array, so only callers of an active cutoff see the object.
type waitingCutoffEnvelope struct {
	CutoffSplit *cutoffSplit `json:"cutoff_split"`
	Rows        []waitingRow `json:"rows"`
}

// encodeWaitingJSON writes the `waiting --json` answer: the bare row array without a cutoff, or
// the cutoff envelope with the split while a cutoff is active.
func encodeWaitingJSON(w io.Writer, split *cutoffSplit, rows []waitingRow) error {
	if split == nil {
		return json.NewEncoder(w).Encode(rows)
	}
	return json.NewEncoder(w).Encode(waitingCutoffEnvelope{CutoffSplit: split, Rows: rows})
}

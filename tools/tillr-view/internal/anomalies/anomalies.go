// Package anomalies detects operational anomalies deterministically from
// read-only tillr state snapshots for Tier 1 Pulse headlines and Tier 2 deep links.
//
// This is a leaf package under tools/tillr-view/internal/ and must not import
// github.com/mschulkind-oss/tillr-view or sibling internal/* packages.
package anomalies

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
)

// Default thresholds for deterministic anomaly detection.
const (
	DefaultLongRunningFixerThreshold = 30 * time.Minute
	DefaultWheelSpinningAttempts     = 3
	DefaultRetryLoopCount            = 5
	DefaultPriorityInversionPasses   = 2
)

// Class identifies one of the five supported anomaly categories.
type Class string

const (
	ClassLongRunningFixer  Class = "long_running_fixer"
	ClassWheelSpinning     Class = "wheel_spinning"
	ClassRetryLoop         Class = "retry_loop"
	ClassPriorityInversion Class = "priority_inversion"
	ClassUnmappedHold      Class = "unmapped_hold"
)

// TargetKind identifies the Tier 2 destination kind for an anomaly deep link.
type TargetKind string

const (
	TargetItem TargetKind = "item"
	TargetRun  TargetKind = "run"
)

// Config configures anomaly detection thresholds. Zero or negative fields use
// the package defaults.
type Config struct {
	LongRunningFixerThreshold time.Duration
	WheelSpinningAttempts     int
	RetryLoopCount            int
	PriorityInversionPasses   int
}

// DefaultConfig returns the default anomaly detection thresholds.
func DefaultConfig() Config {
	return Config{
		LongRunningFixerThreshold: DefaultLongRunningFixerThreshold,
		WheelSpinningAttempts:     DefaultWheelSpinningAttempts,
		RetryLoopCount:            DefaultRetryLoopCount,
		PriorityInversionPasses:   DefaultPriorityInversionPasses,
	}
}

func (c Config) withDefaults() Config {
	d := DefaultConfig()
	if c.LongRunningFixerThreshold <= 0 {
		c.LongRunningFixerThreshold = d.LongRunningFixerThreshold
	}
	if c.WheelSpinningAttempts <= 0 {
		c.WheelSpinningAttempts = d.WheelSpinningAttempts
	}
	if c.RetryLoopCount <= 0 {
		c.RetryLoopCount = d.RetryLoopCount
	}
	if c.PriorityInversionPasses <= 0 {
		c.PriorityInversionPasses = d.PriorityInversionPasses
	}
	return c
}

// ActiveRun describes an active worker run for long-running fixer detection.
type ActiveRun struct {
	RunID     string
	ItemID    string
	ItemTitle string
	IsFixer   bool
	StartedAt time.Time
}

// Attempt describes one historical attempt on an item, ordered oldest to newest.
type Attempt struct {
	RunID   string
	Outcome string // e.g. "failed", "aborted", "passed", "landed"
	BaseSHA string
	Reason  string
	IsRetry bool
}

// ItemRecord summarizes an item's open state and attempt history.
type ItemRecord struct {
	ItemID          string
	ItemTitle       string
	Open            bool
	FailedOrAborted int
	Attempts        []Attempt
}

// PriorityItem describes an item's priority rank in a planning snapshot.
// Smaller Priority values represent higher priority (e.g., 1 is higher than 2).
type PriorityItem struct {
	ItemID    string
	ItemTitle string
	Priority  int
}

// PassSnapshot records which items were active and which were ready (not blocked
// or fenced) during one scheduling evaluation, ordered oldest to newest.
type PassSnapshot struct {
	PassID      string
	ActiveItems []PriorityItem
	ReadyItems  []PriorityItem
}

// RecordedHold describes a hold reason recorded for an item.
type RecordedHold struct {
	ItemID    string
	ItemTitle string
	Reason    string
}

// Input holds the snapshot data evaluated by Detect.
type Input struct {
	Now           time.Time
	ActiveRuns    []ActiveRun
	Items         []ItemRecord
	PassSnapshots []PassSnapshot
	RecordedHolds []RecordedHold
}

// Anomaly is a deterministic, plain-English anomaly row with a direct deep link
// to its Tier 2 item or run forensic page.
type Anomaly struct {
	Class      Class      `json:"class"`
	Severity   string     `json:"severity"`
	Headline   string     `json:"headline"`
	Detail     string     `json:"detail,omitempty"`
	ItemID     string     `json:"item_id,omitempty"`
	ItemTitle  string     `json:"item_title,omitempty"`
	RunID      string     `json:"run_id,omitempty"`
	TargetKind TargetKind `json:"target_kind"`
	TargetID   string     `json:"target_id"`
	DeepLink   string     `json:"deep_link"`
	RawReason  string     `json:"raw_reason,omitempty"`
}

// Detect evaluates all five anomaly classes deterministically and returns them
// sorted in a stable order.
func Detect(cfg Config, in Input) []Anomaly {
	cfg = cfg.withDefaults()
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}

	var out []Anomaly
	out = append(out, detectLongRunningFixers(cfg, now, in.ActiveRuns)...)
	out = append(out, detectWheelSpinning(cfg, in.Items)...)
	out = append(out, detectRetryLoops(cfg, in.Items)...)
	out = append(out, detectPriorityInversions(cfg, in.PassSnapshots)...)
	out = append(out, detectUnmappedHolds(in.RecordedHolds)...)

	sort.Slice(out, func(i, j int) bool {
		ci, cj := classRank(out[i].Class), classRank(out[j].Class)
		if ci != cj {
			return ci < cj
		}
		if out[i].ItemID != out[j].ItemID {
			return out[i].ItemID < out[j].ItemID
		}
		if out[i].RunID != out[j].RunID {
			return out[i].RunID < out[j].RunID
		}
		if out[i].RawReason != out[j].RawReason {
			return out[i].RawReason < out[j].RawReason
		}
		return out[i].Headline < out[j].Headline
	})
	return out
}

func classRank(c Class) int {
	switch c {
	case ClassUnmappedHold:
		return 0
	case ClassLongRunningFixer:
		return 1
	case ClassRetryLoop:
		return 2
	case ClassWheelSpinning:
		return 3
	case ClassPriorityInversion:
		return 4
	default:
		return 5
	}
}

func detectLongRunningFixers(cfg Config, now time.Time, runs []ActiveRun) []Anomaly {
	var out []Anomaly
	for _, r := range runs {
		if !isFixerRun(r) || r.StartedAt.IsZero() {
			continue
		}
		elapsed := now.Sub(r.StartedAt)
		if elapsed <= cfg.LongRunningFixerThreshold {
			continue
		}
		targetKind, targetID, deepLink := runOrItemTarget(r.RunID, r.ItemID)
		label := displayLabel(r.ItemTitle, r.ItemID, r.RunID)
		out = append(out, Anomaly{
			Class:      ClassLongRunningFixer,
			Severity:   "warning",
			Headline:   fmt.Sprintf("Fixer %s has been running for %s", label, formatDurationMinutes(elapsed)),
			Detail:     fmt.Sprintf("Exceeded %s wall-time threshold", formatDurationMinutes(cfg.LongRunningFixerThreshold)),
			ItemID:     r.ItemID,
			ItemTitle:  r.ItemTitle,
			RunID:      r.RunID,
			TargetKind: targetKind,
			TargetID:   targetID,
			DeepLink:   deepLink,
		})
	}
	return out
}

func isFixerRun(r ActiveRun) bool {
	if r.IsFixer {
		return true
	}
	return strings.HasPrefix(r.ItemID, "fixer-") ||
		strings.HasPrefix(r.RunID, "fixer-") ||
		strings.HasPrefix(r.RunID, "run-fixer-")
}

func detectWheelSpinning(cfg Config, items []ItemRecord) []Anomaly {
	var out []Anomaly
	for _, it := range items {
		if !it.Open {
			continue
		}
		failed := countFailedOrAborted(it)
		if failed < cfg.WheelSpinningAttempts {
			continue
		}
		label := displayLabel(it.ItemTitle, it.ItemID, "")
		out = append(out, Anomaly{
			Class:      ClassWheelSpinning,
			Severity:   "warning",
			Headline:   fmt.Sprintf("%s has %d failed attempts", label, failed),
			Detail:     "Open work item is repeatedly failing or aborting",
			ItemID:     it.ItemID,
			ItemTitle:  it.ItemTitle,
			TargetKind: TargetItem,
			TargetID:   it.ItemID,
			DeepLink:   itemDeepLink(it.ItemID),
		})
	}
	return out
}

func countFailedOrAborted(it ItemRecord) int {
	counted := 0
	for _, a := range it.Attempts {
		switch strings.ToLower(strings.TrimSpace(a.Outcome)) {
		case "failed", "aborted":
			counted++
		}
	}
	if it.FailedOrAborted > counted {
		return it.FailedOrAborted
	}
	return counted
}

func detectRetryLoops(cfg Config, items []ItemRecord) []Anomaly {
	var out []Anomaly
	for _, it := range items {
		streak, last := trailingRetryStreak(it.Attempts)
		if streak < cfg.RetryLoopCount {
			continue
		}
		label := displayLabel(it.ItemTitle, it.ItemID, last.RunID)
		phrase := holdrules.For(last.Reason).HumanPhrase
		if phrase == "" {
			phrase = "the same hold condition"
		}
		out = append(out, Anomaly{
			Class:      ClassRetryLoop,
			Severity:   "critical",
			Headline:   fmt.Sprintf("%s retried %d times in a row for the same cause", label, streak),
			Detail:     phrase,
			ItemID:     it.ItemID,
			ItemTitle:  it.ItemTitle,
			RunID:      last.RunID,
			TargetKind: TargetItem,
			TargetID:   it.ItemID,
			DeepLink:   itemDeepLink(it.ItemID),
			RawReason:  last.Reason,
		})
	}
	return out
}

func trailingRetryStreak(attempts []Attempt) (int, Attempt) {
	if len(attempts) == 0 {
		return 0, Attempt{}
	}
	last := attempts[len(attempts)-1]
	if !last.IsRetry {
		return 0, Attempt{}
	}
	streak := 0
	for i := len(attempts) - 1; i >= 0; i-- {
		a := attempts[i]
		if !a.IsRetry || a.BaseSHA != last.BaseSHA || a.Reason != last.Reason {
			break
		}
		streak++
	}
	return streak, last
}

func detectPriorityInversions(cfg Config, snapshots []PassSnapshot) []Anomaly {
	if len(snapshots) < cfg.PriorityInversionPasses {
		return nil
	}
	latest := snapshots[len(snapshots)-1]
	if len(latest.ActiveItems) == 0 || len(latest.ReadyItems) == 0 {
		return nil
	}

	var out []Anomaly
	for _, active := range latest.ActiveItems {
		highestReady, hasHigher := highestPriorityReady(latest.ReadyItems, active.Priority)
		if !hasHigher {
			continue
		}
		streak := 0
		for i := len(snapshots) - 1; i >= 0; i-- {
			if !snapshotHasInversionFor(snapshots[i], active.ItemID) {
				break
			}
			streak++
		}
		if streak < cfg.PriorityInversionPasses {
			continue
		}
		activeLabel := displayLabel(active.ItemTitle, active.ItemID, "")
		readyLabel := displayLabel(highestReady.ItemTitle, highestReady.ItemID, "")
		out = append(out, Anomaly{
			Class:      ClassPriorityInversion,
			Severity:   "warning",
			Headline:   fmt.Sprintf("Lower-priority %s is running while %s is ready", activeLabel, readyLabel),
			Detail:     fmt.Sprintf("Observed across %d consecutive scheduling cycles", streak),
			ItemID:     active.ItemID,
			ItemTitle:  active.ItemTitle,
			TargetKind: TargetItem,
			TargetID:   active.ItemID,
			DeepLink:   itemDeepLink(active.ItemID),
		})
	}
	return out
}

func highestPriorityReady(ready []PriorityItem, activePriority int) (PriorityItem, bool) {
	var best PriorityItem
	found := false
	for _, r := range ready {
		if r.Priority < activePriority {
			if !found || r.Priority < best.Priority || (r.Priority == best.Priority && r.ItemID < best.ItemID) {
				best = r
				found = true
			}
		}
	}
	return best, found
}

func snapshotHasInversionFor(snap PassSnapshot, activeItemID string) bool {
	for _, a := range snap.ActiveItems {
		if a.ItemID == activeItemID {
			_, hasHigher := highestPriorityReady(snap.ReadyItems, a.Priority)
			return hasHigher
		}
	}
	return false
}

func detectUnmappedHolds(holds []RecordedHold) []Anomaly {
	var out []Anomaly
	seen := make(map[string]bool)
	for _, h := range holds {
		reason := strings.TrimSpace(h.Reason)
		if reason == "" {
			continue
		}
		if holdrules.For(reason) != holdrules.Unknown {
			continue
		}
		key := h.ItemID + "\x00" + reason
		if seen[key] {
			continue
		}
		seen[key] = true
		label := displayLabel(h.ItemTitle, h.ItemID, "")
		out = append(out, Anomaly{
			Class:      ClassUnmappedHold,
			Severity:   "critical",
			Headline:   fmt.Sprintf("%s is held for an unrecognized reason", label),
			Detail:     "Recorded hold reason is missing from the hold rules table",
			ItemID:     h.ItemID,
			ItemTitle:  h.ItemTitle,
			TargetKind: TargetItem,
			TargetID:   h.ItemID,
			DeepLink:   itemDeepLink(h.ItemID),
			RawReason:  reason,
		})
	}
	return out
}

func runOrItemTarget(runID, itemID string) (TargetKind, string, string) {
	if runID != "" {
		return TargetRun, runID, "/run/" + runID
	}
	return TargetItem, itemID, itemDeepLink(itemID)
}

func itemDeepLink(itemID string) string {
	if itemID == "" {
		return ""
	}
	return "/item/" + itemID
}

func displayLabel(title, itemID, runID string) string {
	if t := strings.TrimSpace(title); t != "" {
		return t
	}
	if itemID != "" {
		return itemID
	}
	if runID != "" {
		return runID
	}
	return "unnamed work"
}

func formatDurationMinutes(d time.Duration) string {
	totalMins := int(d / time.Minute)
	if totalMins < 60 {
		return fmt.Sprintf("%dm", totalMins)
	}
	hours := totalMins / 60
	mins := totalMins % 60
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}

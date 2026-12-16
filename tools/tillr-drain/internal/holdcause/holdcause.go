package holdcause

import (
	"regexp"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// Kind is the event recorded once per post-run hold decision, keyed by the item.
const Kind = "drain.hold-cause"

// MaxErrorLen bounds a normalized error so a long log never becomes a row.
const MaxErrorLen = 400

func init() {
	if err := event.Register(Kind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// Statement is one hold's cause statement.
type Statement struct {
	// DecisionID names the hold decision the statement belongs to.
	DecisionID string `json:"decision_id,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
	// Reason is the post-run hold reason.
	Reason string `json:"reason"`
	// RunID is the held run. It is context only: the normalized error never carries it.
	RunID string `json:"run_id,omitempty"`
	// Stage is the stage that failed: fence, no-op, land, gate, run, run-link or report.
	Stage string `json:"stage"`
	// Error is the failure's message with run ids, lane and worktree paths, timestamps
	// and temporary directories removed.
	Error string `json:"error"`
	// Inputs are the RunInputs the loop recorded in drain.inputs when it dispatched RunID,
	// never a reading taken at hold time. Nil when the run recorded none.
	Inputs *runhistory.RunInputs `json:"inputs,omitempty"`
}

var stages = map[string]string{
	drainmodel.ReasonBoundaryScopeEscape: "fence",
	drainmodel.ReasonCandidateNoOp:       "no-op",
	drainmodel.ReasonGateFailed:          "gate",
	drainmodel.ReasonRunUnjudged:         "run",
	drainmodel.ReasonRunLinkMissing:      "run-link",
	drainmodel.ReasonReportMissing:       "report",
}

// Stage answers the stage a post-run hold reason fails at, and whether the reason is one
// of the seven post-run holds. A reason may carry a ": detail" suffix.
func Stage(reason string) (string, bool) {
	base, _, _ := strings.Cut(reason, ":")
	s, ok := stages[base]
	return s, ok
}

var (
	runIDPattern   = regexp.MustCompile(`\brun-[A-Za-z0-9][A-Za-z0-9._-]*`)
	lanePathRegexp = regexp.MustCompile(`\S*/lanes/[^\s/'"]+(/[^\s'"]*)?`)
	worktreeRegexp = regexp.MustCompile(`\S*/worktree(/[^\s'"]*)?`)
	scratchRegexp  = regexp.MustCompile(`\S*/(scratch|artifacts)(/[^\s'"]*)?`)
	spaceRegexp    = regexp.MustCompile(`\s+`)
)

// Normalize strips from text what differs between two runs that fail the same way in
// different lanes at different times: run ids (including the given one), lane paths,
// worktree paths, timestamps and temporary directories. It answers one line.
func Normalize(text, runID string) string {
	text = runhistory.NormalizeEvidence(text, runID)
	text = lanePathRegexp.ReplaceAllString(text, "<lane>")
	text = worktreeRegexp.ReplaceAllString(text, "<worktree>")
	text = scratchRegexp.ReplaceAllString(text, "<tmp>")
	text = runIDPattern.ReplaceAllString(text, "<run>")
	text = strings.TrimSpace(spaceRegexp.ReplaceAllString(text, " "))
	if len(text) > MaxErrorLen {
		text = text[:MaxErrorLen]
	}
	return text
}

// Build assembles the statement from the run's own records.
func Build(reason, itemID, runID, rawError string, inputs *runhistory.RunInputs) *Statement {
	stage, ok := Stage(reason)
	if !ok {
		return nil
	}
	base, _, _ := strings.Cut(reason, ":")
	return &Statement{ItemID: itemID, Reason: base, RunID: runID, Stage: stage, Error: Normalize(rawError, runID), Inputs: inputs}
}

// Record appends the statement for decisionID.
func Record(tx *store.Tx, decisionID string, s Statement, at time.Time) error {
	s.DecisionID = decisionID
	return runhistory.AppendEffectOn(tx, Kind, "item", s.ItemID, s, at)
}

// Facts are what the planner read about the held run: the refusal's own record when it
// has one, the failing gate checks, and the run row's ending.
type Facts struct {
	Detail        string
	CheckIDs      []string
	ConflictPaths []string
	// RunEnding describes a run that recorded no refusal ("exited, normal-exit").
	RunEnding string
	// HoldReason is the full hold reason, whose ": detail" suffix is the error of a
	// run-link-missing hold.
	HoldReason string
}

// RawError is the unnormalized message of the hold, from the first fact that names one.
func RawError(reason string, f Facts) string {
	var parts []string
	if len(f.CheckIDs) > 0 {
		parts = append(parts, "failing checks: "+strings.Join(f.CheckIDs, ", "))
	}
	if f.Detail != "" {
		parts = append(parts, f.Detail)
	}
	if len(f.ConflictPaths) > 0 {
		parts = append(parts, "conflicts: "+strings.Join(f.ConflictPaths, ", "))
	}
	if len(parts) == 0 {
		if _, detail, ok := strings.Cut(f.HoldReason, ": "); ok {
			parts = append(parts, detail)
		}
	}
	if len(parts) == 0 && f.RunEnding != "" {
		parts = append(parts, "run ended without a judged candidate: "+f.RunEnding)
	}
	if len(parts) == 0 {
		parts = append(parts, "no error recorded for "+reason)
	}
	return strings.Join(parts, "; ")
}

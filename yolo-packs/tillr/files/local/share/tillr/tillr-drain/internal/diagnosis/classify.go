package diagnosis

import "strings"

// ClassificationTier identifies which test (T1-T4) or unknown outcome matched
// a failed run.
type ClassificationTier string

const (
	TierT1LiteralCause    ClassificationTier = "T1"
	TierT2Repetition      ClassificationTier = "T2"
	TierT3FleetRecurrence ClassificationTier = "T3"
	TierT4Verdict         ClassificationTier = "T4"
	TierUnknown           ClassificationTier = "unknown"
)

// Action is the routing decision produced by the T1-T4 classifier.
type Action string

const (
	ActionDiagnose       Action = "diagnose"
	ActionFleetDiagnose  Action = "fleet-diagnose"
	ActionVerdictRefusal Action = "verdict-refusal"
	ActionReturnToWorker Action = "return-to-worker"
)

// FleetRecurrenceThreshold is the minimum number of distinct items sharing a
// fingerprint in the current drain run that trips T3.
const FleetRecurrenceThreshold = 3

// LiteralCauseRule is one row in the T1 quoted literal-cause table, quoting a
// real child log substring and naming the component that emitted it.
type LiteralCauseRule struct {
	Category  string
	Literal   string
	Component string
}

// DefaultLiteralCauseTable holds the quoted literal-cause rows for T1.
// Every row quotes a real child log message and names its emitting component.
var DefaultLiteralCauseTable = []LiteralCauseRule{
	{
		Category:  "model-resolution",
		Literal:   "muse: unknown model profile",
		Component: "tools/tillr/fakes/cli_muse.go",
	},
	{
		Category:  "authentication",
		Literal:   "HOME is not set, so the session's credential directory under $HOME/.config/yolo-agent-env cannot be located.",
		Component: "tools/tillr-run/backends/pi/pi-harness.sh",
	},
	{
		Category:  "authentication",
		Literal:   "pi builds root not set: TILLR_PI_BUILDS_DIR is unset",
		Component: "tools/tillr-run/backends/pi/pi-harness.sh",
	},
	{
		Category:  "authentication",
		Literal:   "agent directories root not set: TILLR_PI_AGENT_DIRS_DIR is unset",
		Component: "tools/tillr-run/pihelper/build_agent_dir.go",
	},
	{
		Category:  "authentication",
		Literal:   "agent directory not set:",
		Component: "tools/tillr-run/pihelper/build_agent_dir.go",
	},
	{
		Category:  "missing-binary",
		Literal:   "executable file not found",
		Component: "os/exec",
	},
	{
		Category:  "permission",
		Literal:   ": permission denied",
		Component: "os",
	},
	{
		Category:  "full-disk",
		Literal:   "no space left on device",
		Component: "syscall/ENOSPC",
	},
}

// PriorFailure records a previous failure observation on the same item.
type PriorFailure struct {
	Fingerprint string
	InputsHash  string
}

// ClassifyInput carries all observations needed to run the ordered T1-T4
// classifier for a single failed run.
type ClassifyInput struct {
	ItemID             string
	Stage              string
	ErrorLines         []string
	InputsHash         string
	Fingerprint        string
	CandidateProduced  bool
	GateOrJudgeRefused bool
	PriorItemFailures  []PriorFailure
	FleetItemIDs       []string
	LiteralTable       []LiteralCauseRule
}

// ClassifyResult is the ordered T1-T4 classification outcome.
type ClassifyResult struct {
	Tier              ClassificationTier
	Action            Action
	Fingerprint       string
	ChargeItem        bool
	SuspendInputsHash bool
	MatchedLiteral    *LiteralCauseRule
	FleetItemCount    int
}

// MatchLiteralCause checks errorLines against the quoted literal-cause table.
func MatchLiteralCause(errorLines []string, table []LiteralCauseRule) (LiteralCauseRule, bool) {
	if len(table) == 0 {
		table = DefaultLiteralCauseTable
	}
	for _, line := range errorLines {
		for _, rule := range table {
			if rule.Literal != "" && strings.Contains(line, rule.Literal) {
				return rule, true
			}
		}
	}
	return LiteralCauseRule{}, false
}

// Classify evaluates T1 through T4 in strict order. An unknown first failure
// returns to its own session per D-JL10 without re-running as a test, and a
// changed inputs_hash alone re-runs nothing.
func Classify(in ClassifyInput) ClassifyResult {
	fp := in.Fingerprint
	if fp == "" {
		fp = Fingerprint(in.Stage, in.ErrorLines)
	}

	// T1: Literal cause table (charges the item nothing).
	if rule, ok := MatchLiteralCause(in.ErrorLines, in.LiteralTable); ok {
		matched := rule
		return ClassifyResult{
			Tier:           TierT1LiteralCause,
			Action:         ActionDiagnose,
			Fingerprint:    fp,
			ChargeItem:     false,
			MatchedLiteral: &matched,
		}
	}

	// T2: Repetition on the same item under unchanged inputs_hash.
	for _, prior := range in.PriorItemFailures {
		if prior.Fingerprint == fp && prior.InputsHash == in.InputsHash {
			return ClassifyResult{
				Tier:        TierT2Repetition,
				Action:      ActionDiagnose,
				Fingerprint: fp,
				ChargeItem:  true,
			}
		}
	}

	// T3: Fleet recurrence (>= 3 distinct items in the current drain run).
	fleetItems := make(map[string]struct{}, len(in.FleetItemIDs)+1)
	for _, id := range in.FleetItemIDs {
		if id = strings.TrimSpace(id); id != "" {
			fleetItems[id] = struct{}{}
		}
	}
	if id := strings.TrimSpace(in.ItemID); id != "" {
		fleetItems[id] = struct{}{}
	}
	if len(fleetItems) >= FleetRecurrenceThreshold {
		return ClassifyResult{
			Tier:              TierT3FleetRecurrence,
			Action:            ActionFleetDiagnose,
			Fingerprint:       fp,
			ChargeItem:        true,
			SuspendInputsHash: true,
			FleetItemCount:    len(fleetItems),
		}
	}

	// T4: Judged verdict passthrough.
	if in.CandidateProduced && in.GateOrJudgeRefused {
		return ClassifyResult{
			Tier:        TierT4Verdict,
			Action:      ActionVerdictRefusal,
			Fingerprint: fp,
			ChargeItem:  true,
		}
	}

	// Unknown first failure: return to its own session per D-JL10.
	return ClassifyResult{
		Tier:        TierUnknown,
		Action:      ActionReturnToWorker,
		Fingerprint: fp,
		ChargeItem:  true,
	}
}

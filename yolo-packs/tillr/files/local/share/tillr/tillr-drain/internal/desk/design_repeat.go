package desk

import (
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
)

const (
	// DesignCauseMissingActor is the ending of a design run that committed nothing and
	// named no next actor, whether its report ended blocked (reportedBlock) or the run was
	// refused as a no-op.
	DesignCauseMissingActor = "missing-actor"
	// DesignCauseBlockRemoved is the ending of a design run whose commit removed or
	// renamed the item's block.
	DesignCauseBlockRemoved = "block-removed"
	// DesignCauseAnswerContradiction is the cause of a design-unanswered record written when
	// a conflict answer's check found a contradiction.
	DesignCauseAnswerContradiction = "answer-contradiction"
	// ContradictionCycleCeiling is the number of consecutive answer-contradiction cycles of
	// one conflict after which the loop stops dispatching the design seat again and routes
	// the conflict to the whale (or the owner when no whale is active), whether or not the
	// contradictions repeat. A cycle is one answer run followed by a check run.
	ContradictionCycleCeiling = 4
	// DesignProducer is the producer every design-seat ending is recorded under.
	DesignProducer = "design"
)

// DesignEndingFacts are what one design run's ending says, as the repeat rule reads it.
type DesignEndingFacts struct {
	Step           string
	Evidence       string
	Checks         []runhistory.EndingCheck
	ConflictID     string
	Block          string
	RunID          string
	Contradictions []conflictcheck.Contradiction
}

// DesignEndingKey answers a design run's ending's cause and evidence key.
func DesignEndingKey(e DesignEndingFacts) (string, string) {
	switch e.Step {
	case DesignCauseMissingActor, runhistory.RefusalNoOp:
		// Not normalizeEvidence: the block revision is a digest, which it strips.
		return DesignCauseMissingActor, DesignCauseMissingActor + ":conflict=" + e.ConflictID + ",block=" + e.Block
	case DesignCauseBlockRemoved:
		return DesignCauseBlockRemoved, DesignCauseBlockRemoved + ":conflict=" + e.ConflictID + ",block=" + e.Block
	case runhistory.RefusalGate:
		if e.Evidence != "" {
			return runhistory.RefusalGate, e.Evidence
		}
		if len(e.Checks) == 0 {
			return runhistory.RefusalGate, ""
		}
		return runhistory.RefusalGate, runhistory.EndingKey(runhistory.RefusalGate, e.Checks, "", e.RunID)
	case runhistory.RefusalFence, runhistory.RefusalLand:
		return e.Step, e.Evidence
	case DesignCauseAnswerContradiction:
		if len(e.Contradictions) > 0 {
			return DesignCauseAnswerContradiction, conflictcheck.ContradictionKey(e.Contradictions)
		}
		return DesignCauseAnswerContradiction, e.Evidence
	}
	return "", ""
}

// DesignRepeatOf answers the earlier design run whose ending latest repeats, among the
// item's recorded design endings.
func DesignRepeatOf(marks []DesignUnanswered, latest DesignUnanswered) (string, bool) {
	chain := make([]runhistory.ChainEnding, 0, len(marks))
	for _, m := range marks {
		chain = append(chain, runhistory.ChainEnding{RunID: m.RunID, Producer: DesignProducer, Cause: m.Cause, Key: m.Key})
	}
	return runhistory.RepeatedEnding(chain, runhistory.ChainEnding{RunID: latest.RunID, Producer: DesignProducer, Cause: latest.Cause, Key: latest.Key})
}

// ItemDesignMarks answers an item's drain.design-unanswered records, oldest first, across
// all of its conflicts.
func ItemDesignMarks(marks map[string][]DesignUnanswered, itemID string) []DesignUnanswered {
	out := []DesignUnanswered{}
	for _, m := range marks {
		for _, mark := range m {
			if mark.ItemID == itemID {
				out = append(out, mark)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

// DesignCauseText says what a design ending was, for the owner's question.
func DesignCauseText(m DesignUnanswered) string {
	switch m.Cause {
	case DesignCauseMissingActor:
		return "each committed nothing and named no next actor, given the same item block"
	case DesignCauseBlockRemoved:
		return "each committed a change that removed or renamed the item's block, given the same item block"
	case runhistory.RefusalGate:
		if len(m.FailingChecks) > 0 {
			return "the gate refused each one's commit with the same failing checks (" + strings.Join(m.FailingChecks, ", ") + ") and the same output"
		}
		return "the gate refused each one's commit with the same output"
	case runhistory.RefusalFence:
		return "each one's commit changed the same paths outside the item's fence"
	case runhistory.RefusalLand:
		return "the lander refused each one's commit the same way"
	case DesignCauseAnswerContradiction:
		return "each committed an answer with the same tree contradictions"
	}
	return "each ended " + m.Outcome
}

// DesignRepeatQuestion is the objection the loop raises to the owner on a design-seat
// identical repeat.
func DesignRepeatQuestion(c item.Conflict, latest DesignUnanswered, earlier string) string {
	return "Question for the owner, raised by the loop on an identical repeat: design runs " + earlier + " and " + latest.RunID +
		" ended this conflict the same way: " + DesignCauseText(latest) + ". The design seat was given the same thing both times, so dispatching it again would give it the same thing a third time." +
		" What should the design seat be given that it was not? Change it (amend the item's block or its design document, or state it in the reason), then raise the conflict again with `tillr drain retry --item " + c.ItemID + " --run " + latest.RunID + " --by <you> --why <what changed>`. Or close the item with `tillr item close`.\n" +
		triage.DesignNextActorField + ": owner"
}

func ConflictDesignMarks(marks []DesignUnanswered, conflictID string) []DesignUnanswered {
	out := make([]DesignUnanswered, 0, len(marks))
	for _, m := range marks {
		if m.ConflictID == conflictID {
			out = append(out, m)
		}
	}
	return out
}

// ContradictionCycles answers how many consecutive answer-contradiction cycles latest ends,
// counting latest itself. marks are the conflict's records, oldest first, without latest. A
// record that went to the whale or owner (not Reraised) or any other cause ends the run of
// cycles, so a whale's retry starts a new generation.
func ContradictionCycles(marks []DesignUnanswered, latest DesignUnanswered) int {
	if latest.Cause != DesignCauseAnswerContradiction {
		return 0
	}
	cycles := 1
	for i := len(marks) - 1; i >= 0; i-- {
		if marks[i].Cause != DesignCauseAnswerContradiction || !marks[i].Reraised {
			break
		}
		cycles++
	}
	return cycles
}

// DesignCycleCeilingQuestion is the hold the loop raises when a conflict's answer and
// check loop reaches ContradictionCycleCeiling. It states the cycle count, the spend, and
// the last contradictions so the whale can rule without reading the run history.
func DesignCycleCeilingQuestion(c item.Conflict, latest DesignUnanswered, cycles int, spend string) string {
	return "Circuit breaker tripped by the loop: the answer and check loop for this conflict ran " + strconv.Itoa(cycles) +
		" consecutive cycles (ceiling " + strconv.Itoa(ContradictionCycleCeiling) + ") and the check still returns contradictions. Item spend so far: " + spend +
		". Last check contradictions, found in design run " + latest.RunID + ":\n\n" + conflictcheck.FormatContradictions(latest.Contradictions) +
		"\nRule on it directly: overrule the check if its objections are minor, land the answer by hand, or split the item and retry. To dispatch the design seat once more, run `tillr drain retry --item " + c.ItemID + " --run " + latest.RunID + " --by <you> --why <what changed>`.\n" +
		triage.DesignNextActorField + ": owner"
}

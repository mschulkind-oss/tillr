package desk

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/conflictcheck"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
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

// conflictLoopParagraphs open the paragraphs the loop appends to a conflict after its
// original obstacle report: reraise, repeat, cycle-ceiling, contradiction, obsolete-owner,
// and drain retry boilerplate. Everything from the first such paragraph on is loop text.
var conflictLoopParagraphs = []string{
	"Design run ",
	"Check run ",
	"The conflict-answer check run ",
	"The recorded session for design run ",
	"Continuing the recorded designer session",
	"Question for the owner, raised by the loop",
	"Circuit breaker tripped by the loop",
	"Owner escalation is obsolete",
	"The design seat still returned",
	"The design seat returned an owner request",
}

// NormalizeConflictText answers a conflict's statement without the loop-appended paragraphs
// and with whitespace collapsed, so a reraise footer does not change the conflict's identity.
func NormalizeConflictText(text string) string {
	kept := []string{}
	for _, para := range strings.Split(text, "\n\n") {
		trimmed := strings.TrimSpace(para)
		if isLoopParagraph(trimmed) {
			break
		}
		kept = append(kept, trimmed)
	}
	return strings.Join(strings.Fields(strings.Join(kept, " ")), " ")
}

func isLoopParagraph(para string) bool {
	for _, prefix := range conflictLoopParagraphs {
		if strings.HasPrefix(para, prefix) {
			return true
		}
	}
	return strings.Contains(para, "(tillr drain retry)")
}

// ConflictAnswerInputs are everything an answer run of one conflict receives, as
// ConflictAnswerInputDigest hashes them.
type ConflictAnswerInputs struct {
	// ConflictID, ObstacleKind, BlockedCriteria, BodyRef, and Text are the conflict's
	// identity. Text is normalized by NormalizeConflictText.
	ConflictID      string
	ObstacleKind    string
	BlockedCriteria []string
	BodyRef         string
	Text            string
	// Statement is the item statement revision: the document block's digest, or for a
	// filed request the words hash, edit revision, and latest amendment.
	Statement string
	// Staged is the effective staged base or continuation SHA.
	Staged string
	// Feedback is the structured check or gate feedback key ("" when none).
	Feedback string
	// Generation is the sequence of the latest matching drain.retry.design (0 when none).
	Generation int64
}

type conflictAnswerDigestBody struct {
	ConflictID      string   `json:"conflict_id"`
	ObstacleKind    string   `json:"obstacle_kind"`
	BlockedCriteria []string `json:"blocked_criteria"`
	BodyRef         string   `json:"body_ref"`
	Text            string   `json:"text"`
	Statement       string   `json:"statement"`
	Staged          string   `json:"staged"`
	Feedback        string   `json:"feedback"`
	Generation      int64    `json:"generation"`
}

// ConflictAnswerInputDigest is the canonical SHA-256 hex digest of a conflict answer's
// inputs. It is stable across loop-appended reraise boilerplate and changes when the
// conflict identity, statement revision, staged SHA, feedback key, or design-retry
// generation changes.
func ConflictAnswerInputDigest(in ConflictAnswerInputs) string {
	criteria := append([]string{}, in.BlockedCriteria...)
	sort.Strings(criteria)
	body, err := json.Marshal(conflictAnswerDigestBody{
		ConflictID:      in.ConflictID,
		ObstacleKind:    in.ObstacleKind,
		BlockedCriteria: criteria,
		BodyRef:         in.BodyRef,
		Text:            NormalizeConflictText(in.Text),
		Statement:       in.Statement,
		Staged:          in.Staged,
		Feedback:        in.Feedback,
		Generation:      in.Generation,
	})
	if err != nil {
		// Every field is a string, a string slice, or an integer: Marshal cannot fail.
		panic(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// DesignRetryAt is one drain.retry.design payload with its event sequence.
type DesignRetryAt struct {
	Seq   int64
	Retry runhistory.Retry
}

// DesignRetryGenerationOf answers the largest sequence among the retries that generate a
// new design run of conflictID on itemID: a retry naming that conflict, or a retry with no
// conflict whose superseded run is one of runIDs (the conflict's design runs). 0 when none.
func DesignRetryGenerationOf(retries []DesignRetryAt, itemID, conflictID string, runIDs map[string]bool) int64 {
	var latest int64
	for _, dr := range retries {
		if dr.Retry.ItemID != itemID {
			continue
		}
		matches := dr.Retry.ReraisesConflict == conflictID ||
			(dr.Retry.ReraisesConflict == "" && runIDs[dr.Retry.SupersedesRunID])
		if matches && dr.Seq > latest {
			latest = dr.Seq
		}
	}
	return latest
}

// ReadDesignRetries answers every drain.retry.design record, oldest first.
func ReadDesignRetries(r *store.Reader) ([]DesignRetryAt, error) {
	rows, err := r.Query(`SELECT seq, payload FROM events WHERE kind = ? ORDER BY seq`, runhistory.DesignRetryKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DesignRetryAt
	for rows.Next() {
		var raw []byte
		var seq int64
		if err := rows.Scan(&seq, &raw); err != nil {
			return nil, err
		}
		var dr runhistory.Retry
		if err := json.Unmarshal(raw, &dr); err != nil {
			return nil, err
		}
		out = append(out, DesignRetryAt{Seq: seq, Retry: dr})
	}
	return out, rows.Err()
}

// FiledStatementRevision answers a filed request's statement revision: its saved words
// hash, its edit revision, and its latest amendment.
func FiledStatementRevision(r *store.Reader, itemID string) (string, error) {
	var wordsHash string
	err := r.QueryRow(`SELECT words_hash FROM request_words WHERE item_id = ?`, itemID).Scan(&wordsHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var editRevision int64
	if err := r.QueryRow(`SELECT COALESCE(edit_revision, 0) FROM items WHERE item_id = ?`, itemID).Scan(&editRevision); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	amendment, err := item.LatestAmendmentID(r, itemID)
	if err != nil {
		return "", err
	}
	return wordsHash + "|" + strconv.FormatInt(editRevision, 10) + "|" + amendment, nil
}

// ConflictAnswerDigestOf answers the input digest of an answer run of c, reading the store
// components from r. blockRevision is the document block's digest (used when c has a
// BodyRef); staged and feedback are the staged SHA and the feedback key.
func ConflictAnswerDigestOf(r *store.Reader, c item.Conflict, blockRevision, staged, feedback string) (string, error) {
	statement := blockRevision
	if c.BodyRef == "" {
		filed, err := FiledStatementRevision(r, c.ItemID)
		if err != nil {
			return "", err
		}
		statement = filed
	}
	marks, err := ReadDesignUnanswered(r)
	if err != nil {
		return "", err
	}
	runIDs := map[string]bool{}
	if c.DesignRunID != "" {
		runIDs[c.DesignRunID] = true
	}
	for _, m := range ConflictDesignMarks(marks[c.ConflictID], c.ConflictID) {
		runIDs[m.RunID] = true
	}
	retries, err := ReadDesignRetries(r)
	if err != nil {
		return "", err
	}
	return ConflictAnswerInputDigest(ConflictAnswerInputs{
		ConflictID:      c.ConflictID,
		ObstacleKind:    c.ObstacleKind,
		BlockedCriteria: c.BlockedCriteria,
		BodyRef:         c.BodyRef,
		Text:            c.Text,
		Statement:       statement,
		Staged:          staged,
		Feedback:        feedback,
		Generation:      DesignRetryGenerationOf(retries, c.ItemID, c.ConflictID, runIDs),
	}), nil
}

// DesignDigestRepeatOf answers the earlier unanswered design run whose recorded input digest
// the item's latest conflict run repeats. Equal non-empty digests mean the design seat was
// given the same inputs both times. The digest carries the design-retry generation, so a retry
// or an input change between the two runs makes the digests differ and releases the hold.
// Marks with an empty digest (legacy records) never repeat. marks are one conflict's marks,
// oldest first.
func DesignDigestRepeatOf(marks []DesignUnanswered, itemID string) (string, bool) {
	var own []DesignUnanswered
	for _, m := range marks {
		if m.ItemID == itemID {
			own = append(own, m)
		}
	}
	if len(own) < 2 {
		return "", false
	}
	latest := own[len(own)-1]
	if latest.InputDigest == "" {
		return "", false
	}
	for i := len(own) - 2; i >= 0; i-- {
		if own[i].RunID != latest.RunID && own[i].InputDigest == latest.InputDigest {
			return own[i].RunID, true
		}
	}
	return "", false
}

// DesignDigestHoldOf answers the dispatch hold for one conflict: the earlier unanswered run
// whose input digest the conflict's latest run repeats, when no drain.retry.design generates
// a new design run after that latest run. retries are the store's design retries, oldest
// first. A retry, or an input change that alters the digest, releases the hold.
func DesignDigestHoldOf(marks []DesignUnanswered, retries []DesignRetryAt, itemID string) (string, bool) {
	prior, repeat := DesignDigestRepeatOf(marks, itemID)
	if !repeat {
		return "", false
	}
	var latest DesignUnanswered
	runIDs := map[string]bool{}
	for _, m := range marks {
		runIDs[m.RunID] = true
		if m.ItemID == itemID && m.seq >= latest.seq {
			latest = m
		}
	}
	if DesignRetryGenerationOf(retries, itemID, latest.ConflictID, runIDs) > latest.seq {
		return "", false
	}
	return prior, true
}

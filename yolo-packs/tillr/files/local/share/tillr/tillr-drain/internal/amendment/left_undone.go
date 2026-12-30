package amendment

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	// ReasonLeftUndoneDesign holds or dispatches a committed candidate with an unanswered
	// left-undone list to the design seat before verify (§7.2).
	ReasonLeftUndoneDesign = "left-undone-design"

	// LeftUndoneAnswerFile is the structured per-entry answer written by the design seat.
	LeftUndoneAnswerFile = "left-undone-answer.json"
)

// LeftUndoneSettleKind classifies a design run's answer to a left-undone list.
type LeftUndoneSettleKind string

const (
	LeftUndoneSettleStands     LeftUndoneSettleKind = "stands"
	LeftUndoneSettleRejected   LeftUndoneSettleKind = "rejected"
	LeftUndoneSettleSplit      LeftUndoneSettleKind = "split"
	LeftUndoneSettleOwner      LeftUndoneSettleKind = "owner"
	LeftUndoneSettleMalformed  LeftUndoneSettleKind = "malformed"
	LeftUndoneSettleUnanswered LeftUndoneSettleKind = "unanswered"
)

// LeftUndoneAnswerSchema is the exact required shape of left-undone-answer.json. The design
// brief prints it and every validation error carries it, so a refused design run tells the
// worker what to write instead of only what was wrong.
func LeftUndoneAnswerSchema() string {
	statuses := []string{item.LeftUndoneStatusStands, item.LeftUndoneStatusRejected, item.LeftUndoneStatusOwner}
	quoted := make([]string, 0, len(statuses))
	for _, s := range statuses {
		quoted = append(quoted, strconv.Quote(s))
	}
	return fmt.Sprintf(`{"entries":[{"entry_id":"<pending entry_id>","status":%s,"note":"<finding>"}],"owner_question":"<question, only with status owner>"}`,
		strings.Join(quoted, "|"))
}

// leftUndoneAnswerError appends the exact schema to a left-undone-answer.json validation message.
func leftUndoneAnswerError(format string, args ...any) string {
	return fmt.Sprintf(format, args...) + fmt.Sprintf("; %s must be exactly %s (entries is required and needs one object per pending entry_id)", LeftUndoneAnswerFile, LeftUndoneAnswerSchema())
}

// LeftUndoneAnswerPayload is the JSON schema for left-undone-answer.json.
type LeftUndoneAnswerPayload struct {
	Entries       []item.LeftUndoneEntryAnswer `json:"entries"`
	OwnerQuestion string                       `json:"owner_question,omitempty"`
}

// LeftUndoneDesignResult is the parsed outcome of a design run reviewing left-undone entries.
type LeftUndoneDesignResult struct {
	Kind          LeftUndoneSettleKind
	Answers       []item.LeftUndoneEntryAnswer
	AmendRaw      []byte
	SplitRaw      []byte
	OwnerQuestion string
	ErrorReason   string
}

// LeftUndoneBriefContext holds the inputs for staging a design-seat left-undone review run.
type LeftUndoneBriefContext struct {
	ItemID              string
	Entries             []item.LeftUndoneEntry
	Criteria            []Criterion
	RequestWords        string
	CandidateDiff       string
	EarlierAmendments   []item.Amendment
	Flaws               []item.Flaw
	LastRejectionReason string
	DurableDir          string
}

// ReadPendingLeftUndoneForItems loads pending left-undone entries keyed by item_id.
func ReadPendingLeftUndoneForItems(r *store.Reader, itemIDs []string) (map[string][]item.LeftUndoneEntry, error) {
	out := make(map[string][]item.LeftUndoneEntry)
	if len(itemIDs) == 0 {
		return out, nil
	}
	var exists int
	if err := r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='request_left_undone'`).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return out, nil
	}
	for _, id := range itemIDs {
		entries, err := item.PendingLeftUndone(r, id)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			out[id] = entries
		}
	}
	return out, nil
}

// LeftUndoneWhyText returns the queue reason string for a pending left-undone review.
func LeftUndoneWhyText(entries []item.LeftUndoneEntry) string {
	return fmt.Sprintf("waiting on the design seat: reviewing %d left-undone %s before verify",
		len(entries), pluralEntry(len(entries)))
}

func pluralEntry(n int) string {
	if n == 1 {
		return "entry"
	}
	return "entries"
}

// ParseLeftUndoneBlock parses an optional LEFT-UNDONE: JSON block from a footer report.
func ParseLeftUndoneBlock(log string) ([]item.LeftUndoneEntryInput, bool, error) {
	lines := strings.Split(log, "\n")
	startIdx := -1
	firstRest := ""
	for i, line := range lines {
		trimmed := stripMarkdownEmphasis(line)
		if rest, ok := cutFoldPrefix(trimmed, "LEFT-UNDONE:"); ok {
			startIdx = i
			firstRest = strings.TrimSpace(rest)
			break
		}
	}
	if startIdx < 0 {
		return nil, false, nil
	}
	var raw string
	if firstRest != "" && (strings.HasPrefix(firstRest, "[") || strings.HasPrefix(firstRest, "{")) {
		if strings.HasPrefix(firstRest, "[") && strings.HasSuffix(firstRest, "]") {
			raw = firstRest
		} else {
			var b strings.Builder
			b.WriteString(firstRest)
			for _, line := range lines[startIdx+1:] {
				t := strings.TrimSpace(line)
				if strings.HasPrefix(strings.ToUpper(t), "RESULT:") || strings.HasPrefix(strings.ToUpper(t), "OBSTACLE:") {
					break
				}
				b.WriteByte('\n')
				b.WriteString(line)
			}
			raw = b.String()
		}
	} else {
		var b strings.Builder
		inFence := false
		for _, line := range lines[startIdx+1:] {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "```") {
				if !inFence {
					inFence = true
					continue
				}
				break
			}
			if !inFence && (strings.HasPrefix(strings.ToUpper(t), "RESULT:") || strings.HasPrefix(strings.ToUpper(t), "OBSTACLE:")) {
				break
			}
			b.WriteByte('\n')
			b.WriteString(line)
		}
		raw = b.String()
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true, fmt.Errorf("LEFT-UNDONE block is empty")
	}
	var entries []item.LeftUndoneEntryInput
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, true, fmt.Errorf("LEFT-UNDONE JSON is malformed: %w", err)
	}
	return entries, true, nil
}

// LeftUndoneAsObstacle formats a left-undone list arriving with no commit (HeadSHA == BaseSHA)
// as a definition obstacle's criteria and evidence (§7.5).
func LeftUndoneAsObstacle(entries []item.LeftUndoneEntryInput) (criteria string, evidence string) {
	var critList []string
	var evLines []string
	for _, e := range entries {
		target := e.CriterionID
		if target == "" {
			target = fmt.Sprintf("%q", e.Quote)
		}
		if e.CriterionID != "" {
			critList = append(critList, e.CriterionID)
		}
		evLines = append(evLines, fmt.Sprintf("- %s (%s): %s", target, e.Reason, strings.TrimSpace(e.Evidence)))
	}
	if len(critList) == 0 {
		criteria = "request"
	} else {
		criteria = strings.Join(critList, ", ")
	}
	evidence = "Worker submitted a left-undone list with no commit (treated as a definition obstacle):\n" + strings.Join(evLines, "\n")
	return criteria, evidence
}

// LeftUndoneAnswerPath returns the left-undone answer output path inside durableDir.
func LeftUndoneAnswerPath(durableDir string) string {
	return filepath.Join(durableDir, LeftUndoneAnswerFile)
}

// LeftUndoneBriefTask builds the task section for a design-seat left-undone review run.
func LeftUndoneBriefTask(ctx LeftUndoneBriefContext) string {
	ansPath := LeftUndoneAnswerPath(ctx.DurableDir)
	amendPath := OutputPath(ctx.DurableDir)
	return fmt.Sprintf(
		"Review the worker's left-undone list (%d %s) on the committed candidate before verification (§7.2).\n\n"+
			"For each entry, decide whether it stands, is rejected (request is right as written), or requires the owner.\n\n"+
			"End with one of:\n"+
			"1. If every entry stands: write `amendment-statement.json` (`item.AmendmentStatement`) to `%s` (and optionally `%s` marking each entry `\"stands\"`). If F1 assigns a design-seat share under `docs/` (such as updating a `docs/design/` doc or slice table), you must either commit that `docs/` edit on this lane before ending, defer it via `deferred_cases` in `amendment-statement.json`, or split ownership via `split-statement.json` in `%s` (instead of `amendment-statement.json`).\n"+
			"2. If any entry is rejected: write `%s` (exact shape `%s`) marking rejected entries `\"rejected\"` with actionable findings for the worker (and `amendment-statement.json` too if any other entry stood).\n"+
			"3. If a genuine owner choice remains, amend the owning `status: draft` (`stage: DESIGN`) design under `docs/design/` with contextualized Vantage `OQ-*` open questions. The roadmap holds on question-open; never emit conflict-owner or obstacle-owner. Route access and machinery failures to a typed drain-handled reason or deduplicated repair item.",
		len(ctx.Entries), pluralEntry(len(ctx.Entries)), amendPath, ansPath, filepath.Join(ctx.DurableDir, SplitStatementFile), ansPath, LeftUndoneAnswerSchema(),
	)
}

// LeftUndoneBriefCriteria formats the item's criteria for a left-undone review run.
func LeftUndoneBriefCriteria(criteria []Criterion) string {
	return BriefCriteria(criteria)
}

// LeftUndoneBriefFacts builds the facts section for a left-undone review run.
func LeftUndoneBriefFacts(ctx LeftUndoneBriefContext) string {
	var b strings.Builder
	b.WriteString("Pending left-undone entries from the worker:\n")
	for _, e := range ctx.Entries {
		target := e.CriterionID
		if e.Quote != "" {
			if target != "" {
				target += fmt.Sprintf(" (%q)", e.Quote)
			} else {
				target = fmt.Sprintf("%q", e.Quote)
			}
		}
		fmt.Fprintf(&b, "- %s [run=%s, head=%s, target=%s, reason=%s]: %s\n",
			e.EntryID, e.RunID, e.HeadSHA, target, e.Reason, strings.TrimSpace(e.Evidence))
	}
	if strings.TrimSpace(ctx.LastRejectionReason) != "" {
		fmt.Fprintf(&b, "\nPrevious malformed-answer rejection reason (fix before resubmitting):\n%s\n", strings.TrimSpace(ctx.LastRejectionReason))
	}
	if len(ctx.Flaws) > 0 {
		b.WriteString("\nFlaw catalog (config/tillr/request-flaws.json):\n")
		for _, f := range ctx.Flaws {
			kind := "amendable"
			if !f.Amendable {
				kind = "split only (not amendable)"
			}
			fmt.Fprintf(&b, "- %s (%s): %s\n", f.ID, kind, f.Title)
		}
	}
	if len(ctx.EarlierAmendments) > 0 {
		b.WriteString("\nEarlier amendments (newest first):\n")
		for _, am := range ctx.EarlierAmendments {
			fmt.Fprintf(&b, "- %s (seq %d, run %s)\n", am.AmendmentID, am.Seq, am.DesignRunID)
		}
	}
	if strings.TrimSpace(ctx.CandidateDiff) != "" {
		fmt.Fprintf(&b, "\nCandidate diff:\n```diff\n%s\n```\n", strings.TrimSpace(ctx.CandidateDiff))
	}
	if strings.TrimSpace(ctx.RequestWords) != "" {
		fmt.Fprintf(&b, "\nOwner's saved request words (verbatim):\n%s\n", strings.TrimSpace(ctx.RequestWords))
	}
	return strings.TrimSpace(b.String())
}

// LeftUndoneBriefSettled builds the settled-rules reminder for a left-undone review run.
func LeftUndoneBriefSettled(durableDir string) string {
	return fmt.Sprintf(
		"Rules for this left-undone review:\n"+
			"- An entry changes nothing unless the design seat accepts it and records an amendment.\n"+
			"- P1: Saved request words never change; every `readings[].quote` must match the saved words byte for byte.\n"+
			"- P3: Nothing is dropped; every non-standard criterion (c5+) must be `keep` or `replace`.\n"+
			"- Write `amendment-statement.json` to `%s` and/or `left-undone-answer.json` to `%s`.",
		OutputPath(durableDir), LeftUndoneAnswerPath(durableDir),
	)
}

// ParseLeftUndoneDesignAnswer parses the design seat's output for a left-undone review.
func ParseLeftUndoneDesignAnswer(answerRaw, amendRaw []byte, pending []item.LeftUndoneEntry, log string) LeftUndoneDesignResult {
	return ParseLeftUndoneDesignAnswerWithSplit(answerRaw, amendRaw, nil, pending, log)
}

// ParseLeftUndoneDesignAnswerWithSplit parses the design seat's output for a left-undone review,
// including an optional split-statement.json when ownership is split across items.
func ParseLeftUndoneDesignAnswerWithSplit(answerRaw, amendRaw, splitRaw []byte, pending []item.LeftUndoneEntry, log string) LeftUndoneDesignResult {
	if len(splitRaw) > 0 {
		if len(amendRaw) > 0 || len(answerRaw) > 0 {
			return LeftUndoneDesignResult{
				Kind:        LeftUndoneSettleMalformed,
				ErrorReason: "cannot provide both split-statement.json and amendment-statement.json or left-undone-answer.json",
			}
		}
		return LeftUndoneDesignResult{
			Kind:     LeftUndoneSettleSplit,
			SplitRaw: splitRaw,
		}
	}
	if len(answerRaw) == 0 && len(amendRaw) > 0 {
		answers := make([]item.LeftUndoneEntryAnswer, 0, len(pending))
		for _, e := range pending {
			answers = append(answers, item.LeftUndoneEntryAnswer{
				EntryID: e.EntryID,
				Status:  item.LeftUndoneStatusStands,
			})
		}
		return LeftUndoneDesignResult{
			Kind:     LeftUndoneSettleStands,
			Answers:  answers,
			AmendRaw: amendRaw,
		}
	}
	if len(answerRaw) > 0 {
		var payload LeftUndoneAnswerPayload
		if err := run.ValidateEndingJSON(answerRaw); err != nil {
			return LeftUndoneDesignResult{Kind: LeftUndoneSettleMalformed, ErrorReason: leftUndoneAnswerError("malformed %s: %v", LeftUndoneAnswerFile, err)}
		}
		dec := json.NewDecoder(bytes.NewReader(answerRaw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&payload); err != nil {
			return LeftUndoneDesignResult{
				Kind:        LeftUndoneSettleMalformed,
				ErrorReason: leftUndoneAnswerError("malformed %s: %v", LeftUndoneAnswerFile, err),
			}
		}
		if len(payload.Entries) == 0 {
			return LeftUndoneDesignResult{
				Kind:        LeftUndoneSettleMalformed,
				ErrorReason: leftUndoneAnswerError("%s must include entries", LeftUndoneAnswerFile),
			}
		}
		// Allow matching by order if entry_id was omitted and counts match.
		if len(payload.Entries) == len(pending) {
			for i := range payload.Entries {
				if strings.TrimSpace(payload.Entries[i].EntryID) == "" {
					payload.Entries[i].EntryID = pending[i].EntryID
				}
			}
		}
		byID := make(map[string]item.LeftUndoneEntryAnswer, len(payload.Entries))
		var hasRejected, hasOwner, hasStands bool
		for _, ans := range payload.Entries {
			switch ans.Status {
			case item.LeftUndoneStatusStands:
				hasStands = true
			case item.LeftUndoneStatusRejected:
				hasRejected = true
			case item.LeftUndoneStatusOwner:
				hasOwner = true
			default:
				return LeftUndoneDesignResult{
					Kind:        LeftUndoneSettleMalformed,
					ErrorReason: leftUndoneAnswerError("invalid left-undone status %q for %s (allowed: stands, rejected, owner)", ans.Status, ans.EntryID),
				}
			}
			if _, duplicate := byID[ans.EntryID]; duplicate {
				return LeftUndoneDesignResult{Kind: LeftUndoneSettleMalformed, ErrorReason: leftUndoneAnswerError("duplicate answer for entry %s", ans.EntryID)}
			}
			byID[ans.EntryID] = ans
		}
		for _, p := range pending {
			if _, ok := byID[p.EntryID]; !ok {
				return LeftUndoneDesignResult{
					Kind:        LeftUndoneSettleMalformed,
					ErrorReason: leftUndoneAnswerError("%s is missing an answer for pending entry %s", LeftUndoneAnswerFile, p.EntryID),
				}
			}
		}
		if len(byID) != len(pending) {
			return LeftUndoneDesignResult{Kind: LeftUndoneSettleMalformed, ErrorReason: leftUndoneAnswerError("%s must answer exactly the pending entries", LeftUndoneAnswerFile)}
		}
		if hasOwner {
			return LeftUndoneDesignResult{
				Kind:          LeftUndoneSettleOwner,
				Answers:       payload.Entries,
				AmendRaw:      amendRaw,
				OwnerQuestion: strings.TrimSpace(payload.OwnerQuestion),
			}
		}
		if hasRejected {
			return LeftUndoneDesignResult{
				Kind:     LeftUndoneSettleRejected,
				Answers:  payload.Entries,
				AmendRaw: amendRaw,
			}
		}
		if hasStands && len(amendRaw) == 0 {
			return LeftUndoneDesignResult{
				Kind:        LeftUndoneSettleMalformed,
				ErrorReason: "standing left-undone entries require amendment-statement.json",
			}
		}
		return LeftUndoneDesignResult{
			Kind:     LeftUndoneSettleStands,
			Answers:  payload.Entries,
			AmendRaw: amendRaw,
		}
	}
	if found, reason := parseNoAmendmentReport(log); found {
		if strings.TrimSpace(reason) == "" {
			reason = "request is right as written"
		}
		answers := make([]item.LeftUndoneEntryAnswer, 0, len(pending))
		for _, e := range pending {
			answers = append(answers, item.LeftUndoneEntryAnswer{
				EntryID: e.EntryID,
				Status:  item.LeftUndoneStatusRejected,
				Note:    reason,
			})
		}
		return LeftUndoneDesignResult{
			Kind:    LeftUndoneSettleRejected,
			Answers: answers,
		}
	}
	if found, question := parseOwnerEscalation(log); found {
		answers := make([]item.LeftUndoneEntryAnswer, 0, len(pending))
		for _, e := range pending {
			answers = append(answers, item.LeftUndoneEntryAnswer{
				EntryID: e.EntryID,
				Status:  item.LeftUndoneStatusOwner,
				Note:    question,
			})
		}
		return LeftUndoneDesignResult{
			Kind:          LeftUndoneSettleOwner,
			Answers:       answers,
			OwnerQuestion: question,
		}
	}
	return LeftUndoneDesignResult{
		Kind:        LeftUndoneSettleUnanswered,
		ErrorReason: "design run ended without amendment-statement.json, left-undone-answer.json, split-statement.json, NO-AMENDMENT, or OBSTACLE: owner",
	}
}

// MarkLeftUndoneOwner records the answer status, then re-routes pending owner choices
// to the design seat for a documented open question.
func MarkLeftUndoneOwner(ctx context.Context, tx *store.Tx, itemID, designRunID string, entries []item.LeftUndoneEntry, answers []item.LeftUndoneEntryAnswer, question string, at time.Time) error {
	if _, err := item.AnswerLeftUndone(ctx, tx, item.LeftUndoneAnswerInput{
		ItemID:      itemID,
		DesignRunID: designRunID,
		Answers:     answers,
		At:          at,
	}); err != nil {
		return err
	}
	text := fmt.Sprintf("Left-undone review (%d %s) escalated to owner by design run %s.", len(entries), pluralEntry(len(entries)), designRunID)
	if strings.TrimSpace(question) != "" {
		text += " Question: " + strings.TrimSpace(question)
	}
	text += " The design seat must resolve this from standing rulings, or amend the owning design with a contextualized Vantage OQ-* for every genuine owner-only choice."
	return item.RecordConflict(tx, item.Conflict{
		ConflictID:      "left-undone-" + designRunID,
		ItemID:          itemID,
		RunID:           designRunID,
		Text:            text,
		Status:          "raised",
		WaitingOn:       "design",
		Mover:           "",
		DesignRunID:     designRunID,
		BlockedCriteria: []string{},
	}, at)
}

// FormatRejectedLeftUndoneFindings formats rejected left-undone entries as worker findings.
func FormatRejectedLeftUndoneFindings(entries []item.LeftUndoneEntry, answers []item.LeftUndoneEntryAnswer) string {
	ansByID := make(map[string]item.LeftUndoneEntryAnswer, len(answers))
	for _, a := range answers {
		ansByID[a.EntryID] = a
	}
	var b strings.Builder
	b.WriteString("The design seat rejected your left-undone entry/entries; finish the rejected work on this candidate:")
	for _, e := range entries {
		ans, ok := ansByID[e.EntryID]
		if !ok || ans.Status != item.LeftUndoneStatusRejected {
			continue
		}
		target := e.CriterionID
		if e.Quote != "" {
			if target != "" {
				target += fmt.Sprintf(" (%q)", e.Quote)
			} else {
				target = fmt.Sprintf("%q", e.Quote)
			}
		}
		fmt.Fprintf(&b, "\n- %s [%s]: %s", target, e.Reason, strings.TrimSpace(ans.Note))
	}
	return b.String()
}

// FormatVerifierLeftUndoneSection renders every left-undone list and per-entry answer for the verifier brief (D-RA10).
func FormatVerifierLeftUndoneSection(entries []item.LeftUndoneEntry) string {
	if len(entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n## Left-undone lists and design-seat answers\n")
	for _, e := range entries {
		target := e.CriterionID
		if e.Quote != "" {
			if target != "" {
				target += fmt.Sprintf(" (%q)", e.Quote)
			} else {
				target = fmt.Sprintf("%q", e.Quote)
			}
		}
		fmt.Fprintf(&b, "\n- Entry %s (worker run %s, head %s, status %s):\n", e.EntryID, e.RunID, e.HeadSHA, e.Status)
		fmt.Fprintf(&b, "  Target: %s\n", target)
		fmt.Fprintf(&b, "  Reason: %s\n", e.Reason)
		fmt.Fprintf(&b, "  Worker evidence: %s\n", strings.TrimSpace(e.Evidence))
		if e.DesignRunID != "" || e.AnswerNote != "" || e.AmendmentID != "" {
			fmt.Fprintf(&b, "  Design answer (run %s", e.DesignRunID)
			if e.AmendmentID != "" {
				fmt.Fprintf(&b, ", amendment %s", e.AmendmentID)
			}
			b.WriteString("):")
			if e.AnswerNote != "" {
				fmt.Fprintf(&b, " %s", strings.TrimSpace(e.AnswerNote))
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// AmendmentClaimsUnlandedDocsEdit reports whether an amendment statement claims design-seat
// edits under docs/ (via design_sections or an F1/other-seat docs/ reading without
// deferred_cases) when no docs/ commit was made by the design run. The docs/ mention is read
// from the statement itself: the conflict text carries the design-seat prompt boilerplate, which
// names docs/ on every definition obstacle and would refuse every design-seat share.
func AmendmentClaimsUnlandedDocsEdit(amendRaw []byte, pending []item.LeftUndoneEntry, docsCommitted bool) string {
	if docsCommitted || len(amendRaw) == 0 {
		return ""
	}
	var stmt item.AmendmentStatement
	if err := json.Unmarshal(amendRaw, &stmt); err != nil {
		return ""
	}
	if len(stmt.DeferredCases) > 0 {
		return ""
	}
	if len(stmt.DesignSections) > 0 {
		return fmt.Sprintf("amendment cites design_sections (%s) without committing any docs/ changes or deferring via deferred_cases; commit the docs/ edit on the lane, defer it via deferred_cases, or split ownership via split-statement.json", strings.Join(stmt.DesignSections, ", "))
	}
	hasDesignShare := false
	mentionsDocs := false
	for _, r := range stmt.Readings {
		if strings.EqualFold(strings.TrimSpace(r.ShareSeat), "design") {
			hasDesignShare = true
		}
		if strings.Contains(r.Quote, "docs/") || strings.Contains(r.Reading, "docs/") {
			mentionsDocs = true
		}
	}
	for _, r := range stmt.Reasons {
		if strings.Contains(r.Evidence, "docs/") {
			mentionsDocs = true
		}
	}
	pendingOtherSeatDocs := false
	for _, e := range pending {
		if e.Reason == item.LeftUndoneReasonOtherSeat && (strings.Contains(e.Evidence, "docs/design/") || strings.Contains(e.Evidence, "docs/")) {
			pendingOtherSeatDocs = true
			break
		}
	}
	if (hasDesignShare && mentionsDocs) || (pendingOtherSeatDocs && !stmt.RequiresCandidateChange) {
		return "amendment claims a design-seat docs/ edit without committing any docs/ changes or deferring via deferred_cases; commit the docs/ edit on the lane, defer it via deferred_cases, or split ownership via split-statement.json"
	}
	return ""
}

package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/faults"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	reasonVerifyTriage               = faults.VerifyTriageReason
	verifyTriageResetKind            = "drain.verify-triage.reset"
	verifyRepeatedUnfixedKind        = "drain.repeated-unfixed-criterion"
	verifyRepeatedUnfixedClearedKind = "drain.repeated-unfixed-criterion-cleared"
)

type verifyRepeatedUnfixed struct {
	ItemID          string                    `json:"item_id"`
	RunID           string                    `json:"run_id"`
	PreviousRunID   string                    `json:"previous_run_id,omitempty"`
	BaseSHA         string                    `json:"base_sha,omitempty"`
	HeadSHA         string                    `json:"head_sha,omitempty"`
	CandidateRef    string                    `json:"candidate_ref,omitempty"`
	RepeatedFinding string                    `json:"repeated_finding"`
	PreviousVerdict *verifyFeedback           `json:"previous_verdict,omitempty"`
	CurrentVerdict  *verifyFeedback           `json:"current_verdict,omitempty"`
	NotFixedFates   []item.EarlierFindingFate `json:"not_fixed_fates,omitempty"`
}

type repeatedUnfixedBriefContext struct {
	Escalation          verifyRepeatedUnfixed
	Criteria            []amendmentCriterion
	EarlierAmendments   []item.Amendment
	LastRejectionReason string
	CandidateDiff       string
	RequestWords        string
	DurableDir          string
}

// verdictComparison records advisory S2/S3/S4 readings comparing a not-done
// verdict against the immediately preceding verify-not-done refusal on the same item.
// Per P7 / D-SP15 these readings are displayed and stored only; nothing routes on them.
type verdictComparison struct {
	PreviousRunID        string `json:"previous_run_id,omitempty"`
	AllEarlierFixed      bool   `json:"all_earlier_fixed"`
	NewFindingAtNewPlace bool   `json:"new_finding_at_new_place"`
	NewFindingAfterFix   bool   `json:"new_finding_after_fix"`
	FilesDelta           *int64 `json:"files_delta,omitempty"`
	AddedLinesDelta      *int64 `json:"added_lines_delta,omitempty"`
	RepairGrowing        bool   `json:"repair_growing"`
	HasUnexaminedPaths   bool   `json:"has_unexamined_paths"`
}

// A file-scoped finding compares the cited paths, not commit metadata or unrelated
// files. Without explicit file evidence, only equality of the whole judged tree
// proves that the candidate did not change. A failed read cannot prove a repeat.
func (l *Loop) verifyFindingSnapshot(ctx context.Context, c Candidate, tree string, evidence []string) string {
	var paths []string
	for _, locator := range evidence {
		path, ok := strings.CutPrefix(locator, "file:")
		if !ok {
			path, ok = strings.CutPrefix(locator, "path:")
		}
		if !ok {
			return tree
		}
		path, _, _ = strings.Cut(path, ":")
		paths = append(paths, strings.TrimPrefix(path, "./"))
	}
	if len(paths) == 0 || l.nonLanding || tree == "" {
		return tree
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	out, err := l.git(ctx, c.Worktree, append([]string{"--literal-pathspecs", "ls-tree", "-z", "--full-tree", tree, "--"}, paths...)...)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(paths, "\x00")+"\x00"+out)))
}

func (l *Loop) checkedVerifyFeedback(ctx context.Context, c Candidate, tree string, output item.JudgeOutput) *verifyFeedback {
	f := &verifyFeedback{
		EarlierFindingFates: output.EarlierFindingFates,
		Examined:            output.Examined,
		NoChange:            c.NoChange != nil,
	}
	for _, v := range output.Verdicts {
		switch v.Verdict {
		case item.VerdictDone:
			f.Passed = append(f.Passed, v.CriterionID)
		case item.VerdictNotDone:
			f.Findings = append(f.Findings, verifyFindingRecord{Criterion: v.CriterionID, Reason: v.Reason, Snapshot: l.verifyFindingSnapshot(ctx, c, tree, v.Evidence), Findings: v.Findings})
		}
	}
	slices.SortFunc(f.Findings, func(a, b verifyFindingRecord) int { return strings.Compare(a.Criterion, b.Criterion) })
	return f
}

func normalizeFindingPath(locator string) string {
	ref, ok := strings.CutPrefix(locator, "file:")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(ref, ":")
	return strings.TrimPrefix(name, "./")
}

func compareWithPreviousRefusal(r *store.Reader, itemID, runID string, current *verifyFeedback, currentSize *candidateSize) (*verdictComparison, error) {
	hasUnexamined := current != nil && current.Examined != nil && !current.Examined.Whole && len(current.Examined.UnexaminedPaths) > 0
	var prevRunID string
	var raw []byte
	err := r.QueryRow(`SELECT COALESCE(object_id,''), payload FROM events
 WHERE kind=? AND object_type='run' AND object_id<>? AND json_valid(payload)
   AND json_extract(payload,'$.item_id')=? AND json_extract(payload,'$.step')=?
 ORDER BY seq DESC LIMIT 1`, RefusalKind, runID, itemID, RefusalVerifyNotDone).Scan(&prevRunID, &raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	hasPrev := err == nil
	if !hasPrev && !hasUnexamined && (current == nil || (len(current.EarlierFindingFates) == 0 && current.Examined == nil)) {
		return nil, nil
	}
	comp := &verdictComparison{
		HasUnexaminedPaths: hasUnexamined,
	}
	if !hasPrev {
		return comp, nil
	}
	var prev refusalPayload
	if err := json.Unmarshal(raw, &prev); err != nil {
		return nil, err
	}
	comp.PreviousRunID = prevRunID
	if prev.CandidateSize != nil && currentSize != nil {
		fd := currentSize.Files - prev.CandidateSize.Files
		ad := currentSize.AddedLines - prev.CandidateSize.AddedLines
		comp.FilesDelta = &fd
		comp.AddedLinesDelta = &ad
	}
	if current != nil && len(current.EarlierFindingFates) > 0 {
		allFixed := true
		for _, fate := range current.EarlierFindingFates {
			if fate.Fate != "fixed" {
				allFixed = false
				break
			}
		}
		comp.AllEarlierFixed = allFixed
	}
	prevPaths := map[string]bool{}
	if prev.VerifyFeedback != nil {
		for _, rec := range prev.VerifyFeedback.Findings {
			for _, f := range rec.Findings {
				for _, p := range f.Paths {
					if norm := normalizeFindingPath(p); norm != "" {
						prevPaths[norm] = true
					}
				}
			}
		}
	}
	if current != nil {
		for _, fate := range current.EarlierFindingFates {
			for _, p := range fate.Paths {
				if norm := normalizeFindingPath(p); norm != "" {
					prevPaths[norm] = true
				}
			}
		}
		for _, rec := range current.Findings {
			for _, f := range rec.Findings {
				for _, p := range f.Paths {
					if norm := normalizeFindingPath(p); norm != "" && !prevPaths[norm] {
						comp.NewFindingAtNewPlace = true
						break
					}
				}
				if comp.NewFindingAtNewPlace {
					break
				}
			}
			if comp.NewFindingAtNewPlace {
				break
			}
		}
	}
	comp.NewFindingAfterFix = comp.AllEarlierFixed && comp.NewFindingAtNewPlace
	if comp.NewFindingAfterFix && ((comp.FilesDelta != nil && *comp.FilesDelta > 0) || (comp.AddedLinesDelta != nil && *comp.AddedLinesDelta > 0)) {
		comp.RepairGrowing = true
	}
	return comp, nil
}

// collectVerifyFeedback returns all unanswered findings. A later done verdict
// answers the findings for that criterion; a different not-done finding does not.
// Only a finding actually sent back to this candidate's writer can cause a hold.
// Retry authorizations reset repeat detection, not what the worker needs to read.
func collectVerifyFeedback(r *store.Reader, itemID, runID, writerID string, current *verifyFeedback) (detail, repeat string, err error) {
	detail, repeat, _, err = collectVerifyFeedbackAndSignalA(r, itemID, runID, writerID, current)
	return detail, repeat, err
}

func collectVerifyFeedbackAndSignalA(r *store.Reader, itemID, runID, writerID string, current *verifyFeedback) (detail, repeat string, signalA *verifyRepeatedUnfixed, err error) {
	var returned string
	err = r.QueryRow(`SELECT COALESCE(json_extract(payload,'$.decision.returned.detail'),'') FROM events
 WHERE kind=? AND object_type='run' AND object_id=? AND json_extract(payload,'$.decision.returned.cause')=?
 ORDER BY seq DESC LIMIT 1`, dispatchStartedKind, writerID, RefusalVerifyNotDone).Scan(&returned)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", nil, err
	}
	rows, err := r.Query(`WITH boundary AS (
 SELECT COALESCE(MAX(seq),0) AS seq FROM events WHERE (kind=:reset AND object_type='item' AND object_id=:item)
 OR (kind=:design AND json_extract(payload,'$.item_id')=:item)
)
SELECT COALESCE(e.object_id,''), e.payload, e.seq > boundary.seq FROM events e CROSS JOIN boundary
 WHERE e.kind=:refusal AND e.object_type='run' AND e.object_id<>:run
 AND json_extract(payload,'$.item_id')=:item AND json_extract(payload,'$.step')=:step
 ORDER BY e.seq`, sql.Named("reset", verifyTriageResetKind), sql.Named("design", DesignRetryKind), sql.Named("item", itemID),
		sql.Named("refusal", RefusalKind), sql.Named("run", runID), sql.Named("step", RefusalVerifyNotDone))
	if err != nil {
		return "", "", nil, err
	}
	defer rows.Close()
	type unanswered struct {
		verifyFindingRecord
		inCycle bool
	}
	var pending []unanswered
	var prevInCycleRunID string
	var prevInCycle *refusalPayload
	apply := func(f *verifyFeedback, inCycle, latest bool) {
		pending = slices.DeleteFunc(pending, func(p unanswered) bool { return p.Criterion != "" && slices.Contains(f.Passed, p.Criterion) })
		for _, finding := range f.Findings {
			ix := slices.IndexFunc(pending, func(p unanswered) bool { return p.Criterion == finding.Criterion && p.Reason == finding.Reason })
			if ix < 0 {
				pending = append(pending, unanswered{finding, inCycle})
				continue
			}
			prior := pending[ix]
			if latest && repeat == "" && prior.inCycle && finding.Snapshot != "" && prior.Snapshot == finding.Snapshot &&
				strings.Contains("\n"+returned+"\n", "\n"+prior.Text()+"\n") {
				repeat = finding.Text()
			}
			pending[ix] = unanswered{finding, inCycle}
		}
	}
	for rows.Next() {
		var prevRunID string
		var raw []byte
		var inCycle bool
		if err := rows.Scan(&prevRunID, &raw, &inCycle); err != nil {
			return "", "", nil, err
		}
		var p refusalPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			return "", "", nil, err
		}
		if inCycle && p.VerifyFeedback != nil {
			prevInCycleRunID = prevRunID
			pCopy := p
			prevInCycle = &pCopy
		}
		if p.VerifyFeedback != nil {
			apply(p.VerifyFeedback, inCycle, false)
		} else if p.Detail != "" {
			// Older refusals have prose, not criterion snapshots. Send it back
			// intact, but never convict a repeat on that evidence alone.
			apply(&verifyFeedback{Findings: []verifyFindingRecord{{Reason: p.Detail}}}, false, false)
		}
	}
	if err := rows.Err(); err != nil {
		return "", "", nil, err
	}
	apply(current, true, true)
	if repeat == "" && prevInCycle != nil && prevInCycle.VerifyFeedback != nil && current != nil {
		prevNotDone := make(map[string]verifyFindingRecord)
		for _, pf := range prevInCycle.VerifyFeedback.Findings {
			if pf.Criterion != "" {
				prevNotDone[pf.Criterion] = pf
			}
		}
		currNotDone := make(map[string]verifyFindingRecord)
		for _, cf := range current.Findings {
			if cf.Criterion != "" {
				currNotDone[cf.Criterion] = cf
			}
		}
		for _, fate := range current.EarlierFindingFates {
			if fate.Fate != "not-fixed" || fate.CriterionID == "" {
				continue
			}
			if _, inPrev := prevNotDone[fate.CriterionID]; !inPrev {
				continue
			}
			if cf, inCurr := currNotDone[fate.CriterionID]; inCurr {
				repeat = cf.Text()
				break
			}
		}
	}
	// A no_change claim changes nothing for the verifier to compare, so the snapshot and
	// not-fixed fates above never fire. Two consecutive no_change refusals of the same
	// criterion with the same reason are the repeat.
	if repeat == "" && prevInCycle != nil && prevInCycle.VerifyFeedback != nil && prevInCycle.VerifyFeedback.NoChange && current != nil && current.NoChange {
		for _, cf := range current.Findings {
			if cf.Criterion == "" {
				continue
			}
			if slices.ContainsFunc(prevInCycle.VerifyFeedback.Findings, func(pf verifyFindingRecord) bool {
				return pf.Criterion == cf.Criterion && pf.Reason == cf.Reason
			}) {
				repeat = cf.Text()
				break
			}
		}
	}
	if repeat != "" {
		signalA = &verifyRepeatedUnfixed{
			ItemID:          itemID,
			RunID:           runID,
			PreviousRunID:   prevInCycleRunID,
			RepeatedFinding: repeat,
			CurrentVerdict:  current,
		}
		if prevInCycle != nil {
			signalA.PreviousVerdict = prevInCycle.VerifyFeedback
		}
		if current != nil {
			for _, fate := range current.EarlierFindingFates {
				if fate.Fate == "not-fixed" {
					signalA.NotFixedFates = append(signalA.NotFixedFates, fate)
				}
			}
		}
	}
	var lines []string
	for _, p := range pending {
		if p.Criterion == "" {
			lines = append(lines, p.Reason)
		} else {
			lines = append(lines, p.Text())
		}
	}
	return strings.Join(lines, "\n"), repeat, signalA, nil
}

func readPendingVerifyRepeatedUnfixedForItems(r *store.Reader, itemIDs []string) (map[string]verifyRepeatedUnfixed, error) {
	out := make(map[string]verifyRepeatedUnfixed)
	if len(itemIDs) == 0 {
		return out, nil
	}
	want := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		want[id] = true
	}
	rows, err := r.Query(`SELECT COALESCE(object_id,''), kind, payload FROM events WHERE kind IN (?,?) AND object_type='item' ORDER BY seq ASC`,
		verifyRepeatedUnfixedKind, verifyRepeatedUnfixedClearedKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind string
		var raw []byte
		if err := rows.Scan(&id, &kind, &raw); err != nil {
			return nil, err
		}
		if !want[id] {
			continue
		}
		if kind == verifyRepeatedUnfixedClearedKind {
			delete(out, id)
			continue
		}
		var ru verifyRepeatedUnfixed
		if err := json.Unmarshal(raw, &ru); err != nil {
			return nil, err
		}
		out[id] = ru
	}
	return out, rows.Err()
}

func repeatedUnfixedWhyText(ru verifyRepeatedUnfixed) string {
	if ru.RepeatedFinding != "" {
		firstLine, _, _ := strings.Cut(ru.RepeatedFinding, "\n")
		return "repeated unfixed criterion: " + firstLine
	}
	return "repeated unfixed criterion"
}

func repeatedUnfixedBriefTask(ctx repeatedUnfixedBriefContext) string {
	ru := ctx.Escalation
	var b strings.Builder
	fmt.Fprintf(&b, "This item's verifier refused two consecutive verify rounds in the current convergence epoch on unfixed findings (`%s`, run `%s` after `%s`).\n\n",
		ReasonVerifyRepeatedUnfixed, ru.RunID, ru.PreviousRunID)
	b.WriteString("Decide how to unblock convergence and record exactly one outcome:\n")
	b.WriteString("1. **Split the item** if it is too large or has separable parts: write `split-statement.json` in your durable directory (`" + ctx.DurableDir + "/split-statement.json`).\n")
	b.WriteString("2. **Amend the criteria** if a criterion is defective, ambiguous, or contradicts the tree: write `amend-statement.json` in your durable directory (`" + ctx.DurableDir + "/amend-statement.json`).\n")
	b.WriteString("3. **Diagnose and guide the next builder run** if the item and criteria are sound: write a concrete diagnosis and repair plan in your report and end with `RESULT: done`.\n")
	return b.String()
}

// repeatedUnfixedNodeBrief is the section a plan or work node carries when its item has a
// pending repeated-unfixed escalation: the latest verified candidate and the earlier
// not-fixed findings, so the worker patches that candidate and does not re-port an older
// preserved snapshot. It is empty when no escalation rides on the spec.
func repeatedUnfixedNodeBrief(ru *verifyRepeatedUnfixed) string {
	if ru == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Repeated unfixed findings\n\n")
	b.WriteString("Verify refused two consecutive rounds on the same unfixed finding. Start from the latest verified candidate named here, not from an older `refs/tillr/preserved/...` snapshot or an earlier run's ref: an older ref lacks the fixes already made, and re-porting it repeats the refused result.\n")
	if ru.CandidateRef != "" || ru.HeadSHA != "" {
		fmt.Fprintf(&b, "- Latest candidate: `%s` (head_sha `%s`, base `%s`)\n", ru.CandidateRef, ru.HeadSHA, ru.BaseSHA)
	}
	if ru.RepeatedFinding != "" {
		fmt.Fprintf(&b, "- Repeated finding: %s\n", ru.RepeatedFinding)
	}
	if len(ru.NotFixedFates) > 0 {
		b.WriteString("- Earlier findings still not fixed (`not-fixed`):\n")
		for _, fate := range ru.NotFixedFates {
			fmt.Fprintf(&b, "  - Criterion `%s` (`%s`): %s", fate.CriterionID, fate.Fate, fate.Finding)
			if len(fate.Paths) > 0 {
				fmt.Fprintf(&b, " (paths: %s)", strings.Join(fate.Paths, ", "))
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func repeatedUnfixedBriefCriteria(criteria []amendmentCriterion) string {
	if len(criteria) == 0 {
		return "None recorded."
	}
	var lines []string
	for _, c := range criteria {
		lines = append(lines, fmt.Sprintf("- **%s**: %s", c.CriterionID, c.Text))
	}
	return strings.Join(lines, "\n")
}

func repeatedUnfixedBriefFacts(ctx repeatedUnfixedBriefContext) string {
	ru := ctx.Escalation
	var b strings.Builder
	fmt.Fprintf(&b, "**Repeated finding:** %s\n", ru.RepeatedFinding)
	if ru.CandidateRef != "" || ru.HeadSHA != "" {
		fmt.Fprintf(&b, "**Pinned candidate:** `%s` (`%s..%s`)\n", ru.CandidateRef, ru.BaseSHA, ru.HeadSHA)
	}
	formatVerdict := func(label, runID string, vf *verifyFeedback) {
		if vf == nil {
			return
		}
		fmt.Fprintf(&b, "\n### %s (`%s`)\n", label, runID)
		if len(vf.Passed) > 0 {
			fmt.Fprintf(&b, "- Passed: %s\n", strings.Join(vf.Passed, ", "))
		}
		for _, f := range vf.Findings {
			fmt.Fprintf(&b, "- Not-done: %s\n", f.Text())
		}
	}
	formatVerdict("Previous verify verdict", ru.PreviousRunID, ru.PreviousVerdict)
	formatVerdict("Current verify verdict", ru.RunID, ru.CurrentVerdict)
	if len(ru.NotFixedFates) > 0 {
		b.WriteString("\n### Earlier finding fates (`not-fixed`)\n")
		for _, fate := range ru.NotFixedFates {
			fmt.Fprintf(&b, "- Criterion `%s` (`%s`): %s", fate.CriterionID, fate.Fate, fate.Finding)
			if len(fate.Paths) > 0 {
				fmt.Fprintf(&b, " (paths: %s)", strings.Join(fate.Paths, ", "))
			}
			b.WriteByte('\n')
		}
	}
	if ctx.CandidateDiff != "" {
		b.WriteString("\n### Candidate diff\n```diff\n")
		b.WriteString(ctx.CandidateDiff)
		if !strings.HasSuffix(ctx.CandidateDiff, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n")
	}
	if ctx.RequestWords != "" {
		b.WriteString("\n### Original request words\n")
		b.WriteString(ctx.RequestWords)
		if !strings.HasSuffix(ctx.RequestWords, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func repeatedUnfixedBriefSettled(durableDir string) string {
	return "Write at most one structured file (`" + durableDir + "/split-statement.json` or `" + durableDir + "/amend-statement.json`), or end with `RESULT: done` carrying a concrete diagnosis/plan for the next builder run."
}

func (l *Loop) verifyRepeatHold(c Candidate, finding string) ItemFault {
	return ItemFault{ItemID: c.ItemID, RunID: c.RunID, LaneID: c.LaneID, Reason: reasonVerifyTriage,
		Detail: "Repeated verifier finding on unchanged candidate evidence:\n" + finding +
			"\nThe operator moves: " + faults.VerifyTriageCommand(l.cfg.Store, c.ItemID, c.RunID, "")}
}

// legacyVerifyRepeat recognizes the conflicts linked by pre-upgrade triage holds,
// in case an operator retries one before the drain has cleared it.
func legacyVerifyRepeat(c item.Conflict) bool {
	return (c.Status == "raised" || c.Status == "awaiting" || c.Status == "owner") &&
		c.RunID != "" && strings.HasPrefix(c.Text, fmt.Sprintf("%s run %s ended (refused at %s)", IdenticalRepeatPrefix, c.RunID, RefusalVerifyNotDone))
}

// Release count-only holds recorded by older drains; do not manufacture holds
// from historical refusals or clear an actual repeated-finding hold.
func (l *Loop) releaseCountedVerifyHolds(ctx context.Context, s *store.Store) error {
	var found bool
	const query = `WITH latest AS (
 SELECT MAX(seq) AS seq FROM events WHERE kind IN (?,?) AND object_type='item'
 AND json_extract(payload,'$.reason')=? GROUP BY object_id
) SELECT e.payload FROM latest JOIN events e ON e.seq=latest.seq
 WHERE e.kind=? AND json_extract(e.payload,'$.detail') LIKE 'Three verifier refusals:%'`
	args := []any{itemFaultKind, itemFaultClearedKind, reasonVerifyTriage, itemFaultKind}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow("SELECT EXISTS("+query+")", args...).Scan(&found)
	}); err != nil || !found {
		return err
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var holds []ItemFault
		for rows.Next() {
			var raw []byte
			var f ItemFault
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &f); err != nil {
				return err
			}
			holds = append(holds, f)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for _, f := range holds {
			if err := clearItemFault(tx, f, l.cfg.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

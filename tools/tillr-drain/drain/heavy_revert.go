// Architecture and invariants: docs/reference/trunk-proof-quarantine-cascade.md
package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/graphpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/graphwire"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/graphstore"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const revertBy = "tillr-drain"

// openFixerForLanding answers the unresolved trunk fixer for landing, or "" when none is open.
func (l *Loop) openFixerForLanding(ctx context.Context, landing string) (string, error) {
	if l.cfg.Store == "" || landing == "" {
		return "", nil
	}
	fixerID := TrunkFixerID(landing)
	found := ""
	err := l.readStore(ctx, func(r *store.Reader) error {
		declared, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		var state string
		err = r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, fixerID).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "no such table") {
			return nil
		}
		if err != nil {
			return err
		}
		if !finishedState(declared.Parsed, state) {
			found = fixerID
		}
		return nil
	})
	return found, err
}

// landingRecord reads the landing row that made trunk commit sha.
func (l *Loop) landingRecord(ctx context.Context, sha string) (landingOf, bool, error) {
	var of landingOf
	found := false
	err := l.readStore(ctx, func(r *store.Reader) error {
		shas, err := landingShas(r, sha)
		if err != nil {
			return err
		}
		in, args := heavy.InList(shas)
		var hasKind int
		_ = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasKind)
		if hasKind != 0 {
			err = r.QueryRow(`SELECT item_id, run_id, COALESCE(kind, 'final'), COALESCE(head_sha, '') FROM landings WHERE trunk_after IN `+in+` AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`, args...).Scan(&of.ItemID, &of.RunID, &of.Kind, &of.HeadSHA)
		} else {
			of.Kind = "final"
			err = r.QueryRow(`SELECT item_id, run_id, COALESCE(head_sha, '') FROM landings WHERE trunk_after IN `+in+` AND result = 'landed' ORDER BY event_seq DESC LIMIT 1`, args...).Scan(&of.ItemID, &of.RunID, &of.HeadSHA)
		}
		if errors.Is(err, sql.ErrNoRows) || err != nil && strings.Contains(err.Error(), "no such table") {
			return nil
		}
		found = err == nil
		return err
	})
	return of, found, err
}

// landedDependents answers the landed items that declare a prerequisite (blocked_by) dependency on itemID.
func (l *Loop) landedDependents(ctx context.Context, itemID string) ([]string, error) {
	var out []string
	err := l.readStore(ctx, func(r *store.Reader) error {
		query := `SELECT e.item_id FROM item_edges e JOIN items i ON i.item_id = e.item_id WHERE e.blocked_by = ? AND i.state = ? AND COALESCE(NULLIF(e.kind, ''), '` + item.EdgeKindBlockedBy + `') = '` + item.EdgeKindBlockedBy + `' ORDER BY e.item_id`
		rows, err := r.Query(query, itemID, StateLanded)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				return nil
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

func (l *Loop) readStore(ctx context.Context, fn func(*store.Reader) error) error {
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.ReadTx(ctx, fn)
}

// heavyLog is the declaration log the proof of tip wrote for check id, or "".
func (l *Loop) heavyLog(tip, id string) string {
	safe := strings.ReplaceAll(id, "/", "-")
	for _, suffix := range []string{".triage.log", ".log"} {
		matches, _ := filepath.Glob(filepath.Join(l.cfg.LaneRoot, ".rolling", "logs", tip, "*-"+safe+suffix))
		if len(matches) > 0 {
			sort.Strings(matches)
			return matches[len(matches)-1]
		}
	}
	return ""
}

// heavySelectors keeps a legacy check's replay selector beside its id, so the item's
// next gate can run it after a loop restart has emptied the runner's memory.
func (l *Loop) heavySelectors(ids []string) map[string]string {
	source, ok := l.cfg.Steps.(interface{ HeavySelector(string) string })
	if !ok {
		return nil
	}
	out := map[string]string{}
	for _, id := range ids {
		if selector := source.HeavySelector(id); selector != "" {
			out[id] = selector
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (l *Loop) resolveFixersClearedByChecks(ctx context.Context, repairedCommit string, ids []string, reason string) error {
	if l.cfg.Store == "" || repairedCommit == "" || len(ids) == 0 {
		return nil
	}
	covered := make(map[string]bool, len(ids))
	for _, id := range ids {
		covered[strings.TrimSpace(id)] = true
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	at := l.cfg.Now().UTC()
	resolved := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT i.item_id,i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'fixer-main-%' AND c.criterion_id='trunk-green'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, state, text string
			if err := rows.Scan(&id, &state, &text); err != nil {
				return err
			}
			if finishedState(declared.Parsed, state) {
				continue
			}
			checks := fixer.FixerRecordedChecks(text)
			if len(checks) == 0 {
				continue
			}
			allCovered := true
			for _, check := range checks {
				if !covered[check] {
					allCovered = false
					break
				}
			}
			if !allCovered {
				continue
			}
			var already bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.green')=?)`, FixerProvedKind, id, repairedCommit).Scan(&already); err != nil {
				return err
			}
			if !already {
				if err := appendEffect(tx, FixerProvedKind, id, fixerProof{FixerItem: id, Green: repairedCommit, ProvedAt: at.Format("2006-01-02T15:04:05.000Z"), Checks: checks}, at); err != nil {
					return err
				}
			}
			if state != StateInProgress {
				if _, err := item.SetStateWithReceipt(ctx, tx, id, StateResolvedElsewhere, at, item.MoveReceipt{Reason: reason, By: Utility, ResolvesVia: "commit:" + repairedCommit}); err != nil {
					return err
				}
			}
			resolved = true
		}
		return rows.Err()
	})
	_ = s.Close()
	if err == nil && resolved {
		if err := recordTrunkRepair(ctx, l.cfg.Root, repairedCommit, reason); err != nil {
			return err
		}
	}
	return err
}

// returnReverted sends a reverted landing's item back to its worker.
// appendRevert records legacy revert evidence without invoking automatic remediation.
func (l *Loop) appendRevert(ctx context.Context, p revertPayload, ending *refusalPayload) error {
	if p.Result == "not-possible" && len(p.RepairedChecks) == 0 && len(p.Checks) > 0 {
		p.RepairedChecks = toRepairedChecks(p.Checks)
	}
	body, err := json.Marshal(p)
	if err != nil {
		return Internalf("encoding the %s payload: %v", RevertKind, err)
	}
	var evidence refusalEvidence
	var endingCopy *refusalPayload
	if ending != nil && p.RunID != "" {
		evidence = l.readRefusalEvidence(p.RunID, *ending)
		cp := *ending
		cp.RefusalCauses = computeRefusalCauses(cp)
		l.attachMechanicReadings(ctx, &cp)
		endingCopy = &cp
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	landing := p.Landing
	var landingAnswer *landingAnswerPublication
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var done int
		if err := tx.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='landing' AND object_id=? AND json_extract(payload,'$.result')='reverted'`, RevertKind, landing).Scan(&done); err != nil {
			return err
		}
		if done > 0 {
			return nil
		}
		if _, err := tx.Append(event.Event{Kind: RevertKind, ObjectType: "landing", ObjectID: &landing, Payload: body, At: at}); err != nil {
			return Internalf("appending the %s event: %v", RevertKind, err)
		}
		if endingCopy == nil {
			return nil
		}
		raw, err := json.Marshal(endingCopy)
		if err != nil {
			return Internalf("encoding the %s payload: %v", RefusalKind, err)
		}
		run := p.RunID
		if _, err := tx.Append(event.Event{Kind: RefusalKind, ObjectType: "run", ObjectID: &run, Payload: raw, At: at}); err != nil {
			return Internalf("appending the %s event: %v", RefusalKind, err)
		}
		if err := recordLandingCallLanding(tx, p.RunID, p.Landing, at); err != nil {
			return err
		}
		var answerErr error
		landingAnswer, answerErr = l.answerLandingRefusal(tx, Candidate{RunID: p.RunID, HeadSHA: p.Revert, BaseSHA: p.Tip}, *ending, evidence, at)
		return answerErr
	}); err != nil {
		return err
	}
	if err := publishLandingAnswer(landingAnswer); err != nil {
		return err
	}
	const droppedRevert = "dropped"
	switch p.Result {
	case "reverted", droppedRevert:
		repaired := p.Tip
		if p.Result == "reverted" && p.Revert != "" {
			repaired = p.Revert
		}
		return l.resolveFixersClearedByChecks(ctx, repaired, p.Checks, "automatic "+p.Result+" cleared the failing trunk checks")
	}
	return nil
}

func (l *Loop) fixerQuarantinedAtTip(ctx context.Context, r *store.Reader, fixerID string) (bool, error) {
	if l.cfg.Root == "" || !IsTrunkFixer(fixerID) {
		return false, nil
	}
	var text string
	if err := r.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, fixerID).Scan(&text); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	checks := fixer.FixerRecordedChecks(text)
	if len(checks) == 0 {
		return false, nil
	}
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil || tip == "" {
		return false, err
	}
	cfg, err := settings.Read(l.cfg.Root)
	if err != nil {
		return false, err
	}
	list, err := disabledListAt(ctx, l.cfg.Root, tip, filepath.ToSlash(cfg.DisabledTestsPath()))
	if err != nil {
		return false, err
	}
	disabled := map[string]bool{}
	for _, entry := range list.Disabled {
		disabled[entry.Selector] = true
	}
	for _, check := range checks {
		if !strings.HasPrefix(check, goTestPrefix) || !disabled[check] {
			return false, nil
		}
	}
	declared, err := definition.ForReader(r)
	if err != nil {
		return false, err
	}
	rows, err := r.Query(`SELECT i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'repair-disabled-%' AND c.criterion_id='trunk-green'`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var state, repairText string
		if err := rows.Scan(&state, &repairText); err != nil {
			return false, err
		}
		if finishedState(declared.Parsed, state) {
			continue
		}
		allCovered := true
		for _, check := range checks {
			if !mechanicjob.Covers(repairText, check) && !slices.Contains(fixer.FixerRecordedChecks(repairText), check) {
				allCovered = false
				break
			}
		}
		if allCovered {
			return true, nil
		}
	}
	return false, rows.Err()
}

// quarantineReasonPrefix opens the closing receipt reason that resolveFixersDisabledByQuarantine
// writes. quarantineClosed reads it back, so a quarantine closure is told apart from a fix.
const quarantineReasonPrefix = "quarantine at "

// repairDisabledJob is an open repair-disabled-* job and its recorded criteria text.
type repairDisabledJob struct {
	id, text string
}

// openRepairDisabledJobs returns every open repair-disabled-* job in item order.
func openRepairDisabledJobs(r *store.Reader, def definition.Definition) ([]repairDisabledJob, error) {
	rows, err := r.Query(`SELECT i.item_id,i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'repair-disabled-%' AND c.criterion_id='trunk-green' ORDER BY i.item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repairDisabledJob
	for rows.Next() {
		var id, state, text string
		if err := rows.Scan(&id, &state, &text); err != nil {
			return nil, err
		}
		if finishedState(def, state) {
			continue
		}
		out = append(out, repairDisabledJob{id: id, text: text})
	}
	return out, rows.Err()
}

// coveringRepairJobs names each open repair job that keeps at least one of checks under
// repair. Together the named jobs cover the checks that a quarantine disabled across one
// or several landings.
func coveringRepairJobs(jobs []repairDisabledJob, checks []string) []string {
	var ids []string
	for _, job := range jobs {
		recorded := fixer.FixerRecordedChecks(job.text)
		for _, check := range checks {
			if mechanicjob.Covers(job.text, check) || slices.Contains(recorded, check) {
				ids = append(ids, job.id)
				break
			}
		}
	}
	return ids
}

// resolveFixersDisabledByQuarantine closes each open trunk fixer whose recorded go-test
// checks are all disabled by the list as it stands at disableCommit, when at least one of
// them is newly listed by this quarantine. Coverage is judged over the whole list, not only
// the new entries, so a fixer whose checks were disabled across several quarantine commits
// closes when the last of them lands. The receipt names every check it covers and each open
// repair-disabled job that keeps them under repair. A quarantined
// check is neither green nor blocking, so this records no fixer-proved event and writes no
// trunk-repair.json; closing the fixer is what releases its waiters (repairedTrunkWaiter).
func (l *Loop) resolveFixersDisabledByQuarantine(ctx context.Context, disableCommit string, list disabledtests.List, added []disabledtests.Entry) error {
	if l.cfg.Store == "" || disableCommit == "" || len(added) == 0 {
		return nil
	}
	disabled := make(map[string]bool, len(list.Disabled))
	for _, entry := range list.Disabled {
		if strings.HasPrefix(entry.Selector, goTestPrefix) {
			disabled[entry.Selector] = true
		}
	}
	newly := make(map[string]bool, len(added))
	for _, entry := range added {
		if strings.HasPrefix(entry.Selector, goTestPrefix) {
			newly[entry.Selector] = true
		}
	}
	if len(newly) == 0 {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		repairs, err := openRepairDisabledJobs(tx.Reader(), declared.Parsed)
		if err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT i.item_id,i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'fixer-main-%' AND c.criterion_id='trunk-green'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		type closing struct{ id, reason string }
		var closings []closing
		for rows.Next() {
			var id, state, text string
			if err := rows.Scan(&id, &state, &text); err != nil {
				return err
			}
			if state == StateInProgress || finishedState(declared.Parsed, state) {
				continue
			}
			checks := fixer.FixerRecordedChecks(text)
			if len(checks) == 0 {
				continue
			}
			covered, touched := true, false
			for _, check := range checks {
				if !strings.HasPrefix(check, goTestPrefix) || !disabled[check] {
					covered = false
					break
				}
				touched = touched || newly[check]
			}
			if !covered || !touched {
				continue
			}
			reason := quarantineReasonPrefix + disableCommit + " disabled every check this job names (" + strings.Join(checks, ", ") + "); the job is covered by the quarantine"
			if jobs := coveringRepairJobs(repairs, checks); len(jobs) > 0 {
				reason += "; open repair-disabled job: " + strings.Join(jobs, ", ")
			}
			closings = append(closings, closing{id, reason})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		rows.Close()
		for _, c := range closings {
			if _, err := item.SetStateWithReceipt(ctx, tx, c.id, StateResolvedElsewhere, at, item.MoveReceipt{Reason: c.reason, By: Utility, ResolvesVia: "commit:" + disableCommit}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (l *Loop) returnReverted(ctx context.Context, of landingOf, landing, revertCommit string, ids []string, detail string) error {
	if of.Kind == "early" {
		state, _, err := l.terminalItemState(ctx, of.ItemID)
		if err == nil && state != StateLanded {
			if wErr := l.withdrawRevertedVerdicts(ctx); wErr != nil {
				return wErr
			}
			return l.handleEarlyCutRevert(ctx, of, landing, revertCommit, ids, detail)
		}
	}
	step, ok := l.cfg.Steps.(ItemReturnStep)
	if !ok {
		return Usagef("the configured steps cannot move a landed item back into the queue")
	}
	if err := step.ReturnLanded(ctx, of.ItemID, of.RunID, "landing "+landing+" reverted: "+strings.Join(ids, ", ")+" failed on the trunk from it on"); err != nil {
		return err
	}
	// The revert withdraws what the landing settled (revert_withdraw.go); the next document
	// sync repairs a withdrawal that did not commit here.
	return l.withdrawRevertedVerdicts(ctx)
}

// ReturnLanded moves a landed item to the queue through the item face, with a receipt.
func (s *ProcessSteps) ReturnLanded(ctx context.Context, itemID, runID, reason string) error {
	return s.itemState(ctx, itemID, runID, StateInQueue, []string{"--reason", reason, "--by", revertBy})
}

// requiredChecks are the full-suite checks a returned item's gate must include: those a
// revert of its landing named, until the item lands again.
func (l *Loop) requiredChecks(ctx context.Context, itemID string) ([]string, map[string]string, error) {
	var ids []string
	selectors := map[string]string{}
	seen := map[string]bool{}
	err := l.readStore(ctx, func(r *store.Reader) error {
		var hasKind int
		_ = r.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('landings') WHERE name = 'kind')`).Scan(&hasKind)
		finalFilter := ""
		if hasKind != 0 {
			finalFilter = " AND COALESCE(kind, 'final') = 'final'"
		}
		var after int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(event_seq), 0) FROM landings WHERE item_id = ? AND result = 'landed'`+finalFilter, itemID).Scan(&after); err != nil {
			if strings.Contains(err.Error(), "no such table") {
				after = 0
			} else {
				return err
			}
		}
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_type = 'run' AND seq > ? AND json_extract(payload, '$.step') = ? AND json_extract(payload, '$.item_id') = ? ORDER BY seq`, RefusalKind, after, RefusalReverted, itemID)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				return nil
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p refusalPayload
			if err := json.Unmarshal(raw, &p); err != nil {
				return err
			}
			for _, id := range p.FailingChecks {
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			for id, selector := range p.Selectors {
				selectors[id] = selector
			}
		}
		return rows.Err()
	})
	if err == nil && l.cfg.Store != "" {
		if g, gerr := (graphwire.Writer{Path: l.cfg.Store}).ReadGraph(ctx, itemID); gerr == nil {
			for _, nid := range g.NodeIDs() {
				n := g.Nodes[nid]
				activeRevert := (n.Kind == graphstore.KindResume && n.Rule == "row-22") || (n.Kind == graphstore.KindWork && n.Rule == "mechanic-remedy")
				activeGate := n.Kind == graphstore.KindGateRun && n.CurrentState() != graphstore.StateDone
				if activeRevert && hasSubsequentLandedAttempt(g, nid) {
					activeRevert = false
				}
				if activeRevert || activeGate {
					for _, line := range strings.Split(n.Brief, "\n") {
						if cid, ok := strings.CutPrefix(strings.TrimSpace(line), "check:"); ok && cid != "" && !seen[cid] {
							seen[cid] = true
							ids = append(ids, cid)
						}
					}
				}
			}
		}
	}
	return ids, selectors, err
}

func hasSubsequentLandedAttempt(g graphstore.Graph, start graphstore.NodeID) bool {
	seen := map[graphstore.NodeID]bool{start: true}
	queue := []graphstore.NodeID{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, e := range g.Edges {
			if e.From != cur || (e.Type != graphstore.EdgeAfter && e.Type != graphstore.EdgeResumes) || seen[e.To] {
				continue
			}
			seen[e.To] = true
			next, ok := g.Nodes[e.To]
			if !ok {
				continue
			}
			if next.Kind == graphstore.KindLandAttempt && next.Ending != nil && next.Ending.Cause == "landed" && next.Brief != graphpolicy.EarlyLanding {
				return true
			}
			queue = append(queue, e.To)
		}
	}
	return false
}

// judgeRequired runs a returned item's required checks after its fast gate passed, and
// attaches the replay evidence and answers the refusal detail when one fails. A check
// that answers no verdict is not red: the heavy proof after the landing judges it.
func (l *Loop) judgeRequired(ctx context.Context, candidate *Candidate) (string, error) {
	ids, selectors, err := l.requiredChecks(ctx, candidate.ItemID)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	step, ok := l.cfg.Steps.(RequiredCheckStep)
	if !ok {
		l.reportf("loop: %s must pass %s, but the configured steps cannot run a full-suite check at the gate\n", candidate.ItemID, strings.Join(ids, ","))
		return "", nil
	}
	failed := []string{}
	for _, id := range ids {
		finish := l.trackPressureActivity(&l.activity.otherGates)
		check, err := step.JudgeRequired(withRequiredChange(ctx, candidate.BaseSHA, candidate.HeadSHA), candidate.Worktree, id, selectors[id])
		finish()
		if err != nil {
			if ctx.Err() != nil {
				return "", err
			}
			l.reportf("loop: %s required check %s gave no verdict: %v\n", candidate.ItemID, id, err)
			continue
		}
		classified := classifyCheckFromContext(ctx, checkresult.Observation{
			Check:    id,
			Commit:   candidate.HeadSHA,
			Worktree: candidate.Worktree,
			Source:   checkresult.HeavyCheckWord,
			Word:     check.Result,
		})
		switch classified.Outcome {
		case checkresult.Pass:
			l.reportf("loop: %s required check %s passes\n", candidate.ItemID, id)
		case checkresult.Fail:
			text := id + " failed"
			if detail := strings.TrimSpace(check.Detail); detail != "" {
				text += ":\n" + heavyBrief(detail)
			}
			evidence := l.keepRequiredFailure(*candidate, id, check)
			if evidence.LogRef != "" {
				text += "\nrequired replay log: " + evidence.LogRef
			} else {
				text += "\nrequired replay output could not be retained"
			}
			candidate.RequiredFailures = append(candidate.RequiredFailures, evidence)
			failed = append(failed, text)
		default:
			l.reportf("loop: %s required check %s answered %s, not a verdict: %s\n", candidate.ItemID, id, check.Result, heavyBrief(check.Detail))
		}
	}
	if len(failed) == 0 {
		return "", nil
	}
	return "the gate passed, but this item's landing was reverted for a full-suite check, and its candidate must pass that check before it lands: " + strings.Join(failed, "\n\n"), nil
}

// keepRequiredFailure keeps the replay's own output beside the run, independent of
// the rolling proof's logs and the passing fast-gate verdict.
func (l *Loop) keepRequiredFailure(candidate Candidate, id string, check HeavyCheck) EndingCheck {
	evidence := EndingCheck{CheckID: id}
	logDir := filepath.Join(RunDir(l.cfg.Root, candidate.RunID), "logs")
	name := fmt.Sprintf("required-%02d-%s", len(candidate.RequiredFailures), sanitizeLogComponent(id))
	for _, src := range []string{check.LogRef, check.LogPath} {
		suffix := ".log"
		if strings.HasSuffix(src, ".triage.log") {
			suffix = ".triage.log"
		}
		if kept, ok := copyLogWithWhole(candidate.Worktree, src, logDir, name+suffix); ok {
			evidence.LogRef = kept
			break
		}
	}
	if evidence.LogRef == "" && check.Detail != "" {
		path := filepath.Join(logDir, name+".log")
		if err := os.MkdirAll(logDir, 0o755); err == nil && os.WriteFile(path, []byte(check.Detail), 0o644) == nil {
			evidence.LogRef = path
		}
	}
	if output, err := os.ReadFile(evidence.LogRef); err == nil {
		evidence.Digest = evidenceDigest(string(output), candidate.RunID)
		evidence.Failing = readTriageString(string(output))
	}
	// A focused Go replay already has the failing test in its package-qualified ID.
	if len(evidence.Failing) == 0 && strings.HasPrefix(id, goTestPrefix) {
		if parts := strings.SplitN(strings.TrimPrefix(id, goTestPrefix), ":", 3); len(parts) == 3 {
			evidence.Failing = []FailingCheck{{ID: id, Cases: []FailingCase{{Name: parts[2]}}}}
		}
	}
	return evidence
}

// HeavySelector is a legacy check's kind:label replay selector, when a proof recorded it.
func (s *ProcessSteps) HeavySelector(id string) string {
	if value, ok := s.heavyReplaySelectors.Load(id); ok {
		return value.(string)
	}
	return ""
}

type requiredChangeKey struct{}
type requiredChange struct{ base, head string }

func withRequiredChange(ctx context.Context, base, head string) context.Context {
	return context.WithValue(ctx, requiredChangeKey{}, requiredChange{base, head})
}

// JudgeRequired judges one check in dir without the heavy runner's lock.
func (s *ProcessSteps) JudgeRequired(ctx context.Context, dir, id, selector string) (HeavyCheck, error) {
	if selector != "" {
		if _, known := s.heavyReplaySelectors.Load(id); !known {
			s.heavyReplaySelectors.Store(id, selector)
		}
	}
	change, _ := ctx.Value(requiredChangeKey{}).(requiredChange)
	ctx = s.classifyCtx(context.WithValue(ctx, heavyUnownedKey{}, true))
	checks, err := gatespans.JudgeRequired(ctx, s.heavyJudgeConfig(), dir, id, change.base, change.head)
	if err != nil {
		return HeavyCheck{}, err
	}
	if len(checks) != 1 || checks[0].CheckID != id {
		return HeavyCheck{}, Externalf("required check %s gave no verdict", id)
	}
	return checks[0], nil
}

// checksStillRedAtTip keeps the checks that still fail on the trunk tip and drops the ones a
// later landing already repaired. A trunk proof judges the commit it started on; by the time
// it reports, the trunk may have moved, so a failure it found can be gone. A check that
// passes on the tip is neither disabled nor given a trunk fixer. When the proof was of the
// tip, or the tip cannot be judged, every check is kept: nothing is dropped on a guess.
func (l *Loop) checksStillRedAtTip(ctx context.Context, proved string, checks []HeavyCheck) ([]HeavyCheck, error) {
	step, ok := l.cfg.Steps.(HeavyStep)
	if !ok || len(checks) == 0 || l.cfg.Root == "" {
		return checks, nil
	}
	tip, err := heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	if err != nil || tip == strings.TrimSpace(proved) {
		return checks, nil
	}
	runner := HeavyRunner{
		Root:  l.cfg.Root,
		Work:  filepath.Join(l.cfg.LaneRoot, ".rolling", "worktree-tip-replay"),
		Trunk: l.trunkRef(),
		Judge: func(jctx context.Context, dir, only string) ([]HeavyCheck, error) {
			return step.JudgeHeavy(context.WithValue(jctx, heavyUnownedKey{}, true), dir, only)
		},
		Progress:                 func(line string) { l.reportf("%s", line) },
		Now:                      l.cfg.Now,
		WithWorktreeRegistryLock: withWorktreeRegistryLock,
		UnlockRegisteredWorktree: unlockRegisteredWorktree,
	}
	if runner.Now == nil {
		runner.Now = time.Now
	}
	var kept []HeavyCheck
	for _, check := range checks {
		finish := l.trackPressureActivity(&l.activity.otherGates)
		red, err := runner.Replay(ctx, tip, check.CheckID, "does the proof failure still fail on the tip")
		finish()
		if err != nil {
			if ctx.Err() != nil || cleanupLost(err) {
				return nil, err
			}
			kept = append(kept, check)
			continue
		}
		if red {
			kept = append(kept, check)
			continue
		}
		l.reportf("loop: heavy %s failed the proof of %s but passes on the trunk tip %s: a later landing repaired it, so it is neither disabled nor given a trunk fixer\n", check.CheckID, shortSHA(proved), shortSHA(tip))
	}
	return kept, nil
}

// landDisabledTests lands one commit on the trunk tip that adds the tests a trunk proof
// disabled to the tracked disabled list, through the fast gate and the lander like a
// revert, so it has a landing row binding the verdict to the tree. The proved pointer does
// not wait for it. A refusal or a failure is reported and loses nothing: the tests stay
// disabled in the proof that found them, and a later proof disables a still-failing one
// again. Only a stop is an error.
func (l *Loop) landDisabledTests(ctx context.Context, run HeavyRun) error {
	if len(disabledByRun(run)) == 0 {
		return nil
	}
	if skip, err := isTrunkProofDisableCommit(ctx, l.cfg.Root, run.TipSHA); err == nil && skip {
		l.reportf("loop: heavy %s is itself a trunk-proof disable commit; refusing cascading disable commit\n", shortSHA(run.TipSHA))
		return nil
	}
	var withDisabled []HeavyCheck
	for _, check := range run.Checks {
		if len(check.Disabled) > 0 {
			withDisabled = append(withDisabled, check)
		}
	}
	live, err := l.checksStillRedAtTip(ctx, run.TipSHA, withDisabled)
	if err != nil {
		return err
	}
	live, err = l.linkMatchingOpenFixers(ctx, run.TipSHA, live)
	if err != nil {
		return err
	}
	run.Checks = live
	disabled := disabledByRun(run)
	if len(disabled) == 0 {
		return nil
	}
	// The job comes first (design D-TPF9): by the time the list commit is visible to a
	// sync, the job already covers its selectors, and a list commit that fails to land
	// still leaves them covered.
	if err := l.fileMechanicJob(ctx, run, disabled); err != nil {
		return err
	}
	fail := func(format string, args ...any) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l.reportf("loop: heavy %s disabled %d failed tests but could not list them: %s\n", shortSHA(run.TipSHA), len(disabled), fmt.Sprintf(format, args...))
		return nil
	}
	if l.cfg.LaneRoot == "" {
		return fail("the disable worktree root is not configured")
	}
	l.heavyState.RevertMu.Lock()
	defer l.heavyState.RevertMu.Unlock()
	tip, err := heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	if err != nil {
		return fail("reading %s: %v", l.trunkRef(), err)
	}
	work, releaseWork, err := l.acquireDetachedWorktree(ctx, tip)
	if err != nil {
		return fail("checking out %s: %v", shortSHA(tip), err)
	}
	defer releaseWork()
	cfg, err := settings.Read(work)
	if err != nil {
		return fail("reading settings at %s: %v", shortSHA(tip), err)
	}
	path := filepath.Join(work, filepath.FromSlash(cfg.DisabledTestsPath()))
	list, err := disabledtests.Load(path)
	if err != nil {
		return fail("the disabled list at %s: %v", shortSHA(tip), err)
	}
	entries := make([]disabledtests.Entry, 0, len(disabled))
	for _, d := range disabled {
		entries = append(entries, disabledtests.Entry{Selector: d.Selector, Source: disabledtests.SourceTrunkProof, FailedOn: run.TipSHA, FirstLine: d.FirstLine})
	}
	next, added := list.Add(entries)
	if len(added) == 0 {
		return nil
	}
	data, err := next.Marshal()
	if err != nil {
		return fail("%v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fail("%v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fail("%v", err)
	}
	var body strings.Builder
	for _, e := range added {
		body.WriteString("- " + e.Selector)
		if e.FirstLine != "" {
			body.WriteString(": " + e.FirstLine)
		}
		body.WriteString("\n")
	}
	message := fmt.Sprintf("chore(gate): disable tests that failed the trunk proof of %s\n\n%s\n%s: trunk-proof %s\n", shortSHA(run.TipSHA), body.String(), DisableTrailer, run.TipSHA)
	if _, err := heavyGitOutput(ctx, work, "add", "--", filepath.ToSlash(cfg.DisabledTestsPath())); err != nil {
		return fail("staging the list: %v", err)
	}
	if _, err := heavyGitOutput(ctx, work, "commit", "-q", "-m", message); err != nil {
		return fail("committing the list: %v", err)
	}
	head, err := heavyGitOutput(ctx, work, "rev-parse", "HEAD")
	if err != nil {
		return fail("%v", err)
	}
	candidate := Candidate{ItemID: DisableItemID(run.TipSHA), LaneID: "disable", RunID: "run-disable-" + shortSHA(run.TipSHA) + "-" + shortSHA(tip), Worktree: work, BaseSHA: tip, HeadSHA: head}
	if l.cfg.Steps == nil {
		return fail("the fast gate could not judge the list change: no step runner configured")
	}
	gate, err := l.runStepsGate(ctx, candidate)
	if err != nil {
		return fail("the fast gate could not judge the list change: %v", err)
	}
	if gate.Outcome != GatePassed && gate.Outcome != GatePassedInherited {
		detail := gate.Outcome
		if len(gate.FailingChecks) > 0 {
			detail += " (" + strings.Join(gate.FailingChecks, ", ") + ")"
		}
		return fail("the fast gate did not pass the list change: %s", detail)
	}
	if candidate.ObservedTrunk, err = heavyGitOutput(ctx, l.cfg.Root, "rev-parse", l.trunkRef()); err != nil {
		return fail("%v", err)
	}
	landed, err := l.landWithActions(ctx, candidate)
	if err != nil {
		return fail("the lander could not land the list change: %v", err)
	}
	if landed.Result != LandLanded {
		return fail("%s", landRefusalDetail(landed))
	}
	if err := l.resolveFixersDisabledByQuarantine(ctx, landed.TrunkAfter, next, added); err != nil {
		return err
	}
	l.reportf("loop: heavy %s disabled %d failed tests and listed them in %s\n", shortSHA(run.TipSHA), len(added), shortSHA(landed.TrunkAfter))
	return nil
}

// fileMechanicJob files the one repair job for the tests a trunk proof disabled, or extends
// the open job that already names them (design D-TPF6). The job is a trunk fixer, which
// dispatches ahead of ordinary items at repair priority, until the mechanic seat is
// built. Its id is the proof's tip, so a red check the same proof filed against that tip
// is the same job. A test an open job already names gains the new proof's evidence on
// that job; the rest go into one job for the proof. A failure to write the job is
// reported and loses nothing: the list commit still lands, and a later proof that finds
// an uncovered entry fails again.
func (l *Loop) fileMechanicJob(ctx context.Context, run HeavyRun, disabled []heavy.DisabledTest) error {
	if len(disabled) == 0 || l.cfg.Store == "" {
		return nil
	}
	fail := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		l.reportf("loop: heavy %s disabled %d failed tests but could not file their repair job: %v\n", shortSHA(run.TipSHA), len(disabled), err)
		return nil
	}
	proof := mechanicjob.Proof{Proved: run.TipSHA, Since: strings.TrimSpace(run.BaseSHA)}
	proof.Landings = l.landingsSince(ctx, proof.Since, run.TipSHA)
	failures := make([]mechanicjob.Failure, 0, len(disabled))
	for _, d := range disabled {
		failures = append(failures, mechanicjob.Failure{Selector: d.Selector, FirstLine: d.FirstLine, Output: d.Output})
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return fail(Incompatiblef("%v", err))
	}
	defer s.Close()
	var uncovered []mechanicjob.Failure
	var extended []string
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		uncovered, extended = nil, nil
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		jobs, err := l.openFixerTexts(tx, declared.Parsed)
		if err != nil {
			return err
		}
		byJob := map[string][]mechanicjob.Failure{}
		var order []string
		for _, f := range failures {
			covered := ""
			for _, job := range jobs {
				if mechanicjob.Covers(job.Text, f.Selector) || slices.Contains(fixer.FixerChecks(job.Text), f.Selector) {
					covered = job.ID
					break
				}
			}
			if covered == "" {
				uncovered = append(uncovered, f)
				continue
			}
			if len(byJob[covered]) == 0 {
				order = append(order, covered)
			}
			byJob[covered] = append(byJob[covered], f)
		}
		for _, id := range order {
			repeat := proof
			repeat.Failures = byJob[id]
			var text string
			if err := tx.QueryRow(`SELECT text FROM item_criteria WHERE item_id=? AND criterion_id='trunk-green'`, id).Scan(&text); err != nil {
				return err
			}
			if err := item.SetCriterionText(tx, id, "trunk-green", text+". "+mechanicjob.Extension(repeat)); err != nil {
				return err
			}
			extended = append(extended, id)
		}
		return nil
	})
	if err != nil {
		return fail(classifyWrite(err))
	}
	for _, id := range extended {
		l.reportf("loop: heavy %s disabled tests an open repair job already covers: extended %s\n", shortSHA(run.TipSHA), id)
	}
	if len(uncovered) == 0 {
		return nil
	}
	// File ONE deduplicated flake-repair item for all uncovered quarantined tests in this run.
	selectors := make([]string, 0, len(uncovered))
	for _, f := range uncovered {
		selectors = append(selectors, f.Selector)
	}
	runProof := proof
	runProof.Failures = uncovered
	section := mechanicjob.Section(runProof)
	fixerID := TrunkFixerID(run.TipSHA)
	id, err := l.fileSingleScopedFixer(ctx, fixerID, "", run.TipSHA, nil, selectors, GateOutcome{}, section, "")
	if err != nil {
		return fail(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		var state, text string
		if err := tx.QueryRow(`SELECT i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id=? AND c.criterion_id='trunk-green'`, id).Scan(&state, &text); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if finishedState(declared.Parsed, state) {
			return nil
		}
		var missing []mechanicjob.Failure
		for _, f := range uncovered {
			if !mechanicjob.Covers(text, f.Selector) {
				missing = append(missing, f)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		runProof.Failures = missing
		err = item.SetCriterionText(tx, id, "trunk-green", text+". "+mechanicjob.Section(runProof))
		return err
	})
	if err != nil {
		return fail(classifyWrite(err))
	}
	l.reportf("loop: heavy %s quarantined %d failed tests: their repair job is %s\n", shortSHA(run.TipSHA), len(uncovered), id)
	return nil
}

// openFixerTexts reads the unresolved trunk fixers' brief text in queue order.
func (l *Loop) openFixerTexts(tx *store.Tx, d definition.Definition) ([]openFixerText, error) {
	rows, err := tx.Query(`SELECT i.item_id,i.state,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE (i.item_id LIKE 'fixer-main-%' OR i.item_id LIKE 'repair-disabled-%') AND c.criterion_id='trunk-green' ORDER BY i.rank,i.item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []openFixerText
	for rows.Next() {
		var id, state, text string
		if err := rows.Scan(&id, &state, &text); err != nil {
			return nil, err
		}
		if !finishedState(d, state) {
			out = append(out, openFixerText{ID: id, Text: text})
		}
	}
	return out, rows.Err()
}

// landingsSince lists the first-parent landings in since..tip, one line each, newest first.
// It answers none when there is no earlier proved commit or the log cannot be read.
func (l *Loop) landingsSince(ctx context.Context, since, tip string) []string {
	since = strings.TrimSpace(since)
	if since == "" {
		return nil
	}
	out, err := l.git(ctx, l.cfg.Root, "log", "--first-parent", "--format=%h %s", since+".."+tip)
	if err != nil {
		return nil
	}
	var landings []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			landings = append(landings, line)
		}
	}
	return landings
}

func droppedRevertFor(ctx context.Context, storePath, landing string, ids []string) (string, error) {
	if storePath == "" || landing == "" || len(ids) == 0 {
		return "", nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", err
	}
	defer s.Close()
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var reason string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_type = 'landing' AND object_id = ? AND json_extract(payload, '$.result') = 'dropped' ORDER BY seq DESC`, RevertKind, landing)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				return nil
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p revertPayload
			if json.Unmarshal([]byte(raw), &p) != nil || p.Reason == "" {
				continue
			}
			seen := make(map[string]bool, len(p.Checks))
			for _, id := range p.Checks {
				seen[id] = true
			}
			allCovered := true
			for id := range want {
				if !seen[id] {
					allCovered = false
					break
				}
			}
			if allCovered {
				reason = p.Reason
				return nil
			}
		}
		return rows.Err()
	})
	return reason, err
}

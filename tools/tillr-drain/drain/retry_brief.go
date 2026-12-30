package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// acceptedBuildRetryCommand returns the exact `tillr drain retry` command AuthorizeRetry
// accepts for itemID's latest finished run (including any required --acknowledge flag),
// falling back to fallbackRunID when the store has no finished run row yet.
func acceptedBuildRetryCommand(r *store.Reader, itemID, fallbackRunID string) (string, error) {
	var (
		rec      run.Record
		exitCode sql.NullInt64
		refs     string
	)
	err := r.QueryRow(
		`SELECT run_id, backend, state, exit_code, artifact_refs
		   FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&rec.RunID, &rec.Backend, &rec.State, &exitCode, &refs)
	if errors.Is(err, sql.ErrNoRows) || rec.RunID == "" {
		return retryCommand(itemID, fallbackRunID, ""), nil
	}
	if err != nil {
		return "", readFailure(err)
	}
	if exitCode.Valid {
		code := int(exitCode.Int64)
		rec.ExitCode = &code
	}
	var artifactRefs []run.ArtifactRef
	if refs != "" {
		if err := json.Unmarshal([]byte(refs), &artifactRefs); err != nil {
			return "", readFailure(fmt.Errorf("decode artifact_refs for %s: %w", rec.RunID, err))
		}
	}
	judged, gateFailed, err := runNeedsGateFailedAck(r, rec.RunID)
	if err != nil {
		return "", err
	}
	class := ClassifyAttempt(rec, logTail(artifactRefs))
	return retryCommand(itemID, rec.RunID, acceptedAck(judged, gateFailed, class)), nil
}

// runLinkMissingHold returns the unanswered run ID, the `Why` explanation suffix, and
// the operator action string for an item held as `run-link-missing`. When the store has
// no finished run row at all (an item inserted directly without event history), runID is
// empty and the action directs the operator to record the item with `tillr item apply`.
func runLinkMissingHold(r *store.Reader, itemID, fallbackRunID string) (runID, whyDetail, moverAction string, err error) {
	conflicts, err := item.ReadConflictsForItems(r, []string{itemID})
	if err != nil {
		return "", "", "", readFailure(err)
	}
	if c, ok := conflicts[itemID]; ok && c.Status == "owner" && c.DesignRunID != "" && c.TriageVersion == "" {
		cmd := retryCommand(itemID, c.DesignRunID, "")
		return c.DesignRunID,
			"design run " + c.DesignRunID + " was never answered; use " + cmd,
			"supersede design run " + c.DesignRunID + " with " + cmd,
			nil
	}
	err = r.QueryRow(
		`SELECT run_id FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&runID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", "", readFailure(err)
	}
	if runID == "" {
		runID = fallbackRunID
	}
	if runID == "" {
		return "", "item history has no recorded run", "record the item with tillr item apply", nil
	}
	cmd, err := acceptedBuildRetryCommand(r, itemID, runID)
	if err != nil {
		return runID, "", "", err
	}
	return runID,
		"run " + runID + " was never answered; use " + cmd,
		"supersede run " + runID + " with " + cmd,
		nil
}

// runUnjudgedHold returns the held unjudged run ID, a `Why` explanation suffix naming
// the run and its terminal state/end_cause, and the exact retry command with
// `--acknowledge unjudged`.
func runUnjudgedHold(r *store.Reader, itemID, fallbackRunID string) (runID, whyDetail, moverAction string, err error) {
	var state, endCause string
	err = r.QueryRow(
		`SELECT run_id, state, COALESCE(end_cause, '') FROM runs WHERE item_id = ? AND state IN (?, ?, ?)
		  ORDER BY started_at DESC, event_seq DESC, rowid DESC LIMIT 1`,
		itemID, run.StateExited, run.StateFailedToStart, run.StateTimedOut,
	).Scan(&runID, &state, &endCause)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", "", readFailure(err)
	}
	if runID == "" {
		runID = fallbackRunID
	}
	if runID == "" {
		return "", "item history has no recorded unjudged run", "inspect item runs; tillr drain retry --help", nil
	}
	cmd := retryCommand(itemID, runID, RetryAckUnjudged)
	ending := state
	if endCause != "" {
		if ending != "" {
			ending += ", " + endCause
		} else {
			ending = endCause
		}
	}
	if ending != "" {
		whyDetail = fmt.Sprintf("run %s (%s) ended unjudged; use %s", runID, ending, cmd)
	} else {
		whyDetail = fmt.Sprintf("run %s ended unjudged; use %s", runID, cmd)
	}
	return runID, whyDetail, "authorize retry for run " + runID + ": " + cmd, nil
}

// itemGuidanceBrief renders any answered owner questions and operator retry reasons
// recorded for itemID so every subsequent node and judge brief carries them verbatim.
func itemGuidanceBrief(ctx context.Context, storePath, itemID, worktree string) (string, error) {
	if storePath == "" || itemID == "" {
		return "", nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", storeReadErr(readFailure(err))
	}
	defer s.Close()

	var (
		questionByRun     = map[string]string{}
		questionOrder     []string
		conflictByID      = map[string]item.Conflict{}
		conflictOrder     []string
		vantageAnsweredAt = map[string]time.Time{}
		designAnsweredAt  = map[string]time.Time{}
		buildRetries      []struct {
			RetryID         string
			SupersedesRunID string
			RequestedBy     string
			Reason          string
			RequestedAt     time.Time
		}
		designRetries []Retry
		itemDecisions []struct {
			DecisionID string
			Text       string
			DecidedBy  string
			DecidedAt  time.Time
		}
		latestJudgeFindings struct {
			RunID  string
			Detail string
		}
		leftUndoneInvalid bool
		latestAmendmentAt time.Time
	)

	recordQuestion := func(runID, q string) {
		q = strings.TrimSpace(q)
		if runID == "" || q == "" {
			return
		}
		if _, seen := questionByRun[runID]; !seen {
			questionOrder = append(questionOrder, runID)
		}
		questionByRun[runID] = q
	}

	err = s.ReadTx(ctx, func(r *store.Reader) error {
		cRows, err := r.Query(
			`SELECT payload, ts FROM events WHERE kind = 'item.conflict' AND object_id = ? ORDER BY seq ASC`,
			itemID,
		)
		if err != nil {
			return readFailure(err)
		}
		for cRows.Next() {
			var (
				payload []byte
				ts      int64
				c       item.Conflict
			)
			if err := cRows.Scan(&payload, &ts); err != nil {
				cRows.Close()
				return readFailure(err)
			}
			if err := json.Unmarshal(payload, &c); err != nil {
				cRows.Close()
				return readFailure(fmt.Errorf("decode item.conflict for %s: %w", itemID, err))
			}
			if c.ConflictID == "" {
				continue
			}
			if _, seen := conflictByID[c.ConflictID]; !seen {
				conflictOrder = append(conflictOrder, c.ConflictID)
			}
			conflictByID[c.ConflictID] = c
			report := workerConflictReport(c.Text)
			if obs := parseObstacle(report); obs.Kind == ObstacleOwner && obs.Field("QUESTION") != "" {
				recordQuestion(c.RunID, obs.Field("QUESTION"))
			} else if q := loopOwnerQuestion(c.Text); q != "" {
				recordQuestion(c.RunID, q)
			}
			if strings.Contains(c.Text, "refused at "+RefusalLeftUndoneInvalid) {
				leftUndoneInvalid = true
			}
			if c.QuestionRef != "" && c.AnswerHead != "" && (c.Status == "answered" || c.Status == "closed") {
				if _, ok := vantageAnsweredAt[c.ConflictID]; !ok {
					vantageAnsweredAt[c.ConflictID] = time.UnixMilli(ts).UTC()
				}
			}
			if c.QuestionRef == "" && c.TriageVersion == "" && c.WaitingOn == "build" && (c.Status == "answered" || c.Status == "closed") && (c.AnswerHead != "" || c.DesignRunID != "" || c.AnswerDetail != "") {
				if _, ok := designAnsweredAt[c.ConflictID]; !ok {
					designAnsweredAt[c.ConflictID] = time.UnixMilli(ts).UTC()
				}
			}
		}
		if err := cRows.Err(); err != nil {
			cRows.Close()
			return readFailure(err)
		}
		cRows.Close()

		hRows, err := r.Query(
			`SELECT payload FROM events WHERE kind = ? AND object_id = ? ORDER BY seq ASC`,
			obstacles.HeldKind, itemID,
		)
		if err != nil {
			return readFailure(err)
		}
		for hRows.Next() {
			var (
				payload []byte
				h       obstacles.Hold
			)
			if err := hRows.Scan(&payload); err != nil {
				hRows.Close()
				return readFailure(err)
			}
			if err := json.Unmarshal(payload, &h); err != nil {
				hRows.Close()
				return readFailure(fmt.Errorf("decode %s for %s: %w", obstacles.HeldKind, itemID, err))
			}
			if h.Kind == ObstacleOwner && h.Fields["QUESTION"] != "" {
				recordQuestion(h.RunID, h.Fields["QUESTION"])
			} else if h.Kind == ObstacleAccess && h.Reason != "" {
				recordQuestion(h.RunID, h.Reason)
			}
		}
		if err := hRows.Err(); err != nil {
			hRows.Close()
			return readFailure(err)
		}
		hRows.Close()

		rRows, err := r.Query(
			`SELECT retry_id, supersedes_run_id, requested_by, reason, requested_at
			   FROM retries WHERE item_id = ? ORDER BY requested_at ASC, rowid ASC`,
			itemID,
		)
		if err != nil {
			return readFailure(err)
		}
		for rRows.Next() {
			var (
				retryID, supersedes, by, reason string
				atMS                            int64
			)
			if err := rRows.Scan(&retryID, &supersedes, &by, &reason, &atMS); err != nil {
				rRows.Close()
				return readFailure(err)
			}
			buildRetries = append(buildRetries, struct {
				RetryID         string
				SupersedesRunID string
				RequestedBy     string
				Reason          string
				RequestedAt     time.Time
			}{
				RetryID:         retryID,
				SupersedesRunID: supersedes,
				RequestedBy:     by,
				Reason:          reason,
				RequestedAt:     time.UnixMilli(atMS).UTC(),
			})
		}
		if err := rRows.Err(); err != nil {
			rRows.Close()
			return readFailure(err)
		}
		rRows.Close()

		for _, br := range buildRetries {
			if _, ok := questionByRun[br.SupersedesRunID]; ok {
				continue
			}
			var refsRaw string
			err := r.QueryRow(`SELECT artifact_refs FROM runs WHERE run_id = ?`, br.SupersedesRunID).Scan(&refsRaw)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return readFailure(err)
			}
			var refs []run.ArtifactRef
			if refsRaw != "" {
				if err := json.Unmarshal([]byte(refsRaw), &refs); err != nil {
					return readFailure(fmt.Errorf("decode artifact_refs for %s: %w", br.SupersedesRunID, err))
				}
			}
			for _, ref := range refs {
				if ref.Kind != "report" || ref.Ref == "" {
					continue
				}
				raw, err := os.ReadFile(ref.Ref)
				if err != nil {
					continue
				}
				if obs := parseObstacle(string(raw)); obs.Kind == ObstacleOwner && obs.Field("QUESTION") != "" {
					recordQuestion(br.SupersedesRunID, obs.Field("QUESTION"))
				} else if obs.Kind == ObstacleAccess && obs.Field("MISSING") != "" {
					recordQuestion(br.SupersedesRunID, obstacles.NewHold(itemID, br.SupersedesRunID, obs.Kind, obs.Fields, nil, "", nil).Reason)
				}
			}
		}

		amendments, err := item.Amendments(r, itemID)
		if err != nil {
			return readFailure(err)
		}
		for _, amendment := range amendments {
			if amendment.CreatedAt.After(latestAmendmentAt) {
				latestAmendmentAt = amendment.CreatedAt
			}
		}

		dRows, err := r.Query(
			`SELECT payload, ts FROM events WHERE kind = ? AND json_extract(payload, '$.item_id') = ? ORDER BY seq ASC`,
			DesignRetryKind, itemID,
		)
		if err != nil {
			return readFailure(err)
		}
		for dRows.Next() {
			var (
				payload []byte
				ts      int64
				dr      Retry
			)
			if err := dRows.Scan(&payload, &ts); err != nil {
				dRows.Close()
				return readFailure(err)
			}
			if err := json.Unmarshal(payload, &dr); err != nil {
				dRows.Close()
				return readFailure(fmt.Errorf("decode %s for %s: %w", DesignRetryKind, itemID, err))
			}
			if dr.RequestedAt.IsZero() {
				dr.RequestedAt = time.UnixMilli(ts).UTC()
			} else {
				dr.RequestedAt = dr.RequestedAt.UTC()
			}
			designRetries = append(designRetries, dr)
		}
		if err := dRows.Err(); err != nil {
			dRows.Close()
			return readFailure(err)
		}
		dRows.Close()

		var leftUndoneRefusal bool
		err = r.QueryRow(
			`SELECT EXISTS(
			   SELECT 1 FROM events
			    WHERE kind = ? AND object_type = 'run'
			      AND json_extract(payload, '$.item_id') = ?
			      AND json_extract(payload, '$.step') = ?
			 )`,
			RefusalKind, itemID, RefusalLeftUndoneInvalid,
		).Scan(&leftUndoneRefusal)
		if err != nil {
			return readFailure(err)
		}
		leftUndoneInvalid = leftUndoneInvalid || leftUndoneRefusal

		err = r.QueryRow(
			`SELECT COALESCE(object_id, ''), COALESCE(json_extract(payload, '$.detail'), '')
			   FROM events
			  WHERE kind = ? AND object_type = 'run' AND json_valid(payload)
			    AND json_extract(payload, '$.item_id') = ?
			    AND json_extract(payload, '$.step') IN (?, ?)
			    AND COALESCE(json_extract(payload, '$.detail'), '') <> ''
			  ORDER BY seq DESC LIMIT 1`,
			RefusalKind, itemID, RefusalVerifyNotDone, ReasonEvalFailed,
		).Scan(&latestJudgeFindings.RunID, &latestJudgeFindings.Detail)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return readFailure(err)
		}

		decRows, err := r.Query(
			`SELECT decision_id, text, COALESCE(scope_ref, ''), decided_by, decided_at
			   FROM decisions WHERE scope_kind = 'items' AND status = 'active'
			  ORDER BY decided_at ASC, rowid ASC`,
		)
		if err != nil {
			return readFailure(err)
		}
		for decRows.Next() {
			var (
				decID, text, scopeRef, by string
				atMS                      int64
			)
			if err := decRows.Scan(&decID, &text, &scopeRef, &by, &atMS); err != nil {
				decRows.Close()
				return readFailure(err)
			}
			if !scopeRefNamesItem(scopeRef, itemID) {
				continue
			}
			itemDecisions = append(itemDecisions, struct {
				DecisionID string
				Text       string
				DecidedBy  string
				DecidedAt  time.Time
			}{
				DecisionID: decID,
				Text:       text,
				DecidedBy:  by,
				DecidedAt:  time.UnixMilli(atMS).UTC(),
			})
		}
		if err := decRows.Err(); err != nil {
			decRows.Close()
			return readFailure(err)
		}
		decRows.Close()
		return nil
	})
	if err != nil {
		return "", storeReadErr(err)
	}

	latestScopeAnswerAt := latestAmendmentAt
	for conflictID, at := range designAnsweredAt {
		c := conflictByID[conflictID]
		if (c.Status != "answered" && c.Status != "closed") || c.WaitingOn != "build" {
			continue
		}
		if at.After(latestScopeAnswerAt) {
			latestScopeAnswerAt = at
		}
	}
	var (
		answered     []answeredOwnerQuestion
		retries      []recordedRetryReason
		answeredRuns = map[string]bool{}
	)
	// A recorded amendment or reviewed conflict answer is a new authoritative scope
	// generation. Historical retry reasons still useful as owner-question answers, but
	// must not be merged back in as active guidance after that answer (including equal
	// injected timestamps).
	retryReasonSuperseded := func(at time.Time) bool {
		return !latestScopeAnswerAt.IsZero() && !at.After(latestScopeAnswerAt)
	}

	for _, br := range buildRetries {
		at := br.RequestedAt.UTC().Format(time.RFC3339)
		if q := questionByRun[br.SupersedesRunID]; q != "" {
			answered = append(answered, answeredOwnerQuestion{
				RunID:    br.SupersedesRunID,
				Question: q,
				Answer:   br.Reason,
				By:       br.RequestedBy,
				At:       at,
				Via:      "tillr drain retry on " + br.SupersedesRunID,
			})
			answeredRuns[br.SupersedesRunID] = true
			continue
		}
		if retryReasonSuperseded(br.RequestedAt) {
			continue
		}
		retries = append(retries, recordedRetryReason{
			SupersedesRunID: br.SupersedesRunID,
			Reason:          br.Reason,
			By:              br.RequestedBy,
			At:              at,
		})
	}

	for _, dr := range designRetries {
		at := dr.RequestedAt.UTC().Format(time.RFC3339)
		c := conflictByID[dr.ReraisesConflict]
		if q := questionByRun[c.RunID]; q != "" {
			answered = append(answered, answeredOwnerQuestion{
				RunID:    c.RunID,
				Question: q,
				Answer:   dr.Reason,
				By:       dr.RequestedBy,
				At:       at,
				Via:      "tillr drain retry on " + dr.SupersedesRunID,
			})
			answeredRuns[c.RunID] = true
			continue
		}
		if retryReasonSuperseded(dr.RequestedAt) {
			continue
		}
		retries = append(retries, recordedRetryReason{
			SupersedesRunID: dr.SupersedesRunID,
			Reason:          dr.Reason,
			By:              dr.RequestedBy,
			At:              at,
		})
	}

	for _, cid := range conflictOrder {
		c := conflictByID[cid]
		at, ok := vantageAnsweredAt[cid]
		if !ok {
			continue
		}
		file, qid, _ := strings.Cut(c.QuestionRef, "#")
		var docTitle, docAns, docBy string
		if worktree != "" && file != "" && qid != "" && !filepath.IsAbs(file) && !strings.HasPrefix(filepath.Clean(file), "..") {
			if raw, readErr := os.ReadFile(filepath.Join(worktree, filepath.FromSlash(file))); readErr == nil {
				docTitle, docAns, docBy = extractVantageAnswer(raw, qid)
			}
		}
		q := questionByRun[c.RunID]
		if q == "" {
			q = docTitle
		}
		if q == "" {
			if title, ok := item.OwnerDecision(ownerReport(c)); ok {
				q = title
			}
		}
		if q == "" {
			q = c.QuestionRef
		}
		if docAns == "" {
			docAns = fmt.Sprintf("Answered in %s at commit %s.", c.QuestionRef, shortSHA(c.AnswerHead))
		}
		if docBy == "" {
			docBy = "owner"
		}
		answered = append(answered, answeredOwnerQuestion{
			RunID:    c.RunID,
			Question: q,
			Answer:   docAns,
			By:       docBy,
			At:       at.UTC().Format(time.RFC3339),
			Via:      c.QuestionRef + " at " + shortSHA(c.AnswerHead),
		})
		if c.RunID != "" {
			answeredRuns[c.RunID] = true
		}
	}

	for _, dec := range itemDecisions {
		if dec.DecidedBy != item.DecidedByOwner {
			continue
		}
		for _, runID := range questionOrder {
			if answeredRuns[runID] {
				continue
			}
			answered = append(answered, answeredOwnerQuestion{
				RunID:    runID,
				Question: questionByRun[runID],
				Answer:   dec.Text,
				By:       dec.DecidedBy,
				At:       dec.DecidedAt.UTC().Format(time.RFC3339),
				Via:      "decision " + dec.DecisionID,
			})
			answeredRuns[runID] = true
			break
		}
	}

	var designAnswers []answeredDesignConflict
	for _, cid := range conflictOrder {
		c := conflictByID[cid]
		at, ok := designAnsweredAt[cid]
		if !ok {
			continue
		}
		if c.QuestionRef != "" || c.TriageVersion != "" || c.WaitingOn != "build" || (c.Status != "answered" && c.Status != "closed") || (c.AnswerHead == "" && c.DesignRunID == "" && c.AnswerDetail == "") {
			continue
		}
		ans := strings.TrimSpace(c.AnswerDetail)
		if ans == "" && c.DesignRunID != "" {
			if _, after, found := strings.Cut(c.Text, "\n\nDesign run "+c.DesignRunID+":\n"); found {
				ans = strings.TrimSpace(after)
			}
		}
		if ans == "" && c.AnswerHead != "" {
			if c.BodyRef != "" {
				ans = fmt.Sprintf("Updated %s at commit %s.", c.BodyRef, shortSHA(c.AnswerHead))
			} else {
				ans = fmt.Sprintf("Landed design answer at commit %s.", shortSHA(c.AnswerHead))
			}
		}
		if ans == "" {
			continue
		}
		via := ""
		switch {
		case c.AnswerHead != "" && c.DesignRunID != "":
			via = fmt.Sprintf("design run `%s`, commit `%s`", c.DesignRunID, shortSHA(c.AnswerHead))
		case c.AnswerHead != "":
			via = fmt.Sprintf("commit `%s`", shortSHA(c.AnswerHead))
		default:
			via = fmt.Sprintf("design run `%s`", c.DesignRunID)
		}
		designAnswers = append(designAnswers, answeredDesignConflict{
			ConflictID:  c.ConflictID,
			RunID:       c.RunID,
			DesignRunID: c.DesignRunID,
			Answer:      ans,
			Via:         via,
			At:          at.UTC().Format(time.RFC3339),
		})
	}

	var b strings.Builder
	seenRulings := map[string]bool{}
	for i := len(conflictOrder) - 1; i >= 0; i-- {
		for _, ruling := range conflictByID[conflictOrder[i]].CitedDecisions {
			if seenRulings[ruling.ID] {
				continue
			}
			if len(seenRulings) == 0 {
				b.WriteString("\n## Applicable rulings cited in this item's conflicts\n")
			}
			seenRulings[ruling.ID] = true
			fmt.Fprintf(&b, "\n- **%s** (%s):\n%s\n", ruling.ID, ruling.Source, quoteBriefLines(ruling.Summary))
		}
	}
	if len(itemDecisions) > 0 {
		b.WriteString("\n## Recorded item rulings\n")
		for _, dec := range itemDecisions {
			fmt.Fprintf(&b, "\n- **%s** (by %s):\n%s\n", dec.DecisionID, dec.DecidedBy, quoteBriefLines(dec.Text))
		}
	}
	if len(answered) > 0 {
		b.WriteString("\n## Answered owner questions\n\n")
		b.WriteString("Do not ask an answered question again; build from each recorded answer below.\n")
		for _, a := range answered {
			runLabel := ""
			if a.RunID != "" {
				runLabel = fmt.Sprintf(" (run `%s`)", a.RunID)
			}
			fmt.Fprintf(&b, "\n- **Question**%s:\n%s\n\n  **Answer** (by `%s` at `%s`; %s):\n%s\n",
				runLabel, quoteBriefLines(a.Question), a.By, a.At, a.Via, quoteBriefLines(a.Answer))
		}
	}
	if len(designAnswers) > 0 {
		b.WriteString("\n## Design answers\n\n")
		b.WriteString("A design run answered an earlier obstacle on this item; read and build from each recorded answer below before raising the obstacle again.\n")
		for _, a := range designAnswers {
			runLabel := ""
			if a.RunID != "" {
				runLabel = fmt.Sprintf(" (run `%s`)", a.RunID)
			}
			fmt.Fprintf(&b, "\n- **Obstacle answered**%s (at `%s`; %s):\n%s\n",
				runLabel, a.At, a.Via, quoteBriefLines(a.Answer))
		}
	}
	if leftUndoneInvalid {
		b.WriteString("\n## Left-undone guardrail\n\n")
		b.WriteString("Standard criteria cannot be listed in `LEFT-UNDONE` / `left_undone`. Use a saved request quote alone when no filer criterion applies.\n")
	}
	if detail := strings.TrimSpace(latestJudgeFindings.Detail); detail != "" {
		b.WriteString("\n## Latest judge findings\n\n")
		b.WriteString("Address every current finding from the latest judge refusal; do not repeat the rejected attempt or carry forward superseded findings.\n")
		if latestJudgeFindings.RunID != "" {
			fmt.Fprintf(&b, "\nJudge run `%s`:\n", latestJudgeFindings.RunID)
		}
		b.WriteString("\n" + quoteBriefLines(detail) + "\n")
	}
	if len(retries) > 0 {
		b.WriteString("\n## Retry reasons\n\n")
		b.WriteString("Build from each operator retry reason recorded for this item:\n")
		for _, r := range retries {
			fmt.Fprintf(&b, "\n- **Retry of `%s`** (by `%s` at `%s`):\n%s\n",
				r.SupersedesRunID, r.By, r.At, quoteBriefLines(r.Reason))
		}
	}
	return b.String(), nil
}

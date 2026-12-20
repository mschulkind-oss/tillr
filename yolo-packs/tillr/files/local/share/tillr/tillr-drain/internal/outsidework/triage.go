package outsidework

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	TriageOutputFile     = "outside-work-triage.json"
	braceLiteralsFile    = "brace-literals"
	endingCapabilityFile = "ending-capability"
)

func wallWords(timeoutMS int) string {
	if timeoutMS <= 0 {
		return "none"
	}
	return fmt.Sprintf("%d seconds", timeoutMS/1000)
}

// TriageDecision is one structured decision emitted by a batched SeatTriage run.
type TriageDecision struct {
	Action          string   `json:"action"` // "file" | "attach" | "dismiss"
	FollowupLinkIDs []string `json:"followup_link_ids"`
	TargetItemID    string   `json:"target_item_id,omitempty"`
	Title           string   `json:"title,omitempty"`
	Words           string   `json:"words,omitempty"`
	Seat            string   `json:"seat,omitempty"`
	Queue           string   `json:"queue,omitempty"` // "not-started" (default) | "in-queue"
	Rank            string   `json:"rank,omitempty"`  // "first" | "last" | "after:<id>"
	Reason          string   `json:"reason,omitempty"`
}

// TriageBatchOutput is the structured output of one batched SeatTriage run.
type TriageBatchOutput struct {
	Decisions []TriageDecision `json:"decisions"`
}

// ListEligibleTriageSources returns finished source_item_ids that have unclaimed
// pending-triage mode=continue rows and no active triage_run_id claim.
func ListEligibleTriageSources(ctx context.Context, dbPath string) ([]string, error) {
	if dbPath == "" {
		return nil, nil
	}
	s, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	var sources []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var present bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_followups'))`).Scan(&present); err != nil || !present {
			return err
		}
		def, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		rows, err := r.Query(
			`SELECT f.source_item_id, i.state
			 FROM item_followups f
			 JOIN items i ON i.item_id = f.source_item_id
			 WHERE f.mode = ? AND f.disposition = ? AND f.triage_run_id = ''
			   AND NOT EXISTS (
			       SELECT 1 FROM item_followups a
			       WHERE a.source_item_id = f.source_item_id
			         AND a.disposition = ?
			         AND a.triage_run_id != ''
			   )
			 GROUP BY f.source_item_id, i.state
			 ORDER BY min(f.created_at) ASC, f.source_item_id ASC`,
			item.OutsideWorkModeContinue, item.OutsideWorkDispositionPendingTriage, item.OutsideWorkDispositionPendingTriage,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, state string
			if err := rows.Scan(&id, &state); err != nil {
				return err
			}
			if def.Parsed.IsFinished(state) {
				sources = append(sources, id)
			}
		}
		return rows.Err()
	})
	return sources, err
}

// HasPendingTriage reports whether any finished source_item_id has unclaimed pending-triage rows.
func HasPendingTriage(ctx context.Context, dbPath string) (bool, error) {
	sources, err := ListEligibleTriageSources(ctx, dbPath)
	return len(sources) > 0, err
}

// ClaimOutsideWorkTriage atomically claims all unclaimed pending-triage rows for
// a finished source_item_id under one triage_run_id.
func ClaimOutsideWorkTriage(ctx context.Context, dbPath, sourceItemID, triageRunID string, now time.Time) ([]item.OutsideWorkRecord, error) {
	if dbPath == "" || sourceItemID == "" || triageRunID == "" {
		return nil, fmt.Errorf("outside-work triage claim requires dbPath, sourceItemID, and triageRunID")
	}
	var claimed []item.OutsideWorkRecord
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		return nil, err
	}
	defer s.Close()

	nowStr := now.UTC().Format(time.RFC3339Nano)
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		def, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		var state string
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, sourceItemID).Scan(&state); err != nil {
			return err
		}
		if !def.Parsed.IsFinished(state) {
			return fmt.Errorf("source item %s is not finished (state=%s)", sourceItemID, state)
		}
		var activeCount int
		if err := r.QueryRow(
			`SELECT count(*) FROM item_followups WHERE source_item_id = ? AND disposition = ? AND triage_run_id != ''`,
			sourceItemID, item.OutsideWorkDispositionPendingTriage,
		).Scan(&activeCount); err != nil {
			return err
		}
		if activeCount > 0 {
			return fmt.Errorf("source item %s already has an active triage claim", sourceItemID)
		}

		res, err := tx.Exec(
			`UPDATE item_followups SET triage_run_id = ?, updated_at = ?
			 WHERE source_item_id = ? AND mode = ? AND disposition = ? AND triage_run_id = ''`,
			triageRunID, nowStr, sourceItemID, item.OutsideWorkModeContinue, item.OutsideWorkDispositionPendingTriage,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return nil
		}
		all, err := item.ListOutsideWork(r, item.OutsideWorkFilter{
			Disposition:  item.OutsideWorkDispositionPendingTriage,
			Mode:         item.OutsideWorkModeContinue,
			SourceItemID: sourceItemID,
		})
		if err != nil {
			return err
		}
		for _, rec := range all {
			if rec.TriageRunID == triageRunID {
				claimed = append(claimed, rec)
			}
		}
		return nil
	})
	return claimed, err
}

// StageOutsideWorkTriageBrief writes the read-only SeatTriage batch brief for
// sourceItemID's claimed pending-triage rows.
func StageOutsideWorkTriageBrief(
	ctx context.Context,
	dbPath, root, laneDir, runID, sourceItemID, backendName string,
	timeoutMS int,
	seatLines string,
	now time.Time,
	records []item.OutsideWorkRecord,
) error {
	targetDir := filepath.Join(laneDir, "work")
	durableDir := run.DurableDir(laneDir, runID)
	for _, dir := range []string{laneDir, targetDir, durableDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create outside-work triage dir %s: %w", dir, err)
		}
	}

	var openLines []string
	if dbPath != "" {
		if rdStore, err := store.OpenRead(ctx, dbPath); err == nil {
			_ = rdStore.ReadTx(ctx, func(r *store.Reader) error {
				def, dErr := definition.ForReader(r)
				if dErr != nil {
					return dErr
				}
				rows, qErr := r.Query(`SELECT item_id, title, state FROM items WHERE item_id != ? ORDER BY rowid ASC LIMIT 100`, sourceItemID)
				if qErr != nil {
					return qErr
				}
				defer rows.Close()
				for rows.Next() {
					var id, title, state string
					if err := rows.Scan(&id, &title, &state); err == nil {
						if !def.Parsed.IsFinished(state) && state != def.Parsed.Closed && state != "abandoned" && state != "deleted" {
							openLines = append(openLines, fmt.Sprintf("- `%s` [%s]: %s", id, state, title))
						}
					}
				}
				return rows.Err()
			})
			_ = rdStore.Close()
		}
	}

	var reportBlocks []string
	for _, rec := range records {
		reportBlocks = append(reportBlocks, fmt.Sprintf(
			"### %s\n- **Title:** %s\n- **Seat:** %s\n- **Cause key:** `%s`\n- **Paths:** `%s`\n- **Criteria:** `%s`\n\n%s\n",
			rec.FollowupLinkID, rec.Title, rec.Seat, rec.DedupKey,
			strings.Join(rec.Paths, ", "), strings.Join(rec.Criteria, " | "), rec.Words,
		))
	}

	openSummary := "(none)"
	if len(openLines) > 0 {
		openSummary = strings.Join(openLines, "\n")
	}
	if strings.TrimSpace(seatLines) == "" {
		seatLines = "No seats are mapped by the policy in force."
	}
	outputPath := filepath.Join(durableDir, TriageOutputFile)

	brief := fmt.Sprintf(`# Outside-work batch triage for %s

You are running unattended on the `+"`triage`"+` seat (read-only). Deduplicate and settle the pending-triage outside-work reports from finished item `+"`%s`"+`.

## Header

- **Source item:** %s
- **Run:** %s
- **Backend:** %s
- **Store:** %s
- **Repository:** %s
- **Target:** %s (read-only root view)
- **Scratch:** %s
- **Date:** %s
- **Timeout:** %s

## Task

Deduplicate and settle the pending-triage outside-work reports from finished item `+"`%s`"+`.

## Scope and boundaries

This run is strictly read-only under the `+"`triage`"+` seat boundary:

- You may read repository files, store projections, and read-only `+"`git`"+` / `+"`tillr`"+` inspection faces.
- You may write only the structured output file at `+"`%s`"+` (or temporary notes inside `+"`%s`"+`). Do not modify repository files, git refs, worktrees, processes, or store state directly.

## Seats

These are seats tillr runs as nodes; a worker cannot start one.

%s

## Settled decisions

- Every pending-triage outside-work report in this batch must be covered by a `+"`file`"+`, `+"`attach`"+`, or `+"`dismiss`"+` decision.
- Deduplicate reports that describe the same underlying defect into one `+"`file`"+` decision (listing all matching `+"`followup_link_ids`"+`), or `+"`attach`"+` them to an existing open item in the store.
- `+"`dismiss`"+` only when the report is invalid, duplicate noise, or already resolved.

## Facts carried

### Pending-triage reports (%d)

%s

### Open items in store

%s

## Method

1. Read the pending-triage reports and open items in the store above.
2. Inspect relevant repository files or open items read-only if needed to verify whether an open item already owns the same cause.
3. Decide `+"`file`"+`, `+"`attach`"+`, or `+"`dismiss`"+` for each `+"`followup_link_id`"+` in the batch.
4. Write the JSON decisions to `+"`%s`"+` (or emit an `+"`OUTSIDE-WORK-TRIAGE:`"+` JSON block).

## Verification commands

Confirm `+"`%s`"+` is valid JSON covering every `+"`followup_link_id`"+` in this batch (or that your `+"`OUTSIDE-WORK-TRIAGE:`"+` block is well-formed) before ending the run.

## Report shape

Write a JSON file to `+"`%s`"+` (or emit an `+"`OUTSIDE-WORK-TRIAGE:`"+` JSON block above `+"`RESULT: done`"+`) with shape:

`+"```json"+`
{
  "decisions": [
    {"action": "file", "followup_link_ids": ["fup-..."], "queue": "not-started", "rank": "last", "reason": "..."},
    {"action": "attach", "followup_link_ids": ["fup-..."], "target_item_id": "item-...", "reason": "..."},
    {"action": "dismiss", "followup_link_ids": ["fup-..."], "reason": "..."}
  ]
}
`+"```"+`

End with `+"`RESULT: done`"+`.

## Stop conditions

If an unreadable store or missing context prevents completing triage, end without writing decisions and explain the obstacle clearly.
`,
		sourceItemID, sourceItemID, sourceItemID, runID, backendName, dbPath, root, targetDir, durableDir,
		now.UTC().Format("2006-01-02"), wallWords(timeoutMS),
		sourceItemID, outputPath, durableDir, seatLines,
		len(records), strings.Join(reportBlocks, "\n"), openSummary,
		outputPath, outputPath, outputPath,
	)

	if err := os.WriteFile(filepath.Join(laneDir, "brief.md"), []byte(brief), 0o644); err != nil {
		return fmt.Errorf("write outside-work triage brief: %w", err)
	}
	braceCount := strconv.Itoa(strings.Count(brief, "{{")) + "\n"
	if err := os.WriteFile(filepath.Join(laneDir, braceLiteralsFile), []byte(braceCount), 0o644); err != nil {
		return fmt.Errorf("write outside-work triage brace-literals: %w", err)
	}
	if err := os.WriteFile(filepath.Join(laneDir, endingCapabilityFile), []byte(run.EndingFooter+"\n"), 0o644); err != nil {
		return fmt.Errorf("write outside-work triage ending-capability: %w", err)
	}
	return nil
}

// ParseTriageBatchOutput reads the structured decisions from <durableDir>/outside-work-triage.json
// or falls back to an OUTSIDE-WORK-TRIAGE: JSON block in the run log.
func ParseTriageBatchOutput(durableDir, log string) (TriageBatchOutput, error) {
	var out TriageBatchOutput
	jsonPath := filepath.Join(durableDir, TriageOutputFile)
	if raw, err := os.ReadFile(jsonPath); err == nil {
		if err := json.Unmarshal(raw, &out); err != nil {
			return out, fmt.Errorf("decode %s: %w", TriageOutputFile, err)
		}
		if len(out.Decisions) == 0 {
			return out, fmt.Errorf("%s contains zero decisions", TriageOutputFile)
		}
		return out, nil
	}
	lines := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "OUTSIDE-WORK-TRIAGE:" {
			continue
		}
		var buf []string
		for j := i + 1; j < len(lines); j++ {
			trimmed := strings.TrimSpace(lines[j])
			if strings.HasPrefix(trimmed, "RESULT:") {
				break
			}
			buf = append(buf, lines[j])
		}
		raw := strings.TrimSpace(strings.Join(buf, "\n"))
		if raw == "" {
			return out, fmt.Errorf("empty OUTSIDE-WORK-TRIAGE block")
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			return out, fmt.Errorf("decode OUTSIDE-WORK-TRIAGE block: %w", err)
		}
		if len(out.Decisions) == 0 {
			return out, fmt.Errorf("OUTSIDE-WORK-TRIAGE block contains zero decisions")
		}
		return out, nil
	}
	return out, fmt.Errorf("missing %s and OUTSIDE-WORK-TRIAGE block", TriageOutputFile)
}

func parseDestinationRank(rank string) item.Destination {
	r := strings.TrimSpace(rank)
	switch {
	case r == "first":
		return item.Destination{To: "first"}
	case strings.HasPrefix(r, "after:"):
		return item.Destination{To: "after", After: strings.TrimPrefix(r, "after:")}
	default:
		return item.Destination{To: "last"}
	}
}

// SettleOutsideWorkTriage atomically applies SeatTriage batch decisions into the
// triage queue (and/or attaches/dismisses) in one store.WriteTx.
func SettleOutsideWorkTriage(ctx context.Context, root, dbPath, sourceItemID, triageRunID string, out TriageBatchOutput, now time.Time) error {
	return SettleOutsideWorkTriageWithPolicy(ctx, root, dbPath, sourceItemID, triageRunID, out, nil, now)
}

// SettleOutsideWorkTriageWithPolicy is SettleOutsideWorkTriage with target seats validated
// against seatAllowed (nil allows any valid seat name). Seats named on a "file" decision are
// checked before the write; seats inherited from a pending-triage record are checked inside it.
func SettleOutsideWorkTriageWithPolicy(ctx context.Context, root, dbPath, sourceItemID, triageRunID string, out TriageBatchOutput, seatAllowed func(string) bool, now time.Time) error {
	// Pre-check every distinct target workflow outside WriteTx.
	seats := map[string]bool{}
	for _, d := range out.Decisions {
		if d.Action == "file" {
			seat := strings.TrimSpace(d.Seat)
			if seat == "" {
				seat = "build"
			}
			seats[seat] = true
		}
	}
	for seat := range seats {
		if !SeatConfigured(seatAllowed, seat) {
			return item.Rejectionf("outside-work-seat", "", "outside-work seat %q is not configured in backend policy", seat)
		}
		wf := item.RequestDefaultWorkflow[seat]
		if wf == "" {
			wf = item.SingleWorkerWorkflow
		}
		if err := item.RequestWorkflowCheck(root, wf); err != nil {
			return err
		}
	}

	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		return err
	}
	defer s.Close()

	at := now.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	nowStr := at.Format(time.RFC3339Nano)

	return s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		def, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		all, err := item.ListOutsideWork(r, item.OutsideWorkFilter{
			Disposition:  item.OutsideWorkDispositionPendingTriage,
			Mode:         item.OutsideWorkModeContinue,
			SourceItemID: sourceItemID,
		})
		if err != nil {
			return err
		}
		claimed := map[string]item.OutsideWorkRecord{}
		for _, rec := range all {
			if rec.TriageRunID == triageRunID {
				claimed[rec.FollowupLinkID] = rec
			}
		}
		if len(claimed) == 0 {
			return nil
		}

		settled := map[string]bool{}
		for _, d := range out.Decisions {
			var batch []item.OutsideWorkRecord
			for _, id := range d.FollowupLinkIDs {
				if rec, ok := claimed[id]; ok && !settled[id] {
					batch = append(batch, rec)
				}
			}
			if len(batch) == 0 {
				continue
			}

			switch d.Action {
			case "file":
				first := batch[0]
				title := strings.TrimSpace(d.Title)
				if title == "" {
					title = first.Title
				}
				words := strings.TrimSpace(d.Words)
				if words == "" {
					words = first.Words
				}
				seat := strings.TrimSpace(d.Seat)
				if seat == "" {
					seat = first.Seat
				}
				if seat == "" {
					seat = "build"
				}
				if !SeatConfigured(seatAllowed, seat) {
					return item.Rejectionf("outside-work-seat", "", "outside-work seat %q is not configured in backend policy", seat)
				}
				wf := item.RequestDefaultWorkflow[seat]
				if wf == "" {
					wf = item.SingleWorkerWorkflow
				}
				initialState := "not-started"
				if d.Queue == "in-queue" || strings.TrimSpace(d.Rank) != "" {
					initialState = "in-queue"
				}
				trimmed := strings.TrimRight(words, "\r\n")
				provenanceWords := []byte(fmt.Sprintf("%s\n\n---\nReported outside work: item=%s run=%s", trimmed, sourceItemID, first.SourceRunID))
				env, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:        provenanceWords,
					Title:        title,
					Seat:         seat,
					SeatExplicit: seat != item.SeatBuild,
					Workflow:     wf,
					Paths:        first.Paths,
					Criteria:     first.Criteria,
					FiledBy:      fmt.Sprintf("worker:%s/%s", sourceItemID, first.SourceRunID),
					DedupKey:     first.DedupKey,
					IntakeSource: item.IntakeSourceAlertTriage,
					InitialState: initialState,
					Ordinary:     true,
					Destination:  parseDestinationRank(d.Rank),
					At:           at,
					By:           "tillr-triage",
					Via:          "outside-work-triage",
				})
				if err != nil {
					return err
				}
				var filedAnswer struct {
					ItemID string `json:"item_id"`
				}
				if err := json.Unmarshal(env.Payload, &filedAnswer); err != nil || filedAnswer.ItemID == "" {
					return item.Internalf("reading filed item_id from triage FileRequest: %v", err)
				}
				targetID := filedAnswer.ItemID
				if _, err := tx.Exec(
					`UPDATE item_followups SET disposition = ?, target_item_id = ?, triage_run_id = '', decided_by = ?, decided_reason = ?, updated_at = ?
					 WHERE followup_link_id = ?`,
					item.OutsideWorkDispositionFiled, targetID, "tillr-triage", d.Reason, nowStr, first.FollowupLinkID,
				); err != nil {
					return err
				}
				settled[first.FollowupLinkID] = true
				for _, dup := range batch[1:] {
					if _, err := tx.Exec(
						`UPDATE item_followups SET disposition = ?, target_item_id = ?, triage_run_id = '', decided_by = ?, decided_reason = ?, updated_at = ?
						 WHERE followup_link_id = ?`,
						item.OutsideWorkDispositionDeduplicated, targetID, "tillr-triage", d.Reason, nowStr, dup.FollowupLinkID,
					); err != nil {
						return err
					}
					body, _ := json.Marshal(map[string]any{
						"followup_link_id": dup.FollowupLinkID,
						"source_item_id":   sourceItemID,
						"source_run_id":    dup.SourceRunID,
						"mode":             dup.Mode,
						"target_item_id":   targetID,
						"matched_by":       "triage_batch",
					})
					if _, err := tx.Append(event.Event{
						Kind:       item.OutsideWorkDeduplicatedKind,
						ObjectType: "item",
						ObjectID:   &targetID,
						Payload:    body,
						At:         at,
					}); err != nil {
						return err
					}
					settled[dup.FollowupLinkID] = true
				}

			case "attach":
				targetID := strings.TrimSpace(d.TargetItemID)
				if targetID == "" {
					return fmt.Errorf("attach decision missing target_item_id")
				}
				var state string
				if err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, targetID).Scan(&state); err != nil {
					return fmt.Errorf("attach target %s not found: %w", targetID, err)
				}
				if def.Parsed.IsFinished(state) || state == def.Parsed.Closed || state == "abandoned" || state == "deleted" {
					return fmt.Errorf("attach target %s is not open (state=%s)", targetID, state)
				}
				for _, rec := range batch {
					if _, err := tx.Exec(
						`UPDATE item_followups SET disposition = ?, target_item_id = ?, triage_run_id = '', decided_by = ?, decided_reason = ?, updated_at = ?
						 WHERE followup_link_id = ?`,
						item.OutsideWorkDispositionDeduplicated, targetID, "tillr-triage", d.Reason, nowStr, rec.FollowupLinkID,
					); err != nil {
						return err
					}
					body, _ := json.Marshal(map[string]any{
						"followup_link_id": rec.FollowupLinkID,
						"source_item_id":   sourceItemID,
						"source_run_id":    rec.SourceRunID,
						"mode":             rec.Mode,
						"target_item_id":   targetID,
						"matched_by":       "triage_attach",
					})
					if _, err := tx.Append(event.Event{
						Kind:       item.OutsideWorkDeduplicatedKind,
						ObjectType: "item",
						ObjectID:   &targetID,
						Payload:    body,
						At:         at,
					}); err != nil {
						return err
					}
					settled[rec.FollowupLinkID] = true
				}

			case "dismiss":
				for _, rec := range batch {
					if _, err := tx.Exec(
						`UPDATE item_followups SET disposition = ?, triage_run_id = '', decided_by = ?, decided_reason = ?, updated_at = ?
						 WHERE followup_link_id = ?`,
						item.OutsideWorkDispositionDismissed, "tillr-triage", d.Reason, nowStr, rec.FollowupLinkID,
					); err != nil {
						return err
					}
					body, _ := json.Marshal(map[string]any{
						"followup_link_id": rec.FollowupLinkID,
						"source_item_id":   sourceItemID,
						"source_run_id":    rec.SourceRunID,
						"by":               "tillr-triage",
						"reason":           d.Reason,
					})
					if _, err := tx.Append(event.Event{
						Kind:       item.OutsideWorkDismissedKind,
						ObjectType: "item",
						ObjectID:   &sourceItemID,
						Payload:    body,
						At:         at,
					}); err != nil {
						return err
					}
					settled[rec.FollowupLinkID] = true
				}

			default:
				return fmt.Errorf("unknown outside-work triage action %q", d.Action)
			}
		}

		// Clear triage_run_id on any claimed rows not covered by decisions without dropping them.
		var remaining int
		for id := range claimed {
			if !settled[id] {
				remaining++
			}
		}
		if remaining > 0 {
			if _, err := tx.Exec(
				`UPDATE item_followups SET triage_run_id = '', updated_at = ?
				 WHERE source_item_id = ? AND disposition = ? AND triage_run_id = ?`,
				nowStr, sourceItemID, item.OutsideWorkDispositionPendingTriage, triageRunID,
			); err != nil {
				return err
			}
			if err := appendBlockEvent(tx, item.OutsideWorkTriageFailedKind, sourceItemID, map[string]any{
				"source_item_id": sourceItemID,
				"triage_run_id":  triageRunID,
				"reason":         fmt.Sprintf("triage run %s left %d pending-triage row(s) unsettled", triageRunID, remaining),
			}, at); err != nil {
				return err
			}
		}
		return nil
	})
}

// FailOutsideWorkTriage clears triage_run_id on pending-triage rows for triageRunID
// and records item.outside-work-triage-failed without dropping rows or charging the worker.
func FailOutsideWorkTriage(ctx context.Context, dbPath, sourceItemID, triageRunID, reason string, now time.Time) error {
	if dbPath == "" || sourceItemID == "" {
		return nil
	}
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		return err
	}
	defer s.Close()

	at := now.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	nowStr := at.Format(time.RFC3339Nano)

	return s.WriteTx(ctx, func(tx *store.Tx) error {
		if triageRunID != "" {
			if _, err := tx.Exec(
				`UPDATE item_followups SET triage_run_id = '', updated_at = ?
				 WHERE source_item_id = ? AND disposition = ? AND triage_run_id = ?`,
				nowStr, sourceItemID, item.OutsideWorkDispositionPendingTriage, triageRunID,
			); err != nil {
				return err
			}
			if err := run.TimeOutLeaseReclaimedRun(tx, triageRunID, at); err != nil {
				return err
			}
		}
		return appendBlockEvent(tx, item.OutsideWorkTriageFailedKind, sourceItemID, map[string]any{
			"source_item_id": sourceItemID,
			"triage_run_id":  triageRunID,
			"reason":         reason,
		}, at)
	})
}

// RecordMissingTriageBackendOnce emits item.outside-work-triage-failed once per
// pending-triage batch when no SeatTriage backend is configured or runnable.
func RecordMissingTriageBackendOnce(ctx context.Context, dbPath, sourceItemID, reason string, now time.Time) error {
	if dbPath == "" || sourceItemID == "" {
		return nil
	}
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		return err
	}
	defer s.Close()

	at := now.UTC()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		var latestPending string
		if err := r.QueryRow(
			`SELECT COALESCE(max(created_at), '') FROM item_followups
			 WHERE source_item_id = ? AND mode = ? AND disposition = ?`,
			sourceItemID, item.OutsideWorkModeContinue, item.OutsideWorkDispositionPendingTriage,
		).Scan(&latestPending); err != nil {
			return err
		}
		if latestPending == "" {
			return nil
		}
		latestPendingMS, err := parseTimestampMS(latestPending)
		if err != nil {
			return fmt.Errorf("parse pending triage timestamp %q: %w", latestPending, err)
		}
		var already int
		if err := r.QueryRow(
			`SELECT count(*) FROM events
			 WHERE kind = ? AND object_id = ? AND ts >= ?`,
			item.OutsideWorkTriageFailedKind, sourceItemID, latestPendingMS,
		).Scan(&already); err != nil {
			return err
		}
		if already > 0 {
			return nil
		}
		return appendBlockEvent(tx, item.OutsideWorkTriageFailedKind, sourceItemID, map[string]any{
			"source_item_id": sourceItemID,
			"triage_run_id":  "",
			"reason":         reason,
		}, at)
	})
}

func parseTimestampMS(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMilli(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli(), nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	return 0, fmt.Errorf("parse timestamp %q: invalid format", s)
}

// RecoverStaleOutsideWorkTriageClaims clears stale triage_run_id claims on
// pending-triage rows when the named triage run is no longer active or leased.
func RecoverStaleOutsideWorkTriageClaims(ctx context.Context, dbPath string, isActive func(runID string) bool, now time.Time) error {
	if dbPath == "" {
		return nil
	}
	rdStore, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		return err
	}
	type claim struct {
		sourceItemID string
		triageRunID  string
		reason       string
	}
	var stale []claim
	readErr := rdStore.ReadTx(ctx, func(r *store.Reader) error {
		var present bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_followups'))`).Scan(&present); err != nil || !present {
			return err
		}
		rows, err := r.Query(
			`SELECT DISTINCT source_item_id, triage_run_id FROM item_followups
			 WHERE disposition = ? AND triage_run_id != ''`,
			item.OutsideWorkDispositionPendingTriage,
		)
		if err != nil {
			return err
		}
		var candidates []claim
		for rows.Next() {
			var c claim
			if err := rows.Scan(&c.sourceItemID, &c.triageRunID); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, c)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()

		for _, c := range candidates {
			if isActive != nil && isActive(c.triageRunID) {
				continue
			}
			env, found, qErr := run.StatusRecord(r, c.triageRunID)
			if qErr != nil {
				continue
			}
			var status struct {
				Run *run.Record `json:"run"`
			}
			if found {
				if err := json.Unmarshal(env.Payload, &status); err != nil || status.Run == nil {
					continue
				}
			}
			var leased int
			_ = r.QueryRow(`SELECT COUNT(*) FROM lanes WHERE run_id = ? AND state = ?`, c.triageRunID, run.LaneStateLeased).Scan(&leased)
			if !found {
				c.reason = fmt.Sprintf("outside-work triage run %s is missing from runs table", c.triageRunID)
				stale = append(stale, c)
			} else if status.Run.State != "running" {
				c.reason = fmt.Sprintf("outside-work triage run %s is terminal (%s)", c.triageRunID, status.Run.State)
				stale = append(stale, c)
			} else if leased == 0 {
				c.reason = fmt.Sprintf("outside-work triage run %s has no live lane lease", c.triageRunID)
				stale = append(stale, c)
			}
		}
		return nil
	})
	_ = rdStore.Close()
	if readErr != nil || len(stale) == 0 {
		return readErr
	}
	for _, sc := range stale {
		if err := FailOutsideWorkTriage(ctx, dbPath, sc.sourceItemID, sc.triageRunID, sc.reason, now); err != nil {
			return err
		}
	}
	return nil
}

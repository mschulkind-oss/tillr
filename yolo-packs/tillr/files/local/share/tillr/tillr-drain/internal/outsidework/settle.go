package outsidework

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// SurfacedBlockerWaitPrefix prefixes WaitingOn.Reason when a lane worker
// self-blocks on a surfaced prerequisite via surface_work(mode="block") or SURFACE-BLOCK:.
const SurfacedBlockerWaitPrefix = "surfaced-blocker: "

// SurfacedBlockerHeldWait reports whether wait is a worker self-block on an item.
func SurfacedBlockerHeldWait(wait item.WaitingOn) bool {
	dep, ok := strings.CutPrefix(wait.Waiter, "item:")
	return ok && dep != "" && strings.HasPrefix(wait.Reason, SurfacedBlockerWaitPrefix)
}

// BlockSettlement describes the outcome of settling one surface-and-block-self call.
type BlockSettlement struct {
	Result        item.OutsideWorkEntryResult
	TargetItemID  string
	HeldAtLimit   bool
	Refused       bool
	RefusalReason string
	RefusalDetail string
}

type errBlockRefused struct {
	reason string
	detail string
}

func (e errBlockRefused) Error() string {
	return e.detail
}

type runtimeOutsideWorkOverride struct {
	MaxBlockChainDepth *int64 `json:"max_block_chain_depth"`
}

// SettingsForStore applies any drain_runtime_config 'outside_work' override
// on top of the loaded .tillr.toml OutsideWorkSettings.
func SettingsForStore(ctx context.Context, dbPath string, base settings.OutsideWorkSettings) (settings.OutsideWorkSettings, error) {
	out := base
	if out.MaxBlockChainDepth <= 0 {
		out.MaxBlockChainDepth = settings.DefaultOutsideWorkMaxBlockChainDepth
	}
	if strings.TrimSpace(dbPath) == "" {
		return out, nil
	}
	db, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		return out, err
	}
	defer db.Close()
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var exists int
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='drain_runtime_config')`).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return nil
		}
		var raw string
		err := r.QueryRow(`SELECT value_json FROM drain_runtime_config WHERE key='outside_work'`).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var ov runtimeOutsideWorkOverride
		if err := json.Unmarshal([]byte(raw), &ov); err != nil {
			return fmt.Errorf("parsing drain_runtime_config outside_work: %w", err)
		}
		if ov.MaxBlockChainDepth != nil && *ov.MaxBlockChainDepth >= 1 {
			out.MaxBlockChainDepth = *ov.MaxBlockChainDepth
			out.MaxBlockChainDepthSet = true
		}
		return nil
	})
	return out, err
}

// ConvertExtractEntries converts footer-extracted entries into item.OutsideWorkEntry values.
func ConvertExtractEntries(in []extract.OutsideWorkEntry) []item.OutsideWorkEntry {
	if len(in) == 0 {
		return nil
	}
	out := make([]item.OutsideWorkEntry, len(in))
	for i, e := range in {
		out[i] = item.OutsideWorkEntry{
			Title:       e.Title,
			Words:       e.Words,
			CauseKey:    e.CauseKey,
			Paths:       append([]string(nil), e.Paths...),
			Criteria:    append([]string(nil), e.Criteria...),
			Seat:        e.Seat,
			Mode:        e.Mode,
			BlockReason: e.BlockReason,
		}
	}
	return out
}

// SeatConfigured reports whether seat is a valid, configured seat under seatAllowed.
// When seatAllowed is nil, any valid seat name is allowed.
func SeatConfigured(seatAllowed func(string) bool, seat string) bool {
	seat = strings.TrimSpace(seat)
	if seat == "" {
		seat = item.SeatBuild
	}
	if !item.ValidSeatName(seat) {
		return false
	}
	if seatAllowed == nil {
		return true
	}
	return seatAllowed(seat)
}

// ValidateEntryForPolicy validates and normalizes one outside-work entry against both
// structural rules and seatAllowed (when non-nil).
func ValidateEntryForPolicy(e *item.OutsideWorkEntry, defaultMode string, seatAllowed func(string) bool) error {
	if err := item.ValidateOutsideWorkEntry(e, defaultMode); err != nil {
		return err
	}
	if !SeatConfigured(seatAllowed, e.Seat) {
		return item.Rejectionf("outside-work-seat", "", "outside-work seat %q is not configured in backend policy", e.Seat)
	}
	return nil
}

// RequestWorkflowCheckForEntries validates target workflows on disk before opening WriteTx.
func RequestWorkflowCheckForEntries(root string, entries []item.OutsideWorkEntry) error {
	if strings.TrimSpace(root) == "" || len(entries) == 0 {
		return nil
	}
	seen := make(map[string]bool, 2)
	for _, e := range entries {
		seat := strings.TrimSpace(e.Seat)
		if seat == "" {
			seat = item.SeatBuild
		}
		wf := item.RequestDefaultWorkflow[seat]
		if wf == "" {
			wf = item.SingleWorkerWorkflow
		}
		if seen[wf] {
			continue
		}
		seen[wf] = true
		if err := item.RequestWorkflowCheck(root, wf); err != nil {
			return err
		}
	}
	return nil
}

// SettleContinue records one or more surface-and-continue entries inside a single WriteTx.
func SettleContinue(ctx context.Context, root, dbPath, sourceItemID, sourceRunID string, entries []item.OutsideWorkEntry, cfg settings.OutsideWorkSettings, at time.Time) (item.OutsideWorkResult, error) {
	return SettleContinueWithPolicy(ctx, root, dbPath, sourceItemID, sourceRunID, entries, cfg, nil, at)
}

// SettleContinueWithPolicy validates entries against seatAllowed, records malformed entries without
// failing settlement, and records valid surface-and-continue entries inside a single WriteTx.
func SettleContinueWithPolicy(ctx context.Context, root, dbPath, sourceItemID, sourceRunID string, entries []item.OutsideWorkEntry, cfg settings.OutsideWorkSettings, seatAllowed func(string) bool, at time.Time) (item.OutsideWorkResult, error) {
	var out item.OutsideWorkResult
	if len(entries) == 0 {
		return out, nil
	}
	valid := make([]item.OutsideWorkEntry, 0, len(entries))
	for _, e := range entries {
		e.Mode = item.OutsideWorkModeContinue
		if err := ValidateEntryForPolicy(&e, item.OutsideWorkModeContinue, seatAllowed); err != nil {
			if recErr := RecordMalformed(ctx, dbPath, sourceItemID, sourceRunID, err.Error(), e.Title, at); recErr != nil {
				return out, recErr
			}
			continue
		}
		valid = append(valid, e)
	}
	if len(valid) == 0 {
		return out, nil
	}
	if err := RequestWorkflowCheckForEntries(root, valid); err != nil {
		return out, err
	}
	db, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return out, err
	}
	defer db.Close()
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		var recErr error
		out, recErr = item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: sourceItemID,
			SourceRunID:  sourceRunID,
			Entries:      valid,
			At:           at,
			By:           "tillr-drain",
			Via:          "outside-work",
		})
		return recErr
	})
	return out, err
}

// SettleSurfaceBlock settles one surface-and-block-self call inside a single WriteTx,
// enforcing self-block, transitive BFS cycle detection, and max_block_chain_depth.
func SettleSurfaceBlock(ctx context.Context, root, dbPath, sourceItemID, sourceRunID string, entry item.OutsideWorkEntry, cfg settings.OutsideWorkSettings, at time.Time) (BlockSettlement, error) {
	return SettleSurfaceBlockWithPolicy(ctx, root, dbPath, sourceItemID, sourceRunID, entry, cfg, nil, at)
}

// SettleSurfaceBlockWithPolicy settles one surface-and-block-self call inside a single WriteTx,
// validating against seatAllowed and returning a clean refusal for invalid entries/seats.
func SettleSurfaceBlockWithPolicy(ctx context.Context, root, dbPath, sourceItemID, sourceRunID string, entry item.OutsideWorkEntry, cfg settings.OutsideWorkSettings, seatAllowed func(string) bool, at time.Time) (BlockSettlement, error) {
	var out BlockSettlement
	entry.Mode = item.OutsideWorkModeBlock
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if err := ValidateEntryForPolicy(&entry, item.OutsideWorkModeBlock, seatAllowed); err != nil {
		if strings.TrimSpace(dbPath) != "" {
			if db, openErr := store.Open(ctx, dbPath, true); openErr == nil {
				_ = db.WriteTx(ctx, func(tx *store.Tx) error {
					return appendBlockEvent(tx, item.OutsideWorkBlockRefusedKind, sourceItemID, map[string]any{
						"source_item_id": sourceItemID,
						"source_run_id":  sourceRunID,
						"reason":         "invalid-entry",
						"detail":         err.Error(),
					}, at)
				})
				_ = db.Close()
			}
		}
		return BlockSettlement{
			Refused:       true,
			RefusalReason: "invalid-entry",
			RefusalDetail: err.Error(),
		}, nil
	}
	if err := RequestWorkflowCheckForEntries(root, []item.OutsideWorkEntry{entry}); err != nil {
		return out, err
	}
	resolved, err := SettingsForStore(ctx, dbPath, cfg)
	if err != nil {
		return out, err
	}
	maxDepth := resolved.MaxBlockChainDepth
	if maxDepth <= 0 {
		maxDepth = settings.DefaultOutsideWorkMaxBlockChainDepth
	}

	db, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return out, err
	}
	defer db.Close()

	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		r := tx.Reader()
		var sourceTitle string
		if err := r.QueryRow(`SELECT title FROM items WHERE item_id = ?`, sourceItemID).Scan(&sourceTitle); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return item.Rejectionf("not-found", sourceItemID, "no item %q in this store", sourceItemID)
			}
			return err
		}
		if item.NormalizeOutsideWorkTitle(entry.Title) == item.NormalizeOutsideWorkTitle(sourceTitle) {
			return errBlockRefused{
				reason: "self-block",
				detail: fmt.Sprintf("cannot self-block %s on its own title %q", sourceItemID, entry.Title),
			}
		}

		def, err := definition.ForReader(r)
		if err != nil {
			return err
		}
		finished, finishedState, err := sourceItemFinished(r, def.Parsed, sourceItemID)
		if err != nil {
			return err
		}
		if finished {
			// A source closed or otherwise finished before this settle cannot be parked
			// again: refuse, roll the write back, and leave the item in its finished state.
			return errBlockRefused{
				reason: ReasonItemAlreadyTerminal,
				detail: fmt.Sprintf("cannot self-block %s: item is already %s", sourceItemID, finishedState),
			}
		}

		res, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: sourceItemID,
			SourceRunID:  sourceRunID,
			Entries:      []item.OutsideWorkEntry{entry},
			BypassCap:    true,
			At:           at,
			By:           "tillr-drain",
			Via:          "outside-work",
		})
		if err != nil {
			return err
		}
		if len(res.Results) == 0 {
			return errBlockRefused{
				reason: "self-block",
				detail: fmt.Sprintf("cannot self-block %s on itself", sourceItemID),
			}
		}
		entryRes := res.Results[0]
		out.Result = entryRes
		blockReason := strings.TrimSpace(entry.BlockReason)
		if blockReason == "" {
			blockReason = entry.Title
		}

		targetID := entryRes.TargetItemID
		if targetID == "" || targetID == sourceItemID {
			return errBlockRefused{
				reason: "self-block",
				detail: fmt.Sprintf("cannot self-block %s on %q", sourceItemID, targetID),
			}
		}

		if cyclePath, err := findWaitCycle(r, sourceItemID, targetID); err != nil {
			return err
		} else if len(cyclePath) > 0 {
			return errBlockRefused{
				reason: "edge-cycle",
				detail: fmt.Sprintf("self-blocking %s on %s would create a dependency cycle: %s", sourceItemID, targetID, strings.Join(cyclePath, " -> ")),
			}
		}

		ancestorDepth, err := activeSelfBlockAncestorDepth(r, def.Parsed, sourceItemID)
		if err != nil {
			return err
		}
		if ancestorDepth+1 > maxDepth {
			return errBlockRefused{
				reason: "chain-depth-exceeded",
				detail: fmt.Sprintf("self-blocking %s on %s would exceed max_block_chain_depth %d (depth %d)", sourceItemID, targetID, maxDepth, ancestorDepth+1),
			}
		}

		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO item_edges(item_id, blocked_by, kind) VALUES(?, ?, ?)`,
			sourceItemID, targetID, item.EdgeKindBlockedBy,
		); err != nil {
			return err
		}
		if _, err := item.SetState(ctx, tx, sourceItemID, "blocked", at, item.WaitingOn{
			Waiter: "item:" + targetID,
			Reason: SurfacedBlockerWaitPrefix + clipString(blockReason, 200),
		}); err != nil {
			return err
		}

		out.TargetItemID = targetID
		return appendBlockEvent(tx, item.OutsideWorkBlockedSelfKind, sourceItemID, map[string]any{
			"source_item_id":   sourceItemID,
			"source_run_id":    sourceRunID,
			"target_item_id":   targetID,
			"followup_link_id": entryRes.FollowupLinkID,
			"disposition":      entryRes.Disposition,
			"block_reason":     blockReason,
		}, at)
	})
	if err != nil {
		var ref errBlockRefused
		if errors.As(err, &ref) {
			_ = db.WriteTx(ctx, func(tx *store.Tx) error {
				return appendBlockEvent(tx, item.OutsideWorkBlockRefusedKind, sourceItemID, map[string]any{
					"source_item_id": sourceItemID,
					"source_run_id":  sourceRunID,
					"reason":         ref.reason,
					"detail":         ref.detail,
				}, at)
			})
			return BlockSettlement{
				Refused:       true,
				RefusalReason: ref.reason,
				RefusalDetail: ref.detail,
			}, nil
		}
		return BlockSettlement{}, err
	}
	return out, nil
}

// ReasonItemAlreadyTerminal is the block refusal recorded when the source item is finished.
// It matches the drain's item-already-terminal settlement reason.
const ReasonItemAlreadyTerminal = "item-already-terminal"

// sourceItemFinished reports whether itemID is in a finished state of its lifecycle, and
// which state. It reads the kind only where the store has that column, and falls back to
// the declaration's own finished states the way the drain's terminal guard does.
func sourceItemFinished(r *store.Reader, d definition.Definition, itemID string) (bool, string, error) {
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return false, "", err
	}
	var state, kind string
	query := `SELECT state, '' FROM items WHERE item_id = ?`
	if hasKind {
		query = `SELECT state, COALESCE(kind, '') FROM items WHERE item_id = ?`
	}
	if err := r.QueryRow(query, itemID).Scan(&state, &kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, "", nil
		}
		return false, "", err
	}
	lc, ok := d.LifecycleFor(kind)
	if !ok {
		lc = definition.Lifecycle{Finished: d.Finished}
	}
	return lc.IsFinished(state), state, nil
}

// RecordSavedRef records the git snapshot ref on an item_followups row.
func RecordSavedRef(ctx context.Context, dbPath, followupLinkID, savedRef string, at time.Time) error {
	if strings.TrimSpace(followupLinkID) == "" || strings.TrimSpace(savedRef) == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	db, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(
			`UPDATE item_followups SET saved_ref = ?, updated_at = ? WHERE followup_link_id = ?`,
			savedRef, at.Format(time.RFC3339Nano), followupLinkID,
		)
		return err
	})
}

// RecordMalformed appends an item.outside-work-malformed event without failing the run.
func RecordMalformed(ctx context.Context, dbPath, sourceItemID, sourceRunID, errMsg, rawExcerpt string, at time.Time) error {
	if strings.TrimSpace(dbPath) == "" {
		return nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	db, err := store.Open(ctx, dbPath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		return appendBlockEvent(tx, item.OutsideWorkMalformedKind, sourceItemID, map[string]any{
			"source_item_id": sourceItemID,
			"source_run_id":  sourceRunID,
			"error":          errMsg,
			"raw_excerpt":    clipString(rawExcerpt, 500),
		}, at)
	})
}

// FormatSummary formats the outside-work settlement summary line for logs and run views.
func FormatSummary(res item.OutsideWorkResult, blockedSelf int) string {
	return fmt.Sprintf("outside_work: %d filed, %d deduplicated, %d pending-triage, %d blocked-self",
		res.Filed, res.Deduplicated, res.PendingTriage, blockedSelf)
}

// SavedRefFacts returns a {{FACTS}} note for an auto-resumed self-blocked item
// naming its most recent satisfied mode=block saved_ref and read-only git inspection
// commands when the snapshot ref exists in root (omitting the note when absent).
func SavedRefFacts(ctx context.Context, dbPath, root, itemID, baseSHA string) (string, error) {
	if dbPath == "" || itemID == "" {
		return "", nil
	}
	s, err := store.OpenRead(ctx, dbPath)
	if err != nil {
		return "", err
	}
	defer s.Close()

	var savedRef, targetID string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var present bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('item_followups'))`).Scan(&present); err != nil || !present {
			return err
		}
		qErr := r.QueryRow(
			`SELECT f.saved_ref, COALESCE(f.target_item_id, '')
			 FROM item_followups f
			 LEFT JOIN items t ON t.item_id = f.target_item_id
			 WHERE f.source_item_id = ?
			   AND f.mode = ?
			   AND f.saved_ref != ''
			   AND (t.state IS NULL OR t.state IN ('landed', 'closed', 'resolved-elsewhere'))
			 ORDER BY f.created_at DESC, f.entry_seq DESC
			 LIMIT 1`,
			itemID, item.OutsideWorkModeBlock,
		).Scan(&savedRef, &targetID)
		if errors.Is(qErr, sql.ErrNoRows) {
			return nil
		}
		return qErr
	})
	if err != nil || savedRef == "" {
		return "", err
	}
	if root == "" {
		return "", nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", root, "show-ref", "--verify", "--quiet", savedRef)
	if err := cmd.Run(); err != nil {
		return "", nil
	}
	diffBase := strings.TrimSpace(baseSHA)
	if diffBase == "" {
		diffBase = "HEAD"
	}
	if targetID != "" {
		return fmt.Sprintf(
			"Earlier partial work from before self-blocking on %s is preserved at `%s` (this worktree is a clean checkout of updated main). Inspect before reusing:\n- `git show --stat %s`\n- `git diff %s..%s`",
			targetID, savedRef, savedRef, diffBase, savedRef,
		), nil
	}
	return fmt.Sprintf(
		"Earlier partial work from before self-blocking is preserved at `%s` (this worktree is a clean checkout of updated main). Inspect before reusing:\n- `git show --stat %s`\n- `git diff %s..%s`",
		savedRef, savedRef, diffBase, savedRef,
	), nil
}

func appendBlockEvent(tx *store.Tx, kind, itemID string, payload any, at time.Time) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var objID *string
	if itemID != "" {
		objID = &itemID
	}
	_, err = tx.Append(event.Event{
		Kind:       kind,
		ObjectType: "item",
		ObjectID:   objID,
		Payload:    body,
		At:         at.UTC(),
	})
	return err
}

func findWaitCycle(r *store.Reader, sourceItemID, targetID string) ([]string, error) {
	if sourceItemID == targetID {
		return []string{sourceItemID, targetID}, nil
	}
	type node struct {
		id   string
		path []string
	}
	visited := map[string]bool{targetID: true}
	queue := []node{{id: targetID, path: []string{sourceItemID, targetID}}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		deps, err := directDependencies(r, cur.id)
		if err != nil {
			return nil, err
		}
		for _, dep := range deps {
			nextPath := append(append([]string(nil), cur.path...), dep)
			if dep == sourceItemID {
				return nextPath, nil
			}
			if !visited[dep] {
				visited[dep] = true
				queue = append(queue, node{id: dep, path: nextPath})
			}
		}
	}
	return nil, nil
}

func directDependencies(r *store.Reader, itemID string) ([]string, error) {
	seen := make(map[string]bool)
	var deps []string
	rows, err := r.Query(
		`SELECT blocked_by FROM item_edges WHERE item_id = ? AND kind IN (?, 'after') ORDER BY blocked_by`,
		itemID, item.EdgeKindBlockedBy,
	)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			rows.Close()
			return nil, err
		}
		if dep != "" && !seen[dep] {
			seen[dep] = true
			deps = append(deps, dep)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	wait, _, err := item.ReadWaitingOn(r, itemID)
	if err != nil {
		return nil, err
	}
	if wait != nil {
		if dep, ok := strings.CutPrefix(wait.Waiter, "item:"); ok && dep != "" && !seen[dep] {
			seen[dep] = true
			deps = append(deps, dep)
		}
	}
	return deps, nil
}

func activeSelfBlockAncestorDepth(r *store.Reader, def definition.Definition, itemID string) (int64, error) {
	type frame struct {
		id    string
		depth int64
	}
	visited := map[string]bool{itemID: true}
	queue := []frame{{id: itemID, depth: 0}}
	var maxDepth int64
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.depth > maxDepth {
			maxDepth = cur.depth
		}
		rows, err := r.Query(
			`SELECT DISTINCT f.source_item_id, i.state
			 FROM item_followups f
			 JOIN items i ON i.item_id = f.source_item_id
			 WHERE f.origin_kind = ? AND f.mode = ? AND f.disposition IN (?, ?) AND f.target_item_id = ?`,
			item.OutsideWorkOriginKind, item.OutsideWorkModeBlock,
			item.OutsideWorkDispositionFiled, item.OutsideWorkDispositionDeduplicated,
			cur.id,
		)
		if err != nil {
			return 0, err
		}
		var parents []string
		for rows.Next() {
			var src, state string
			if err := rows.Scan(&src, &state); err != nil {
				rows.Close()
				return 0, err
			}
			if !def.IsFinished(state) && state != def.Closed && state != "abandoned" && state != "deleted" {
				parents = append(parents, src)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
		for _, p := range parents {
			if !visited[p] {
				visited[p] = true
				queue = append(queue, frame{id: p, depth: cur.depth + 1})
			}
		}
	}
	return maxDepth, nil
}

func clipString(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max]
}

package drain

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// A tooling obstacle names a defective tool: a hung suite, a broken adapter, a missing
// binary. The loop files a defect item for it, the way it files a trunk fixer for a red
// trunk, and the worker's item waits on that item with the tooling as its mover. The defect
// item is identified by the command it names, so a second report of the same command —
// from the same item or another — attaches to the one item and both wait on it.

const (
	// DefectCriterion is the one criterion a defect item carries.
	DefectCriterion = "tooling-works"
	// RefusalToolingDefect is the `drain.refusal` step a tooling obstacle writes: the item
	// is acquitted of its run and held behind the defect item.
	RefusalToolingDefect = "tooling-defect"
	// ReasonToolingDefect is a hold's reason: the item waits on the defect item named in
	// DeferredBy.
	ReasonToolingDefect = "tooling-defect"
)

// DefectItemID answers the defect item for a command: the prefix and the first twelve
// hex digits of the digest of the command with its whitespace collapsed.
func DefectItemID(command string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(command), " ")))
	return fmt.Sprintf("%s%x", DefectItemPrefix, sum[:6])
}

// DefectItemIDFor answers the defect item for a normalized (PATHS, COMMAND) pair: the
// command with its whitespace collapsed, and the named paths trimmed, sorted and
// deduplicated. With no paths it is DefectItemID(command).
func DefectItemIDFor(command string, paths []string) string {
	seen := map[string]bool{}
	var clean []string
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" && !seen[p] {
			seen[p] = true
			clean = append(clean, p)
		}
	}
	if len(clean) == 0 {
		return DefectItemID(command)
	}
	sort.Strings(clean)
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(command), " ") + "\x00" + strings.Join(clean, "\n")))
	return fmt.Sprintf("%s%x", DefectItemPrefix, sum[:6])
}

// holdToolingDefect settles a complete tooling obstacle reported by a filed request or a
// workflow node: it files (or joins) the deduplicated defect item and holds the item behind it.
func (l *Loop) holdToolingDefect(ctx context.Context, d Decision, o Obstacle) error {
	defect, err := l.fileDefectItem(ctx, d.ItemID, o)
	if err != nil {
		return err
	}
	c := Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: d.RunRequest.RunID}
	if err := l.holdBehindDefect(ctx, c, defect, o.Field("COMMAND")); err != nil {
		return err
	}
	l.reportf("loop: %s named a tooling obstacle: held behind %s\n", d.ItemID, defect)
	return nil
}

// IsGeneratedRepair answers whether the loop filed the item itself: a trunk fixer, a
// tooling-defect item, a flaky-check repair item, or a remote-sync item. None has a
// design document, so none has a block the design seat can amend.
func IsGeneratedRepair(itemID string) bool {
	return IsTrunkFixer(itemID) || IsDefectItem(itemID) || IsFlakyRepairItem(itemID) || IsRemoteSyncItem(itemID)
}

// acquittedRefusal answers whether a refusal step holds its item behind generated repair
// work rather than against its own candidate. Such a run is not an attempt: the item
// starts fresh once the repair lands.
func acquittedRefusal(step string) bool {
	return step == RefusalTrunkAlreadyRed || step == RefusalToolingDefect
}

// defectEvidenceLimit bounds how much of a report's evidence a defect criterion quotes.
const defectEvidenceLimit = 2000

func clip(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	return text[:limit] + " [clipped]"
}

// defectCriterion is the defect item's one criterion: the command completes, and the
// failure its evidence shows no longer reproduces.
func defectCriterion(command, evidence, sourceItem string) string {
	return fmt.Sprintf("`%s` completes, and the failure below no longer reproduces. Evidence from the tooling obstacle on item %s:\n\n%s", command, sourceItem, clip(evidence, defectEvidenceLimit))
}

// fileDefectItem files the defect item a tooling obstacle names, or attaches the report to
// the open one for the same command: the fence widens to the newly named paths and the
// criterion keeps its first evidence. A landed defect item for the command is reopened by
// nothing; a second report against it files nothing and the item waits on it as landed,
// which the release rule then releases.
func (l *Loop) fileDefectItem(ctx context.Context, reporter string, o Obstacle) (string, error) {
	command := strings.Join(strings.Fields(o.Field("COMMAND")), " ")
	paths := o.List("PATHS")
	sort.Strings(paths)
	id := DefectItemIDFor(command, paths)
	payload, err := json.Marshal(map[string]any{
		"item_id":       id,
		"title":         "make `" + clip(command, 80) + "` work",
		"state":         StateInQueue,
		"blocked_by":    []string{},
		"rank":          TrunkFixerRank,
		"allowed_paths": paths,
		"seat":          TrunkFixerSeat,
		"criteria": []map[string]string{{
			"criterion_id": DefectCriterion,
			"text":         defectCriterion(command, o.Field("EVIDENCE"), reporter),
			"state":        "not-done",
		}},
	})
	if err != nil {
		return "", Internalf("encoding the defect item: %v", err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "item-" + id,
		Producer:      record.Producer{System: "tillr", Utility: Utility, Version: Version},
		CreatedAt:     l.cfg.Now().UTC(),
		Payload:       payload,
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return "", Incompatiblef("%v", err)
	}
	defer s.Close()
	created := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var state, fence string
		scanErr := tx.QueryRow(`SELECT state, COALESCE(allowed_paths, '[]') FROM items WHERE item_id = ?`, id).Scan(&state, &fence)
		switch {
		case scanErr == nil:
			declared, err := definition.ForReader(tx.Reader())
			if err != nil {
				return err
			}
			if finishedState(declared.Parsed, state) {
				return nil
			}
			var old []string
			if err := json.Unmarshal([]byte(fence), &old); err != nil {
				return err
			}
			merged := TrunkFixerFenceWithGate(old, paths, l.fixerGateCodePaths())
			raw, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE items SET allowed_paths=? WHERE item_id=?`, string(raw), id); err != nil {
				return err
			}
			return appendEffect(tx, FixerAttachedKind, id, map[string]any{"item_id": id, "defect_item": id, "reporter": reporter, "allowed_paths": merged, "kept_candidate": false}, l.cfg.Now())
		case errors.Is(scanErr, sql.ErrNoRows):
		default:
			return readFailure(scanErr)
		}
		if _, err := item.ApplyFiledBy(ctx, tx, env, Utility); err != nil {
			return err
		}
		created = true
		return nil
	})
	if err != nil {
		return "", classifyWrite(err)
	}
	if created {
		l.reportf("loop: filed %s for the tooling defect %s reported (fence %s)\n", id, reporter, strings.Join(paths, ", "))
	}
	return id, nil
}

// holdBehindDefect records the tooling refusal and holds the item blocked on its defect
// item, with the tooling as mover.
func (l *Loop) holdBehindDefect(ctx context.Context, c Candidate, defectID, command string) error {
	payload := refusalPayload{
		Step: RefusalToolingDefect, ItemID: c.ItemID, LaneID: c.LaneID, TickID: c.TickID,
		DefectItem: defectID, Detail: "tooling defect: " + command,
	}
	payload.RefusalCauses = computeRefusalCauses(payload)
	if err := appendJudgment(ctx, l.cfg.Store, RefusalKind, "run", c.RunID, payload, l.cfg.Now().UTC()); err != nil {
		return err
	}
	if err := l.writeBlockedByEdge(ctx, c.ItemID, defectID); err != nil {
		return err
	}
	return l.cfg.Steps.ItemState(ctx, c.ItemID, c.RunID, StateBlocked, item.WaitingOn{Waiter: "item:" + defectID, Reason: RefusalToolingDefect + ": " + clip(command, 200)})
}

// writeBlockedByEdge records that the item is blocked by the defect item in item_edges, so the
// wait is a scheduling edge as well as a waiter. It is idempotent, and it records nothing when
// the defect item would reach the waiter (a cycle).
func (l *Loop) writeBlockedByEdge(ctx context.Context, itemID, defectID string) error {
	if itemID == defectID {
		return nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return Incompatiblef("%v", err)
	}
	defer s.Close()
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT count(*) FROM items WHERE item_id IN (?, ?)`, itemID, defectID).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			return nil
		}
		if err := tx.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id = ? AND blocked_by = ?`, defectID, itemID).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return nil
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO item_edges (item_id, blocked_by, kind) VALUES (?, ?, ?)`, itemID, defectID, item.EdgeKindBlockedBy)
		return err
	})
	if err != nil {
		return classifyWrite(err)
	}
	return nil
}

// IsGeneratedItem answers whether the loop or sync generated the item rather than anyone
// requesting it: a trunk fixer, a tooling-defect item, a gate-budget alarm an older build
// filed, a prose rewrite sync produced, or a revert's landing id. None has a block of its
// own a request is declared in, so none is ever triaged for a document, and none reaches
// the owner except by an explicit objection naming him. This is the one list of those
// prefixes; a caller that needs "generated" asks here.
func IsGeneratedItem(itemID string) bool {
	return IsGeneratedRepair(itemID) || IsGateBudgetItem(itemID) || IsRevertItem(itemID) || IsDisableItem(itemID) ||
		item.ProseRewriteOriginal(itemID) != ""
}

// checkInvariants checks the state the drain owns when it starts and when a run settles,
// and files one deduplicated defect item per violation, with each stalled item waiting on
// it. It repairs nothing: the state is left as found. A failure to check or to file is
// reported and never stops the loop, because the check observes the loop rather than
// serving it.
func (l *Loop) checkInvariants(ctx context.Context, when string) {
	if ctx.Err() != nil {
		return
	}
	l.mu.Lock()
	held := make(map[string]bool, len(l.held))
	for id := range l.held {
		held[id] = true
	}
	l.mu.Unlock()
	now := l.cfg.Now()
	// A definition that skips Git has no worktree registrations to check: leave Git
	// unset so the worktree check answers without running it.
	invariantGit := boundaryGit
	if l.nonLanding {
		invariantGit = nil
	}
	violations, err := invariants.Check(ctx, invariants.Env{
		Root: l.cfg.Root, Owned: []string{l.cfg.LaneRoot, filepath.Join(l.cfg.Root, ".tillr")},
		Store: l.cfg.Store, Now: now, Held: held,
		Git: invariantGit, Holders: boundary.HoldersOfWorktree,
	})
	if err != nil {
		l.reportf("loop: invariant check at %s could not run: %v\n", when, err)
		return
	}
	filed, err := invariants.File(ctx, invariants.Filing{
		Store: l.cfg.Store, Prefix: DefectItemPrefix, Rank: TrunkFixerRank, Seat: TrunkFixerSeat,
		Utility: Utility, Version: Version, Now: now,
	}, violations)
	if err != nil {
		l.reportf("loop: invariant defects at %s could not be filed: %v\n", when, err)
		return
	}
	for _, f := range filed {
		if f.Created || len(f.Waiting) > 0 {
			l.reportf("loop: invariant %s violated (%s): %s; defect %s, waited on by %s\n", f.Violation.Kind, f.Violation.Subject, f.Violation.Observed, f.ItemID, strings.Join(f.Waiting, ", "))
		}
	}
}

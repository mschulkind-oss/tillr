package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/detachedpool"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const detachedSlotRecoveryKind = "drain.detached-slot-recovery"

// DetachedSlotRecovery records the trigger and evidence from one detached-slot
// recovery pass.
type DetachedSlotRecovery struct {
	Trigger string                      `json:"trigger"`
	Report  detachedpool.RecoveryReport `json:"report"`
}

// RecoverAbandonedDetachedSlots wires the detached-pool sweeper to the drain's
// fail-closed process and worktree-registry inspection.
func RecoverAbandonedDetachedSlots(ctx context.Context, opts detachedpool.RecoverOptions) (detachedpool.RecoveryReport, error) {
	opts.HoldersOfWorktree = holdersOfWorktree
	opts.WithRegistryLock = withWorktreeRegistryLock
	return detachedpool.RecoverAbandoned(ctx, opts)
}

func (l *Loop) recoverAbandonedDetachedSlots(ctx context.Context, trigger string) (detachedpool.RecoveryReport, error) {
	repoRoot := l.cfg.Root
	laneRoot := l.cfg.LaneRoot
	var ps *ProcessSteps
	if steps, ok := l.cfg.Steps.(*ProcessSteps); ok && steps != nil {
		ps = steps
		if repoRoot == "" {
			repoRoot = steps.Root
		}
		if laneRoot == "" {
			laneRoot = steps.LaneRoot
		}
	}
	getenv := l.getenv
	if ps != nil {
		getenv = ps.childEnvValue
	}
	rep, err := RecoverAbandonedDetachedSlots(ctx, detachedpool.RecoverOptions{
		RepoRoot: repoRoot,
		LaneRoot: laneRoot,
		Getenv:   getenv,
		GitEnv:   l.cfg.ChildEnv,
		LocalOwns: func(wt string) bool {
			if ps != nil && ps.ownsReplayWorktree(wt) {
				return true
			}
			l.heavyState.DetachedPoolMu.Lock()
			pool := l.heavyState.DetachedPool
			l.heavyState.DetachedPoolMu.Unlock()
			return pool != nil && pool.Owns(wt)
		},
	})
	if len(rep.Reclaimed) == 0 && len(rep.Retained) == 0 && len(rep.Errors) == 0 {
		return rep, err
	}

	reasonCounts := map[string]int{}
	for _, retained := range rep.Retained {
		reasonCounts[retained.Reason]++
	}
	reasons := make([]string, 0, len(reasonCounts))
	for reason := range reasonCounts {
		reasons = append(reasons, reason)
	}
	sort.Strings(reasons)
	parts := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		parts = append(parts, fmt.Sprintf("%s=%d", reason, reasonCounts[reason]))
	}
	l.reportf("loop: detached-slot recovery (%s): reclaimed %d, freed %s, retained %d%s, deferred %d, errors %d\n",
		trigger,
		len(rep.Reclaimed),
		worktreebudget.FormatBytes(rep.FreedBytes),
		len(rep.Retained),
		formatDetachedReasons(parts),
		rep.DeferredCount,
		len(rep.Errors),
	)
	l.recordDetachedSlotRecovery(ctx, trigger, rep, repoRoot)
	return rep, err
}

func formatDetachedReasons(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func (l *Loop) recordDetachedSlotRecovery(ctx context.Context, trigger string, rep detachedpool.RecoveryReport, repoRoot string) {
	if l.cfg.Store == "" {
		return
	}
	payload, err := json.Marshal(DetachedSlotRecovery{Trigger: trigger, Report: rep})
	if err != nil {
		return
	}
	now := l.collectNow()
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		l.reportf("loop: recording detached-slot recovery failed: %v\n", err)
		return
	}
	defer s.Close()
	objectID := repoRoot
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Append(event.Event{
			Kind:       detachedSlotRecoveryKind,
			ObjectType: "repository",
			ObjectID:   &objectID,
			Payload:    payload,
			At:         now,
		})
		return err
	})
}

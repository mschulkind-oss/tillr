package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases and forwarding wrappers to tools/tillr-drain/internal/conditionhold.
type (
	ConditionWaitRef   = conditionhold.ConditionWaitRef
	ConditionWaiter    = conditionhold.ConditionWaiter
	ConditionHoldGroup = conditionhold.ConditionHoldGroup
	ConditionMeta      = conditionhold.ConditionMeta
	conditionRowInput  = conditionhold.RowInput
)

func readConditionWaits(r *store.Reader) (map[string][]item.ConditionWait, error) {
	return conditionhold.Load(r)
}

func conditionKeys(waits []item.ConditionWait) []string { return conditionhold.Keys(waits) }

func conditionWaitHold(r *store.Reader, itemID string) (string, []string, error) {
	waits, err := readConditionWaits(r)
	if err != nil {
		return "", nil, err
	}
	itemWaits := waits[itemID]
	if len(itemWaits) == 0 {
		return "", nil, nil
	}
	meta, err := conditionhold.LoadMeta(r)
	if err != nil {
		return "", nil, err
	}
	configs := make(map[string]settings.Condition, len(meta))
	for key, entry := range meta {
		if entry.ProbeDeclared {
			configs[key] = settings.Condition{Probe: []string{"declared"}}
		}
	}
	return conditionhold.HoldReason(itemWaits, configs, meta), conditionKeys(itemWaits), nil
}

func conditionWaitRefs(waits []item.ConditionWait) []ConditionWaitRef {
	return conditionhold.Refs(waits)
}

func readConditionMeta(r *store.Reader) (map[string]conditionhold.ConditionMeta, error) {
	return conditionhold.LoadMeta(r)
}

func buildConditionGroupsWithMeta(rows []conditionRowInput, storePath string, configs map[string]settings.Condition, meta map[string]conditionhold.ConditionMeta) []ConditionHoldGroup {
	return conditionhold.BuildGroupsWithMeta(rows, storePath, configs, meta)
}

func (l *Loop) probeConditions(ctx context.Context) error {
	return conditionhold.ProbeStore(ctx, l.cfg.Root, l.cfg.Store, l.conditionSettings(), l.cfg.Now)
}

func resetPausedConditionProbes(ctx context.Context, storePath string, conds map[string]settings.Condition) {
	conditionhold.ResetPausedProbesAtStore(ctx, storePath, conds)
}

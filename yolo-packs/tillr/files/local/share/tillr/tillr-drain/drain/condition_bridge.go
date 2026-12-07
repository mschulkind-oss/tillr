package drain

import (
	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases and forwarding wrappers to tools/tillr-drain/internal/conditionhold.
type (
	ConditionWaitRef   = conditionhold.ConditionWaitRef
	ConditionWaiter    = conditionhold.ConditionWaiter
	ConditionHoldGroup = conditionhold.ConditionHoldGroup
	conditionRowInput  = conditionhold.RowInput
)

func readConditionWaits(r *store.Reader) (map[string][]item.ConditionWait, error) {
	return conditionhold.Load(r)
}

func conditionKeys(waits []item.ConditionWait) []string { return conditionhold.Keys(waits) }

func conditionWaitRefs(waits []item.ConditionWait) []ConditionWaitRef {
	return conditionhold.Refs(waits)
}

func buildConditionGroups(rows []conditionRowInput, storePath, reasonPrefix, class, mover string) []ConditionHoldGroup {
	return conditionhold.BuildGroups(rows, storePath, reasonPrefix, class, mover)
}

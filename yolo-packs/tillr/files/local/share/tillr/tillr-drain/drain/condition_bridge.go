package drain

import (
	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// Forwarding wrappers to tools/tillr-drain/internal/conditionhold.
func readConditionWaits(r *store.Reader) (map[string][]item.ConditionWait, error) {
	return conditionhold.Load(r)
}

func conditionKeys(waits []item.ConditionWait) []string { return conditionhold.Keys(waits) }

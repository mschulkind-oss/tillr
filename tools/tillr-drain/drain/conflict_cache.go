package drain

import (
	"github.com/mschulkind-oss/tillr-drain/internal/conflictcache"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func readConflictsCached(r *store.Reader) (map[string]item.Conflict, error) {
	return conflictcache.Read(r)
}

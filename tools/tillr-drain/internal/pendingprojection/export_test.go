package pendingprojection

import "github.com/mschulkind-oss/tillr/store"

func HistorySQLForTest(r *store.Reader) (string, error) { return historySQL(r) }

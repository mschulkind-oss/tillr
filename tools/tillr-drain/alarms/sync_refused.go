package alarms

import "github.com/mschulkind-oss/tillr/event"

// SyncRefusedKind is recorded when the loop's document sync was refused by the item
// binary (a placement the narrowed sync cannot make, say). The loop keeps running on
// the queue the store holds and tries the sync again on its schedule; the watch rule
// drain-sync-refused reads these events.
const SyncRefusedKind = "drain.sync-refused"

func init() {
	if err := event.Register(SyncRefusedKind, "drain"); err != nil {
		panic(err)
	}
}

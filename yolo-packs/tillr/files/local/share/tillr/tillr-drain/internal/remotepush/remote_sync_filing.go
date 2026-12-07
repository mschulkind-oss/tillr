package remotepush

import "github.com/mschulkind-oss/tillr-drain/remotesync"

func RemoteSyncConflictError(st remotesync.RemoteSyncState, trunkRef, who, reason string) *PushStateError {
	return &PushStateError{
		Kind: remotesync.PushKindConflict, RemoteTip: st.RemoteTip, Escalated: who,
		Detail: remotesync.RemoteSyncConflictError(st, trunkRef, who, reason),
	}
}

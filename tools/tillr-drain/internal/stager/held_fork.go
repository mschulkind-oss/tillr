package stager

import (
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
)

const ForkPatchPrefix = remotesync.ForkPatchPrefix

func ForkTargetAtLane(root, ref, lane string) (ForkTarget, error) {
	t, err := remotesync.ForkTargetAtLane(root, ref, lane)
	if err != nil {
		return ForkTarget{}, drainmodel.Externalf("%v", err)
	}
	return t, nil
}

func CheckHeldStagePath(path string) error {
	if err := remotesync.CheckHeldStagePath(path); err != nil {
		return drainmodel.Externalf("%v", err)
	}
	return nil
}

func RebaseHeldPath(path, from, to string) string {
	return remotesync.RebaseHeldPath(path, from, to)
}

func RebindForkFence(body string, from, to ForkTarget) string {
	return remotesync.RebindForkFence(body, from, to)
}

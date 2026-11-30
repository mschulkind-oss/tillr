//go:build !linux

package run

import (
	"errors"
	"os/exec"
)

func prepareLaneConfinementCmd(_ *exec.Cmd, _ LaneConfinement) (error, error) {
	return errors.New("per-run PID and mount namespaces need Linux"), nil
}

func attachNSStatusPipe(_ *exec.Cmd) laneStatusPipe {
	return nil
}

//go:build !linux && !darwin

package stallwatch

import (
	"fmt"
	"io"
	"os"
	"os/exec"
)

func startAccountedCommand(cmd *exec.Cmd, detector string) (func(int, *os.File) (watchSample, error), io.Closer, error) {
	resolved, err := resolveStallDetector(detector)
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return clockSampler(nil, fmt.Errorf("stall detector %q requires Linux", resolved)), nil, nil
}

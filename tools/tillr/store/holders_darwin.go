//go:build darwin

package store

import (
	"errors"
	"os"
	"os/exec"
)

// otherProcessesHolding uses `lsof -F p` on Darwin to report other processes
// that hold the store's database file or its shared-memory (-shm) file open.
func otherProcessesHolding(path string) ([]int, error) {
	var targets []string
	for _, name := range []string{path, path + "-shm"} {
		if _, err := os.Stat(name); err == nil {
			targets = append(targets, name)
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	if len(targets) == 0 {
		return nil, nil
	}
	args := append([]string{"-F", "p", "--"}, targets...)
	out, err := exec.Command("lsof", args...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(out) == 0 {
			return nil, nil
		}
		if len(out) == 0 {
			return nil, err
		}
	}
	return parseLsofHolders(out, os.Getpid()), nil
}

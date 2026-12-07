//go:build !linux

package trials

import (
	"errors"
	"syscall"
)

type pidNSAttempt struct {
	how   string
	flags uintptr
	user  bool
}

func pidNamespaceAttempts() []pidNSAttempt {
	return nil
}

func applyWriterCloneAttr(_ *syscall.SysProcAttr, cloneflags uintptr, userNS bool) error {
	if cloneflags != 0 || userNS {
		return errors.New("PID namespaces are only supported on Linux")
	}
	return nil
}

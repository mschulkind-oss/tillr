//go:build linux

package trials

import (
	"os"
	"syscall"
)

type pidNSAttempt struct {
	how   string
	flags uintptr
	user  bool
}

func pidNamespaceAttempts() []pidNSAttempt {
	return []pidNSAttempt{
		{"CLONE_NEWPID", syscall.CLONE_NEWPID, false},
		{"CLONE_NEWUSER|CLONE_NEWPID", syscall.CLONE_NEWPID, true},
	}
}

func applyWriterCloneAttr(attr *syscall.SysProcAttr, cloneflags uintptr, userNS bool) error {
	attr.Cloneflags = cloneflags
	if userNS {
		uid, gid := os.Getuid(), os.Getgid()
		attr.Cloneflags |= syscall.CLONE_NEWUSER
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}}
	}
	return nil
}

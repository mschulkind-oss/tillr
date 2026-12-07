//go:build linux

package keep

import (
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

func setTestProcessName(name string) {
	nameBytes := append([]byte(name), 0)
	_, _, _ = unix.Syscall(unix.SYS_PRCTL, unix.PR_SET_NAME, uintptr(unsafe.Pointer(&nameBytes[0])), 0)
}

func sendThreadSIGTERM() error {
	return unix.Tgkill(os.Getpid(), unix.Gettid(), unix.SIGTERM)
}

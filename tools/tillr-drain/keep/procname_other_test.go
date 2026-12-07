//go:build !linux

package keep

import (
	"os"

	"golang.org/x/sys/unix"
)

func setTestProcessName(string) {}

func sendThreadSIGTERM() error {
	return unix.Kill(os.Getpid(), unix.SIGTERM)
}

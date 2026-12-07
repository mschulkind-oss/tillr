//go:build !linux && !darwin

package land

import "golang.org/x/sys/unix"

func renameNoReplace(int, string, string) error {
	return unix.ENOSYS
}

func renameExchange(int, string, string) error {
	return unix.ENOSYS
}

//go:build !linux

package main

import (
	"syscall"

	"github.com/mschulkind-oss/tillr/procgroup"
)

func checkGroupAlive(pgid int) (bool, error) {
	err := procgroup.Signal(pgid, 0)
	if err == syscall.ESRCH {
		return false, nil
	}
	return err == nil, err
}

//go:build !linux

package procguard

import "syscall"

func setCgroupFD(*syscall.SysProcAttr, int) {}

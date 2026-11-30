//go:build !linux

package scenario

import "os/exec"

// CanUseLoopbackNetNS reports false on non-Linux hosts; fail-closed proxy
// variables still enforce loopback-only isolation.
func CanUseLoopbackNetNS() bool { return false }

// WrapLoopbackNetNS is a no-op on non-Linux hosts.
func WrapLoopbackNetNS(cmd *exec.Cmd) bool { return false }

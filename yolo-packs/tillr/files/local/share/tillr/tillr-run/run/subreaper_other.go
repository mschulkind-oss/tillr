//go:build !linux

package run

import "os/exec"

func setChildSubreaper() error { return nil }

func startSubreaperCmd(cmd *exec.Cmd, _ map[int]bool) (func(), error) {
	return func() {}, cmd.Start()
}

func reapSubreaperZombies(int, map[int]struct{}) {}

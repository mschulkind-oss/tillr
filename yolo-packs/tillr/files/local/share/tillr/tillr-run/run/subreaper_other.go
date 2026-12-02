//go:build !linux

package run

func setChildSubreaper() error { return nil }

func reapSubreaperZombies() {}

//go:build !linux

package storelog

func selfWriteBytes() int64 { return 0 }

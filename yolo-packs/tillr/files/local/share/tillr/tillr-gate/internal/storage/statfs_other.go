//go:build !unix

package storage

import "errors"

func statfsHeadroom(string) (uint64, uint64, uint64, uint64, error) {
	return 0, 0, 0, 0, errors.New("statfs not supported on this platform")
}

func statfsBytes(dir string) (uint64, uint64, error) {
	total, avail, _, _, err := statfsHeadroom(dir)
	return total, avail, err
}

func sameFilesystem(string, string) bool { return true }

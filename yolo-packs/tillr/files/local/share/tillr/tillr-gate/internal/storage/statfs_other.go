//go:build !unix

package storage

import "errors"

func statfsBytes(string) (uint64, uint64, error) {
	return 0, 0, errors.New("statfs not supported on this platform")
}

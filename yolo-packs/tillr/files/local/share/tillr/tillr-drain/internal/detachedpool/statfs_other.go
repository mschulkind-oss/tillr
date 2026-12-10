//go:build !unix

package detachedpool

import "errors"

func statfsBytes(string) (uint64, uint64, error) {
	return 0, 0, errors.New("statfs unavailable on this platform")
}

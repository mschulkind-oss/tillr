//go:build unix

package storage

import (
	"os"
	"syscall"
)

func statfsHeadroom(dir string) (total, avail, inodes, freeInodes uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, 0, 0, err
	}
	if st.Bsize <= 0 {
		return 0, 0, uint64(st.Files), uint64(st.Ffree), nil
	}
	bsize := uint64(st.Bsize)
	return uint64(st.Blocks) * bsize, uint64(st.Bavail) * bsize, uint64(st.Files), uint64(st.Ffree), nil
}

func statfsBytes(dir string) (total, avail uint64, err error) {
	total, avail, _, _, err = statfsHeadroom(dir)
	return total, avail, err
}

func sameFilesystem(a, b string) bool {
	aInfo, aErr := os.Stat(a)
	bInfo, bErr := os.Stat(b)
	if aErr != nil || bErr != nil {
		return true
	}
	aStat, aOK := aInfo.Sys().(*syscall.Stat_t)
	bStat, bOK := bInfo.Sys().(*syscall.Stat_t)
	return !aOK || !bOK || aStat.Dev == bStat.Dev
}

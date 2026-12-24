//go:build unix

package storage

import "syscall"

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

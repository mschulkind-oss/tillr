package lanelock

import (
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"syscall"
)

// Keep a bounded set of stable inodes outside the directories GC can remove.
// Claims share a stripe, so even parallel nodes that hash alike can claim together.
func stripe(root, lane string) string {
	return filepath.Join(root, ".claim-locks", fmt.Sprintf("%03x", crc32.ChecksumIEEE([]byte(lane))%4096))
}

func TryClaim(root, lane string) (func(), bool, error) {
	return tryLock(stripe(root, lane), syscall.LOCK_SH)
}

func TryCollect(root, lane string) (func(), bool, error) {
	return tryLock(stripe(root, lane), syscall.LOCK_EX)
}

func TryStage(lockPath string) (func(), bool, error) {
	return tryLock(lockPath, syscall.LOCK_EX)
}

func tryLock(lockPath string, mode int) (func(), bool, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, true, nil
}

//go:build !linux && !darwin

package keep

import "golang.org/x/sys/unix"

func keeperSupported() bool { return false }

func Process(int) (ProcInfo, bool) { return ProcInfo{}, false }

func LoopArgv(int) ([]string, bool) { return nil, false }

func procCwdPath(int) string { return "" }

func procExeBase(int) string { return "" }

func listSameUIDPIDs(int) ([]int, error) { return nil, unix.ENOSYS }

func procHandles(int) ([]string, error) { return nil, unix.ENOSYS }

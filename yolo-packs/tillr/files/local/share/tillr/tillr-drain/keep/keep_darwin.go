//go:build darwin

package keep

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	darwinSZomb   = 5
	kernProcArgs2 = 49
)

func keeperSupported() bool { return true }

func darwinProcStart(kp *unix.KinfoProc) string {
	return fmt.Sprintf("%d.%06d", kp.Proc.P_starttime.Sec, kp.Proc.P_starttime.Usec)
}

func Process(pid int) (ProcInfo, bool) {
	if pid <= 0 {
		return ProcInfo{}, false
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return ProcInfo{}, false
	}
	commBytes := kp.Proc.P_comm[:]
	if idx := bytes.IndexByte(commBytes, 0); idx >= 0 {
		commBytes = commBytes[:idx]
	}
	state := "R"
	if kp.Proc.P_stat == darwinSZomb {
		state = "Z"
	}
	return ProcInfo{
		Comm:  strings.TrimSpace(string(commBytes)),
		Start: darwinProcStart(kp),
		State: state,
	}, true
}

func readDarwinProcArgs(pid int) (string, []string, bool) {
	mib := [3]int32{unix.CTL_KERN, kernProcArgs2, int32(pid)}
	var size uintptr
	_, _, errno := unix.Syscall6(unix.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3, 0, uintptr(unsafe.Pointer(&size)), 0, 0)
	if errno != 0 || size < 4 {
		return "", nil, false
	}
	buf := make([]byte, size)
	_, _, errno = unix.Syscall6(unix.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib[0])), 3, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), 0, 0)
	if errno != 0 {
		return "", nil, false
	}
	return parseDarwinProcArgs(buf[:size])
}

func LoopArgv(pid int) ([]string, bool) {
	_, argv, ok := readDarwinProcArgs(pid)
	if !ok {
		return nil, false
	}
	return loopArgvFromArgs(argv)
}

func procCwdPath(pid int) string {
	out, err := exec.Command("lsof", "-a", "-d", "cwd", "-F", "n", "-p", strconv.Itoa(pid)).Output()
	if err != nil && len(out) == 0 {
		return ""
	}
	for _, path := range parseLsofFieldN(out) {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			return resolved
		}
		return path
	}
	return ""
}

func procExeBase(pid int) string {
	exe, _, ok := readDarwinProcArgs(pid)
	if !ok || exe == "" {
		return ""
	}
	return filepath.Base(exe)
}

func listSameUIDPIDs(selfPID int) ([]int, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	var pids []int
	for i := range all {
		pid := int(all[i].Proc.P_pid)
		if pid <= 0 || pid == selfPID {
			continue
		}
		if all[i].Eproc.Ucred.Uid != uid {
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

func procHandles(pid int) ([]string, error) {
	out, err := exec.Command("lsof", "-F", "n", "-p", strconv.Itoa(pid)).Output()
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return parseLsofFieldN(out), nil
}

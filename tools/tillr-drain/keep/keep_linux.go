//go:build linux

package keep

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func keeperSupported() bool {
	info, err := os.Stat("/proc/self/comm")
	return err == nil && !info.IsDir()
}

// Process returns the kernel name, birth time, and state for pid, or false after exit.
func Process(pid int) (ProcInfo, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	statRaw, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return ProcInfo{}, false
	}
	commRaw, err := os.ReadFile(filepath.Join(dir, "comm"))
	if err != nil {
		return ProcInfo{}, false
	}
	statStr := string(statRaw)
	idx := strings.LastIndex(statStr, ") ")
	if idx < 0 {
		return ProcInfo{}, false
	}
	fields := strings.Fields(statStr[idx+2:])
	if len(fields) <= 19 {
		return ProcInfo{}, false
	}
	return ProcInfo{
		Comm:  strings.TrimSpace(string(commRaw)),
		Start: fields[19],
		State: fields[0],
	}, true
}

// LoopArgv returns the arguments after `tillr-drain` for pid, or false.
func LoopArgv(pid int) ([]string, bool) {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	parts := bytes.Split(raw, []byte{0})
	if len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	argv := make([]string, len(parts))
	for i, p := range parts {
		argv[i] = string(p)
	}
	limit := 2
	if len(argv) < limit {
		limit = len(argv)
	}
	for i := 0; i < limit; i++ {
		if drainNameRE.MatchString(filepath.Base(argv[i])) {
			return argv[i+1:], true
		}
	}
	return nil, false
}

func procCwdPath(pid int) string {
	cwd, _ := filepath.EvalSymlinks(filepath.Join("/proc", strconv.Itoa(pid), "cwd"))
	return cwd
}

func procExeBase(pid int) string {
	exe, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	return filepath.Base(exe)
}

func listSameUIDPIDs(selfPID int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	uid := uint32(os.Getuid())
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || pid == selfPID {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		st, err := os.Stat(dir)
		if err != nil {
			continue
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || sys.Uid != uid {
			continue
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

func procHandles(pid int) ([]string, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			out = append(out, target)
		}
	}
	return out, nil
}

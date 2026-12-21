package run

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// ProcessStoreIdentity returns the canonical resolved path for a store file.
func ProcessStoreIdentity(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

// ProcessStart returns the kernel start time field from /proc/<pid>/stat, or ""
// if the process is a zombie ('Z').
func ProcessStart(pid int) (string, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	end := strings.LastIndexByte(string(raw), ')')
	if end < 0 {
		return "", fmt.Errorf("process %d has malformed stat", pid)
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 20 {
		return "", fmt.Errorf("process %d stat has no start time", pid)
	}
	if fields[0] == "Z" {
		return "", nil
	}
	return fields[19], nil
}

// ProcessGone answers whether err means the /proc entry no longer exists.
func ProcessGone(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, syscall.ESRCH)
}

// RunProcessEnvironment reads /proc/<pid>/environ only when the process is owned by uid.
// A denied environment read still supplies no markers, even if the process directory
// passed the ownership check.
func RunProcessEnvironment(dir string, uid uint32) ([]byte, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, fmt.Errorf("process ownership unavailable for %s", dir)
	}
	if stat.Uid != uid {
		return nil, nil
	}
	env, err := os.ReadFile(filepath.Join(dir, "environ"))
	if errors.Is(err, os.ErrPermission) {
		return nil, nil
	}
	return env, err
}

// IsRunFaceArgv answers whether a process's raw cmdline is a run face's: `tillr-run exec`
// with the --input and --lane-root flags. An adapter and its children inherit the run's
// markers but never this argv, which is how a face is told from what it started.
func IsRunFaceArgv(cmdline []byte) bool {
	args := bytes.Split(cmdline, []byte{0})
	if len(args) < 3 || string(args[1]) != "exec" {
		return false
	}
	flags := string(bytes.Join(args[2:], []byte{' '}))
	return strings.Contains(flags, "--input ") && strings.Contains(flags, "--lane-root ")
}

// LiveRunIDs answers, from one process-table scan, every run ID a live process
// carries for this store: run faces and their adapters inherit both markers.
func LiveRunIDs(storePath string) (map[string]bool, error) {
	live, _, err := LiveRunProcessIDs(storePath)
	return live, err
}

// LiveRunProcessIDs is LiveRunIDs and, from the same scan, the run IDs whose run face
// itself is alive (IsRunFaceArgv), as opposed to only an adapter or a stray child of one.
func LiveRunProcessIDs(storePath string) (live, faces map[string]bool, err error) {
	storePath, err = ProcessStoreIdentity(storePath)
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir("/proc")
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, map[string]bool{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	live, faces = map[string]bool{}, map[string]bool{}
	uid := uint32(os.Geteuid())
	self := os.Getpid()
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == self {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		start, err := ProcessStart(pid)
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("checking process %d before recovering runs: %w", pid, err)
		}
		if start == "" {
			continue
		}
		env, err := RunProcessEnvironment(dir, uid)
		if ProcessGone(err) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("checking process %d before recovering runs: %w", pid, err)
		}
		runID, hasStore := "", false
		for _, v := range bytes.Split(env, []byte{0}) {
			if id, ok := strings.CutPrefix(string(v), "TILLR_RUN_ID="); ok {
				runID = id
			}
			hasStore = hasStore || string(v) == "TILLR_LOOP_STORE="+storePath
		}
		if !hasStore || runID == "" {
			continue
		}
		live[runID] = true
		if !faces[runID] {
			argv, err := os.ReadFile(filepath.Join(dir, "cmdline"))
			if ProcessGone(err) {
				continue
			}
			if err != nil {
				return nil, nil, fmt.Errorf("checking process %d before recovering runs: %w", pid, err)
			}
			faces[runID] = IsRunFaceArgv(argv)
		}
	}
	return live, faces, nil
}

// RunnerProcessLive answers whether the recorded (pid, start) process is still alive
// and not a zombie or recycled PID.
func RunnerProcessLive(pid int, start string) (bool, error) {
	if pid <= 0 || start == "" {
		return false, nil
	}
	cur, err := ProcessStart(pid)
	if ProcessGone(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if cur == "" || cur != start {
		return false, nil
	}
	return true, nil
}

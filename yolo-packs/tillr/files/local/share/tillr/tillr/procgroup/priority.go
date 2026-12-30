package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const (
	// SubprocessNiceEnv overrides the default nice level for background worker
	// and gate subprocesses. Set to "off"/"none"/"0" to disable, or an integer
	// 1..19 (default 10 when used directly).
	SubprocessNiceEnv = "TILLR_SUBPROCESS_NICE"

	// SubprocessIONiceEnv overrides best-effort I/O scheduling priority for
	// background worker and gate subprocesses. Supported values: "off"/"none"/"0",
	// "idle"/"3", "best-effort"/"be"/"2", or "best-effort:<0-7>"/"be:<0-7>"/"2:<0-7>".
	// Defaults to best-effort lowest (class 2, level 7).
	SubprocessIONiceEnv = "TILLR_SUBPROCESS_IONICE"

	// DefaultSubprocessNice is the default POSIX nice level applied to
	// background gate/worker subprocesses when no finer class offset is active.
	DefaultSubprocessNice = 10

	IONiceClassOff        = 0
	IONiceClassBestEffort = 2
	IONiceClassIdle       = 3
	DefaultIONiceLevel    = 7
)

// PriorityPolicy describes the desired CPU nice and best-effort I/O priority
// for a background subprocess.
type PriorityPolicy struct {
	NiceDisabled bool
	NiceLevel    int
	IONiceClass  int
	IONiceLevel  int
}

// WrapResult reports which wrappers were applied by WrapCmdPriority.
type WrapResult struct {
	NiceApplied   bool
	IONiceApplied bool
}

var (
	getProcessNiceFn   = processNice
	setProcessNiceFn   = setPriority
	setBatchScheduleFn = setBatchSchedule
	setIOPriorityFn    = setIOPriority
	ioniceProbeCache   sync.Map
)

// ClampNice clamps a POSIX nice target to [0, 19].
func ClampNice(n int) int {
	if n < 0 {
		return 0
	}
	if n > 19 {
		return 19
	}
	return n
}

func clampIONiceLevel(n int) int {
	if n < 0 {
		return 0
	}
	if n > 7 {
		return 7
	}
	return n
}

// ParseNiceSetting parses a nice configuration string.
// Empty/unparseable values fall back to defaultNice.
// "off", "none", "disabled", "false", or <= 0 disables nice adjustment.
func ParseNiceSetting(raw string, defaultNice int) (int, bool) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		d := ClampNice(defaultNice)
		return d, d <= 0
	}
	switch s {
	case "off", "none", "disabled", "false":
		return 0, true
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		d := ClampNice(defaultNice)
		return d, d <= 0
	}
	if n <= 0 {
		return 0, true
	}
	return ClampNice(n), false
}

// ParseIONiceSetting parses an ionice configuration string.
// Empty/unparseable values default to best-effort lowest (class 2, level 7).
func ParseIONiceSetting(raw string) (int, int) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return IONiceClassBestEffort, DefaultIONiceLevel
	}
	switch s {
	case "off", "none", "disabled", "false", "0":
		return IONiceClassOff, 0
	case "idle", "3":
		return IONiceClassIdle, 0
	case "best-effort", "be", "2":
		return IONiceClassBestEffort, DefaultIONiceLevel
	}
	if prefix, suffix, ok := strings.Cut(s, ":"); ok {
		if prefix == "best-effort" || prefix == "be" || prefix == "2" {
			if lvl, err := strconv.Atoi(strings.TrimSpace(suffix)); err == nil {
				return IONiceClassBestEffort, clampIONiceLevel(lvl)
			}
		}
	}
	return IONiceClassBestEffort, DefaultIONiceLevel
}

// ResolvePriorityPolicy resolves CPU nice and best-effort I/O priority from the
// first non-empty environment variable in niceEnvKeys / ioniceEnvKeys, falling
// back to SubprocessNiceEnv / SubprocessIONiceEnv and then defaults.
func ResolvePriorityPolicy(defaultNice int, niceEnvKeys, ioniceEnvKeys []string) PriorityPolicy {
	rawNice := firstNonEmptyEnv(niceEnvKeys, SubprocessNiceEnv)
	rawIONice := firstNonEmptyEnv(ioniceEnvKeys, SubprocessIONiceEnv)
	niceLevel, niceDisabled := ParseNiceSetting(rawNice, defaultNice)
	ioClass, ioLevel := ParseIONiceSetting(rawIONice)
	return PriorityPolicy{
		NiceDisabled: niceDisabled,
		NiceLevel:    niceLevel,
		IONiceClass:  ioClass,
		IONiceLevel:  ioLevel,
	}
}

func firstNonEmptyEnv(keys []string, fallback string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	if fallback != "" {
		if v := strings.TrimSpace(os.Getenv(fallback)); v != "" {
			return v
		}
	}
	return ""
}

// CurrentProcessNice returns the current process's POSIX nice value, or 0 if
// it cannot be read.
func CurrentProcessNice() int {
	n, err := getProcessNiceFn(0)
	if err != nil {
		return 0
	}
	return n
}

// ApplyNiceBestEffort raises the nice value (lowers CPU priority) of pid
// (0 = current process) to at least targetNice. It never lowers an already
// higher nice value and degrades gracefully with nil on EPERM/EACCES/ESRCH/ENOSYS.
func ApplyNiceBestEffort(pid int, targetNice int) error {
	target := ClampNice(targetNice)
	if cur, err := getProcessNiceFn(pid); err == nil && cur >= target {
		return nil
	}
	err := setProcessNiceFn(pid, target)
	if err == nil || isBenignPriorityErr(err) {
		return nil
	}
	return err
}

// ApplyIONiceBestEffort applies best-effort (or idle) I/O scheduling priority
// to pid (0 = current process) on Linux and is a no-op on other platforms.
// It degrades gracefully with nil when privileges or kernel support are absent.
func ApplyIONiceBestEffort(pid int, class, level int) error {
	if class == IONiceClassOff {
		return nil
	}
	lvl := 0
	if class == IONiceClassBestEffort {
		lvl = clampIONiceLevel(level)
	}
	err := setIOPriorityFn(pid, class, lvl)
	if err == nil || isBenignPriorityErr(err) {
		return nil
	}
	return nil
}

// ApplyBatchScheduleBestEffort switches pid (0 = current process) to
// SCHED_BATCH on Linux, degrading gracefully with nil when privileges or kernel
// support are absent.
func ApplyBatchScheduleBestEffort(pid int) error {
	err := setBatchScheduleFn(pid)
	if err == nil || isBenignPriorityErr(err) {
		return nil
	}
	return err
}

// ApplyPriorityToPID applies CPU nice, best-effort SCHED_BATCH, and best-effort
// I/O priority from policy to pid (0 = current process), degrading gracefully
// with zero error.
func ApplyPriorityToPID(pid int, policy PriorityPolicy) {
	if !policy.NiceDisabled && policy.NiceLevel > 0 {
		_ = ApplyNiceBestEffort(pid, policy.NiceLevel)
		_ = ApplyBatchScheduleBestEffort(pid)
	}
	if policy.IONiceClass != IONiceClassOff {
		_ = ApplyIONiceBestEffort(pid, policy.IONiceClass, policy.IONiceLevel)
	}
}

func isBenignPriorityErr(err error) bool {
	return errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES) ||
		errors.Is(err, syscall.ESRCH) ||
		errors.Is(err, syscall.ENOSYS) ||
		errors.Is(err, syscall.EINVAL)
}

// WrapCmdPriority wraps cmd with ionice (when on PATH and permitted) and/or
// nice (when on PATH) according to policy. It degrades gracefully with zero
// error when either tool is absent or refused inside containers/jails.
func WrapCmdPriority(cmd *exec.Cmd, policy PriorityPolicy) WrapResult {
	return WrapCmdPriorityWithDeps(cmd, policy, exec.LookPath, probeIONiceCached)
}

// WrapCmdPriorityWithDeps is the testable core of WrapCmdPriority with
// injectable PATH lookup and ionice permission probe.
func WrapCmdPriorityWithDeps(
	cmd *exec.Cmd,
	policy PriorityPolicy,
	lookPath func(string) (string, error),
	probeIONice func(ionicePath string, class, level int) bool,
) WrapResult {
	var res WrapResult
	if cmd == nil || cmd.Err != nil {
		return res
	}
	origArgs := cmd.Args
	if len(origArgs) == 0 {
		if cmd.Path == "" {
			return res
		}
		origArgs = []string{cmd.Path}
	}

	var prefix []string
	if policy.IONiceClass != IONiceClassOff && lookPath != nil {
		if ionicePath, err := lookPath("ionice"); err == nil && ionicePath != "" {
			lvl := 0
			if policy.IONiceClass == IONiceClassBestEffort {
				lvl = clampIONiceLevel(policy.IONiceLevel)
			}
			if probeIONice == nil || probeIONice(ionicePath, policy.IONiceClass, lvl) {
				prefix = append(prefix, ionicePath, "-c", strconv.Itoa(policy.IONiceClass))
				if policy.IONiceClass == IONiceClassBestEffort {
					prefix = append(prefix, "-n", strconv.Itoa(lvl))
				}
				res.IONiceApplied = true
			}
		}
	}

	if !policy.NiceDisabled && policy.NiceLevel > 0 && lookPath != nil {
		if nicePath, err := lookPath("nice"); err == nil && nicePath != "" {
			prefix = append(prefix, nicePath, "-n", strconv.Itoa(ClampNice(policy.NiceLevel)))
			res.NiceApplied = true
		}
	}

	if len(prefix) == 0 {
		return res
	}
	wrapped := make([]string, 0, len(prefix)+len(origArgs))
	wrapped = append(wrapped, prefix...)
	wrapped = append(wrapped, origArgs...)
	cmd.Path = prefix[0]
	cmd.Args = wrapped
	return res
}

type ioniceProbeKey struct {
	path  string
	class int
	level int
}

func probeIONiceCached(ionicePath string, class, level int) bool {
	key := ioniceProbeKey{path: ionicePath, class: class, level: level}
	if cached, ok := ioniceProbeCache.Load(key); ok {
		return cached.(bool)
	}
	args := []string{"-c", strconv.Itoa(class)}
	if class == IONiceClassBestEffort {
		args = append(args, "-n", strconv.Itoa(level))
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		ioniceProbeCache.Store(key, false)
		return false
	}
	args = append(args, truePath)
	ok := exec.Command(ionicePath, args...).Run() == nil
	ioniceProbeCache.Store(key, ok)
	return ok
}

//go:build linux

package run

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	roMountNSExecEnv   = "TILLR_RO_NS_EXEC"
	roMountNSConfigEnv = "TILLR_RO_NS_CONFIG"
)

func openNSStatusFile() *os.File {
	raw := os.Getenv("TILLR_NS_STATUS_FD")
	if raw == "" {
		return nil
	}
	fd, err := strconv.Atoi(raw)
	if err != nil || fd < 3 {
		return nil
	}
	return os.NewFile(uintptr(fd), "ns-status")
}

func init() {
	if os.Getenv("TILLR_TRIAGE_NS_PROBE") == "1" {
		if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
			store.FlushSQLiteTraceAtExit()
			os.Exit(1)
		}
		store.FlushSQLiteTraceAtExit()
		os.Exit(0)
	}
	if os.Getenv(roMountNSExecEnv) == "1" {
		if err := runInReadOnlyMountNamespace(); err != nil {
			if sf := openNSStatusFile(); sf != nil {
				_, _ = fmt.Fprintf(sf, "err:%s\n", strings.ReplaceAll(err.Error(), "\n", " "))
				_ = sf.Close()
			}
			fmt.Fprintf(os.Stderr, "read-only mount namespace setup failed: %v\n", err)
			store.FlushSQLiteTraceAtExit()
			os.Exit(2)
		}
	}
}

// CanUseReadOnlyMountNS reports whether this process can unshare a private
// Linux mount namespace (CLONE_NEWNS) and mark "/" private.
func CanUseReadOnlyMountNS() bool {
	return canUseTriageMountNS()
}

func canUseTriageMountNS() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	cmd := exec.Command(self)
	cmd.Env = []string{"TILLR_TRIAGE_NS_PROBE=1"}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Unshareflags: syscall.CLONE_NEWNS,
	}
	return cmd.Run() == nil
}

// PrepareReadOnlyMountCmd rewrites cmd to re-exec the current binary inside a
// private Linux mount namespace (CLONE_NEWNS), apply cfg.Mounts in order,
// chdir to cfg.WorkDir, and exec cfg.TargetPath with cfg.TargetArgs.
// Returns (false, nil) when unprivileged CLONE_NEWNS is unavailable so callers
// can apply a userspace fallback.
func PrepareReadOnlyMountCmd(cmd *exec.Cmd, cfg ReadOnlyMountConfig) (bool, error) {
	if !CanUseReadOnlyMountNS() {
		return false, nil
	}
	return prepareNSCmd(cmd, cfg)
}

// prepareNSCmd is PrepareReadOnlyMountCmd without the capability probe; cfg.NewPID selects
// CLONE_NEWPID|CLONE_NEWNS on the child instead of an unshare of the mount namespace.
func prepareNSCmd(cmd *exec.Cmd, cfg ReadOnlyMountConfig) (bool, error) {
	if cfg.TargetPath == "" {
		return false, Internalf("read-only mount namespace requires a target executable path")
	}
	self, err := os.Executable()
	if err != nil {
		return false, Internalf("resolving executable for read-only mount namespace: %v", err)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		return false, Internalf("encoding read-only mount namespace config: %v", err)
	}
	cmd.Path = self
	cmd.Args = append([]string{self}, cfg.TargetArgs...)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if cfg.NewPID {
		cmd.SysProcAttr.Cloneflags = syscall.CLONE_NEWPID | syscall.CLONE_NEWNS
	} else {
		cmd.SysProcAttr.Unshareflags = syscall.CLONE_NEWNS
	}
	cmd.Env = append(cmd.Env,
		roMountNSExecEnv+"=1",
		roMountNSConfigEnv+"="+string(encoded),
	)
	return true, nil
}

func triagePiSessionDirs(env []string) ([]string, error) {
	var dirs []string
	seen := map[string]bool{}
	for _, key := range []string{"TILLR_DEPLOYED_PI_AGENT_DIR", "PI_CODING_AGENT_DIR"} {
		agentDir := strings.TrimSpace(lookupEnvValue(env, key))
		if agentDir == "" {
			continue
		}
		sessions := filepath.Join(agentDir, "sessions")
		if err := os.MkdirAll(sessions, 0o755); err != nil {
			return nil, Internalf("creating triage Pi sessions directory %q from %s: %v", sessions, key, err)
		}
		resolved := canonicalPath(sessions)
		if resolved == "" || seen[resolved] {
			continue
		}
		seen[resolved] = true
		dirs = append(dirs, resolved)
	}
	return dirs, nil
}

// triageTempDirEnvKeys are the environment keys whose values a triage run writes temp files into.
// Each is read on its own: TMPDIR, TILLR_RUN_TMPDIR and GOTMPDIR need not be equal.
var triageTempDirEnvKeys = []string{"TMPDIR", "TILLR_RUN_TMPDIR", "GOTMPDIR"}

// triageWritableTempDirs returns the effective temp dirs of a triage run that must stay writable
// inside its mount namespace, so a pre-model temp file (the Pi feature probe's mktemp under spill
// pressure) can be created. A key's value counts only when it is one of the temp dirs this run
// allocated (allocated: its spill dir and its run temp dir), so a directory that merely shares a
// name such as run-tmp elsewhere in the checkout never qualifies. It must also lie under the
// repository root or the lane root, where the namespace binds read-only, and must not be a path the
// namespace keeps read-only: the root, the lane root, the store, the workdir, an ancestor of any of
// them, or another lane's or the store's contents.
func triageWritableTempDirs(env, allocated []string, root, store, laneRoot, laneDir, workDir string) []string {
	allowed := map[string]bool{}
	for _, dir := range allocated {
		if strings.TrimSpace(dir) != "" {
			allowed[canonicalPathWithMissing(dir)] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, key := range triageTempDirEnvKeys {
		value := strings.TrimSpace(lookupEnvValue(env, key))
		if value == "" {
			continue
		}
		clean := canonicalPathWithMissing(value)
		if clean == "" || !allowed[clean] || seen[clean] {
			continue
		}
		if !isUnderAny(clean, root, laneRoot) {
			continue
		}
		if triageTempDirProtected(clean, root, laneRoot, laneDir, workDir, store) {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

// isUnderAny reports whether p lies under one of the non-empty dirs.
func isUnderAny(p string, dirs ...string) bool {
	for _, dir := range dirs {
		if dir != "" && isUnder(p, canonicalPathWithMissing(dir)) {
			return true
		}
	}
	return false
}

// triageTempDirProtected reports whether a temp dir would re-mount a path the namespace keeps
// read-only or writable only for its own purpose. A temp dir inside the workdir is refused, since
// the workdir is re-mounted read-only over the repository view. Otherwise the run's own laneDir is
// never protected, and a temp dir is refused when it is the root, the lane root, the store or the
// workdir, or an ancestor of one of them, and when it sits inside the lane root (another lane), the
// store (items, loop) or the workdir.
func triageTempDirProtected(clean, root, laneRoot, laneDir, workDir, store string) bool {
	if workDir != "" {
		cw := canonicalPathWithMissing(workDir)
		if clean == cw || isUnder(clean, cw) {
			return true
		}
	}
	for _, p := range []string{root, laneRoot, workDir, store} {
		if p == "" {
			continue
		}
		cp := canonicalPathWithMissing(p)
		if clean == cp || isUnder(cp, clean) {
			return true
		}
	}
	if laneDir != "" && isUnder(clean, canonicalPathWithMissing(laneDir)) {
		return false
	}
	return isUnderAny(clean, laneRoot, store, workDir)
}

func triageMountOps(root, laneRoot, laneDir, workDir, durableDir, traceDir, storeDir string, writableDirs ...string) []MountOp {
	var mounts []MountOp
	activeLaneRoot := laneRoot
	if activeLaneRoot == "" && laneDir != "" {
		activeLaneRoot = filepath.Dir(laneDir)
	}
	if root != "" {
		mounts = append(mounts, MountOp{Src: root, Dst: root, ReadOnly: true})
		if storeDir != "" {
			mounts = append(mounts, MountOp{Src: storeDir, Dst: storeDir, ReadOnly: false})
		}
		seenRO := map[string]bool{}
		addRO := func(dir string) {
			if dir == "" {
				return
			}
			clean := filepath.Clean(dir)
			if seenRO[clean] {
				return
			}
			seenRO[clean] = true
			mounts = append(mounts, MountOp{Src: clean, Dst: clean, ReadOnly: true})
		}
		addRO(activeLaneRoot)
		for _, candidate := range []string{
			filepath.Join(root, ".tillr", "lanes"),
			filepath.Join(root, ".tillr", "items"),
			settings.EffectiveLoopDir(root),
		} {
			if info, err := os.Stat(candidate); err == nil && info.IsDir() {
				addRO(candidate)
			}
		}
	}
	if laneDir != "" {
		mounts = append(mounts, MountOp{Src: laneDir, Dst: laneDir, ReadOnly: false})
	}
	if durableDir != "" {
		mounts = append(mounts, MountOp{Src: durableDir, Dst: durableDir, ReadOnly: false})
	}
	if traceDir != "" {
		mounts = append(mounts, MountOp{Src: traceDir, Dst: traceDir, ReadOnly: false})
	}
	rootCanon := canonicalPath(root)
	laneRootCanon := canonicalPath(activeLaneRoot)
	workCanon := canonicalPathWithMissing(workDir)
	seenWritable := map[string]bool{}
	for _, dir := range writableDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		clean := canonicalPathWithMissing(dir)
		if seenWritable[clean] {
			continue
		}
		underRO := (rootCanon != "" && isUnder(clean, rootCanon)) || (laneRootCanon != "" && isUnder(clean, laneRootCanon))
		if !underRO {
			continue
		}
		if workCanon != "" && (clean == workCanon || isUnder(clean, workCanon)) {
			continue
		}
		seenWritable[clean] = true
		_ = os.MkdirAll(clean, 0o755)
		mounts = append(mounts, MountOp{Src: clean, Dst: clean, ReadOnly: false})
	}
	if root != "" && workDir != "" {
		mounts = append(mounts, MountOp{Src: root, Dst: workDir, ReadOnly: true})
	}
	return mounts
}

func prepareTriageExecCmd(cmd *exec.Cmd, adapterPath string, reqArgs []string, root, laneRoot, laneDir, workDir, durableDir, traceDir, storeDir string, allocatedTmp ...string) (bool, error) {
	if !CanUseReadOnlyMountNS() {
		if err := prepareTriageSymlinkView(root, workDir); err != nil {
			return false, err
		}
		return false, nil
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return false, Internalf("creating triage work dir %q: %v", workDir, err)
	}
	if storeDir != "" && !filepath.IsAbs(storeDir) {
		abs, err := filepath.Abs(storeDir)
		if err != nil {
			return false, Internalf("resolving triage store dir %q: %v", storeDir, err)
		}
		storeDir = abs
	}
	if traceDir != "" && !filepath.IsAbs(traceDir) {
		abs, err := filepath.Abs(traceDir)
		if err != nil {
			return false, Internalf("resolving triage trace dir %q: %v", traceDir, err)
		}
		traceDir = abs
	}
	if traceDir != "" {
		if err := os.MkdirAll(traceDir, 0o755); err != nil {
			return false, Internalf("creating triage trace dir %q: %v", traceDir, err)
		}
	}
	activeLaneRoot := laneRoot
	if activeLaneRoot == "" && laneDir != "" {
		activeLaneRoot = filepath.Dir(laneDir)
	}
	writableDirs := sharedCacheDirs(activeLaneRoot, cmd.Env)
	piSessionDirs, err := triagePiSessionDirs(cmd.Env)
	if err != nil {
		return false, err
	}
	writableDirs = append(writableDirs, piSessionDirs...)
	writableDirs = append(writableDirs, triageWritableTempDirs(cmd.Env, allocatedTmp, root, storeDir, activeLaneRoot, laneDir, workDir)...)
	mounts := triageMountOps(root, laneRoot, laneDir, workDir, durableDir, traceDir, storeDir, writableDirs...)
	return PrepareReadOnlyMountCmd(cmd, ReadOnlyMountConfig{
		TargetPath: adapterPath,
		TargetArgs: reqArgs,
		WorkDir:    workDir,
		Mounts:     mounts,
	})
}

// keptMountFlags are the statvfs flags a bind remount must repeat: a remount that omits
// one of them is refused, or silently drops it, depending on the kernel.
const keptMountFlags = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC | syscall.MS_NOATIME | syscall.MS_NODIRATIME | syscall.MS_RELATIME

func mountFlagsOf(path string) uintptr {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return uintptr(st.Flags) & keptMountFlags
}

func bindReadOnly(src, dst string) error {
	if err := syscall.Mount(src, dst, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
		return err
	}
	return syscall.Mount("", dst, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY|syscall.MS_REC|mountFlagsOf(dst), "")
}

func bindWritable(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil
	}
	if err := syscall.Mount(dir, dir, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	return syscall.Mount("", dir, "", syscall.MS_BIND|syscall.MS_REMOUNT|mountFlagsOf(dir), "")
}

func runInReadOnlyMountNamespace() error {
	rawCfg := os.Getenv(roMountNSConfigEnv)
	var cfg ReadOnlyMountConfig
	if err := json.Unmarshal([]byte(rawCfg), &cfg); err != nil {
		return fmt.Errorf("decoding mount config: %w", err)
	}
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return err
	}
	if cfg.NewPID {
		if err := syscall.Mount("proc", "/proc", "proc", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, ""); err != nil {
			return fmt.Errorf("mounting a private /proc: %w", err)
		}
	}
	for _, m := range cfg.Mounts {
		if m.ReadOnly {
			if m.Src == "" || m.Dst == "" {
				continue
			}
			if m.Src == m.Dst {
				if _, err := os.Stat(m.Src); err != nil {
					continue
				}
			}
			if err := bindReadOnly(m.Src, m.Dst); err != nil {
				return fmt.Errorf("bind-mount read-only %q -> %q: %w", m.Src, m.Dst, err)
			}
		} else {
			if err := bindWritable(m.Dst); err != nil {
				return fmt.Errorf("bind-mount writable %q: %w", m.Dst, err)
			}
		}
	}

	var cleanEnv []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "TILLR_RO_NS_") || strings.HasPrefix(entry, "TILLR_TRIAGE_NS_") || strings.HasPrefix(entry, "TILLR_NS_") {
			continue
		}
		cleanEnv = append(cleanEnv, entry)
	}
	if cfg.WorkDir != "" {
		if err := os.Chdir(cfg.WorkDir); err != nil {
			return err
		}
	}
	argv := append([]string{cfg.TargetPath}, os.Args[1:]...)
	if cfg.NewPID {
		sf := openNSStatusFile()
		code, err := superviseNSTarget(cfg.TargetPath, argv, cleanEnv, cfg.WorkDir, sf)
		if sf != nil {
			_ = sf.Close()
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "lane namespace supervisor: %v\n", err)
		}
		store.FlushSQLiteTraceAtExit()
		os.Exit(code)
	}
	return syscall.Exec(cfg.TargetPath, argv, cleanEnv)
}

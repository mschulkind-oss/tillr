//go:build linux

package landlock

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446

	landlockCreateRulesetVersion = 1 << 0

	landlockRulePathBeneath = 1
	landlockRuleNetPort     = 2

	fsAccessExecute    uint64 = 1 << 0
	fsAccessWriteFile  uint64 = 1 << 1
	fsAccessReadFile   uint64 = 1 << 2
	fsAccessReadDir    uint64 = 1 << 3
	fsAccessRemoveDir  uint64 = 1 << 4
	fsAccessRemoveFile uint64 = 1 << 5
	fsAccessMakeChar   uint64 = 1 << 6
	fsAccessMakeDir    uint64 = 1 << 7
	fsAccessMakeReg    uint64 = 1 << 8
	fsAccessMakeSock   uint64 = 1 << 9
	fsAccessMakeFIFO   uint64 = 1 << 10
	fsAccessMakeBlock  uint64 = 1 << 11
	fsAccessMakeSym    uint64 = 1 << 12
	fsAccessRefer      uint64 = 1 << 13
	fsAccessTruncate   uint64 = 1 << 14

	fsABI1Mask  uint64 = (1 << 13) - 1
	fsFileMask  uint64 = fsAccessExecute | fsAccessWriteFile | fsAccessReadFile | fsAccessTruncate
	fsReadOnly  uint64 = fsAccessExecute | fsAccessReadFile | fsAccessReadDir
	fsWriteOnly uint64 = fsAccessWriteFile | fsAccessRemoveDir | fsAccessRemoveFile |
		fsAccessMakeChar | fsAccessMakeDir | fsAccessMakeReg | fsAccessMakeSock |
		fsAccessMakeFIFO | fsAccessMakeBlock | fsAccessMakeSym | fsAccessRefer | fsAccessTruncate

	netAccessBindTCP    uint64 = 1 << 0
	netAccessConnectTCP uint64 = 1 << 1

	landlockRestrictSelfTsync uintptr = 1 << 3

	prSetNoNewPrivs = 38
	oPath           = 0x200000
)

// ErrUnsupported is returned when the host kernel does not support Landlock.
var ErrUnsupported = errors.New("landlock is not supported by this kernel")

type rulesetAttr struct {
	HandledAccessFS  uint64
	HandledAccessNet uint64
}

type netPortAttr struct {
	AllowedAccess uint64
	Port          uint64
}

// ABIVersion returns the highest Landlock ABI version supported by the running kernel,
// or 0 if Landlock is unavailable.
func ABIVersion() int {
	r1, _, errno := syscall.Syscall(
		sysLandlockCreateRuleset,
		0,
		0,
		landlockCreateRulesetVersion,
	)
	if errno != 0 {
		return 0
	}
	return int(r1)
}

// Available reports whether Linux Landlock ABI v1+ is active on this kernel.
func Available() bool {
	return ABIVersion() >= 1
}

// SupportsNetwork reports whether Landlock ABI v4+ TCP port rules are available.
func SupportsNetwork() bool {
	return ABIVersion() >= 4
}

// Apply restricts the current thread (and its future execve/fork descendants)
// according to p. Callers that will execve should call runtime.LockOSThread first.
func Apply(p Policy) error {
	abi := ABIVersion()
	if abi < 1 {
		return ErrUnsupported
	}

	supportedFS := fsABI1Mask
	if abi >= 2 {
		supportedFS |= fsAccessRefer
	}
	if abi >= 3 {
		supportedFS |= fsAccessTruncate
	}

	handledFS := (fsReadOnly | fsWriteOnly) & supportedFS
	var handledNet uint64
	attrSize := uintptr(8)
	if abi >= 4 {
		handledNet = netAccessBindTCP | netAccessConnectTCP
		attrSize = uintptr(16)
	}

	attr := rulesetAttr{
		HandledAccessFS:  handledFS,
		HandledAccessNet: handledNet,
	}
	fdRaw, _, errno := syscall.Syscall(
		sysLandlockCreateRuleset,
		uintptr(unsafe.Pointer(&attr)),
		attrSize,
		0,
	)
	if errno != 0 {
		return fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	rulesetFD := int(fdRaw)
	defer func() { _ = syscall.Close(rulesetFD) }()

	// Standard device nodes needed by Go binaries and subprocesses.
	for _, dev := range []string{"/dev/null", "/dev/full"} {
		if err := addPathRule(rulesetFD, dev, (fsAccessReadFile|fsAccessWriteFile|fsAccessTruncate)&supportedFS); err != nil {
			return err
		}
	}
	for _, dev := range []string{"/dev/zero", "/dev/urandom", "/dev/random"} {
		if err := addPathRule(rulesetFD, dev, fsAccessReadFile&supportedFS); err != nil {
			return err
		}
	}

	rwAccess := (fsReadOnly | fsWriteOnly) & supportedFS
	for _, path := range p.ReadWrite {
		if err := addPathRule(rulesetFD, path, rwAccess); err != nil {
			return err
		}
	}

	roAccess := fsReadOnly & supportedFS
	for _, path := range p.ReadOnly {
		if err := addPathRule(rulesetFD, path, roAccess); err != nil {
			return err
		}
	}

	rdAccess := fsAccessReadDir & supportedFS
	if rdAccess != 0 {
		for _, path := range p.ReadDirOnly {
			if err := addPathRule(rulesetFD, path, rdAccess); err != nil {
				return err
			}
		}
	}

	if handledNet != 0 && p.AllowLoopbackTCP {
		if err := addNetPortRule(rulesetFD, netAccessBindTCP, 0); err != nil {
			return err
		}
		minPort, maxPort := p.EphemeralPortMin, p.EphemeralPortMax
		if minPort == 0 || maxPort == 0 || minPort > maxPort {
			minPort, maxPort = readEphemeralPortRange()
		}
		for port := uint32(minPort); port <= uint32(maxPort); port++ {
			if err := addNetPortRule(rulesetFD, netAccessBindTCP|netAccessConnectTCP, uint64(port)); err != nil {
				return err
			}
		}
	}

	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
	}
	var restrictFlags uintptr
	if abi >= 8 {
		restrictFlags = landlockRestrictSelfTsync
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, uintptr(rulesetFD), restrictFlags, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	return nil
}

// Exec loads the Landlock policy from policyPath (or PolicyEnv), applies it to the
// current thread, and replaces the process with argv[0] via execve.
func Exec(policyPath string, argv []string) int {
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "tillr-gate landlock-exec: missing command to execute")
		return 2
	}
	if policyPath == "" {
		policyPath = os.Getenv(PolicyEnv)
	}
	if policyPath == "" {
		fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: missing --policy or %s\n", PolicyEnv)
		return 2
	}
	p, err := ReadPolicy(policyPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: reading policy %s: %v\n", policyPath, err)
		return 2
	}

	runtime.LockOSThread()
	if err := Apply(p); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: apply policy: %v\n", err)
		return 2
	}

	if gc := p.ChildEnv["GOCACHE"]; gc != "" && gc != "off" {
		if err := os.MkdirAll(gc, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: create private GOCACHE %s: %v\n", gc, err)
			return 2
		}
	}

	bin := argv[0]
	if !strings.ContainsRune(bin, os.PathSeparator) {
		resolved, lookErr := exec.LookPath(bin)
		if lookErr != nil {
			fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: resolve %s: %v\n", bin, lookErr)
			return 127
		}
		bin = resolved
	}
	env := mergeChildEnv(os.Environ(), p.ChildEnv)
	if err := syscall.Exec(bin, argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate landlock-exec: exec %s: %v\n", bin, err)
		return 127
	}
	return 0
}

// mergeChildEnv applies overrides onto base without emitting duplicate keys.
func mergeChildEnv(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]bool, len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if val, overridden := overrides[key]; overridden {
				if !seen[key] {
					seen[key] = true
					out = append(out, key+"="+val)
				}
				continue
			}
		}
		out = append(out, entry)
	}
	var missing []string
	for k := range overrides {
		if !seen[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	for _, k := range missing {
		out = append(out, k+"="+overrides[k])
	}
	return out
}

func addPathRule(rulesetFD int, path string, access uint64) error {
	if path == "" || access == 0 {
		return nil
	}
	fd, err := syscall.Open(path, oPath|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) {
			return nil
		}
		return fmt.Errorf("open %s for landlock: %w", path, err)
	}
	defer func() { _ = syscall.Close(fd) }()

	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return fmt.Errorf("fstat %s for landlock: %w", path, err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		access &= fsFileMask
		if access == 0 {
			return nil
		}
	}

	// struct landlock_path_beneath_attr is packed: u64 allowed_access + s32 parent_fd (12 bytes).
	var buf [12]byte
	binary.LittleEndian.PutUint64(buf[0:8], access)
	binary.LittleEndian.PutUint32(buf[8:12], uint32(int32(fd)))

	_, _, errno := syscall.Syscall6(
		sysLandlockAddRule,
		uintptr(rulesetFD),
		landlockRulePathBeneath,
		uintptr(unsafe.Pointer(&buf[0])),
		0,
		0,
		0,
	)
	if errno != 0 {
		return fmt.Errorf("landlock_add_rule(%s): %w", path, errno)
	}
	return nil
}

func addNetPortRule(rulesetFD int, access, port uint64) error {
	attr := netPortAttr{
		AllowedAccess: access,
		Port:          port,
	}
	_, _, errno := syscall.Syscall6(
		sysLandlockAddRule,
		uintptr(rulesetFD),
		landlockRuleNetPort,
		uintptr(unsafe.Pointer(&attr)),
		0,
		0,
		0,
	)
	if errno != 0 {
		return fmt.Errorf("landlock_add_rule(port %d): %w", port, errno)
	}
	return nil
}

func readEphemeralPortRange() (uint16, uint16) {
	raw, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		return 32768, 60999
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 {
		return 32768, 60999
	}
	lo, err1 := strconv.Atoi(fields[0])
	hi, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil || lo <= 0 || hi > 65535 || lo > hi {
		return 32768, 60999
	}
	return uint16(lo), uint16(hi)
}

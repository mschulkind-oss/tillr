//go:build linux

package scenario

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

const (
	netNSProbeEnv = "TILLR_SCENARIO_NETNS_PROBE"
	netNSExecEnv  = "TILLR_SCENARIO_NETNS_EXEC"
)

func init() {
	if os.Getenv(netNSProbeEnv) == "1" {
		if err := bringUpLoopback(); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv(netNSExecEnv) == "1" {
		if err := bringUpLoopback(); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-scenario: lo up in netns: %v\n", err)
			os.Exit(2)
		}
		if len(os.Args) < 2 {
			fmt.Fprintln(os.Stderr, "tillr-scenario: netns wrapper missing target command")
			os.Exit(2)
		}
		env := filterEnvPrefix(os.Environ(), netNSExecEnv+"=")
		if err := syscall.Exec(os.Args[1], os.Args[1:], env); err != nil {
			fmt.Fprintf(os.Stderr, "tillr-scenario: exec %s: %v\n", os.Args[1], err)
			os.Exit(2)
		}
	}
}

var (
	netNSOnce sync.Once
	netNSOK   bool
)

// CanUseLoopbackNetNS reports whether unprivileged CLONE_NEWUSER|CLONE_NEWNET
// with a working loopback interface is permitted on this host.
func CanUseLoopbackNetNS() bool {
	netNSOnce.Do(func() {
		self, err := os.Executable()
		if err != nil {
			return
		}
		cmd := exec.Command(self)
		cmd.Env = []string{netNSProbeEnv + "=1"}
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Unshareflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings:  []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
			GidMappings:  []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		}
		netNSOK = cmd.Run() == nil
	})
	return netNSOK
}

// WrapLoopbackNetNS rewrites cmd to run inside an isolated Linux network
// namespace with only lo brought up, when permitted by the kernel.
func WrapLoopbackNetNS(cmd *exec.Cmd) bool {
	if !CanUseLoopbackNetNS() || cmd.Path == "" {
		return false
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	origPath := cmd.Path
	origArgs := cmd.Args
	if len(origArgs) == 0 {
		origArgs = []string{origPath}
	}
	cmd.Path = self
	cmd.Args = append([]string{self, origPath}, origArgs[1:]...)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Unshareflags |= syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET
	cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
	cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	cmd.Env = append(cmd.Env, netNSExecEnv+"=1")
	return true
}

func bringUpLoopback() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)

	// struct ifreq { char ifr_name[16]; short ifr_flags; char pad[22]; }
	var req [40]byte
	copy(req[:16], "lo")
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&req[0]))); errno != 0 {
		return errno
	}
	flags := *(*uint16)(unsafe.Pointer(&req[16]))
	flags |= syscall.IFF_UP | syscall.IFF_RUNNING
	*(*uint16)(unsafe.Pointer(&req[16])) = flags
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&req[0]))); errno != 0 {
		return errno
	}
	return nil
}

func filterEnvPrefix(env []string, prefix string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if len(e) >= len(prefix) && e[:len(prefix)] == prefix {
			continue
		}
		out = append(out, e)
	}
	return out
}

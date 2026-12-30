package procgroup

import (
	"errors"
	"os/exec"
	"reflect"
	"runtime"
	"syscall"
	"testing"
)

func TestParseNiceSetting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw          string
		defaultNice  int
		wantLevel    int
		wantDisabled bool
	}{
		{"", 10, 10, false},
		{"", 0, 0, true},
		{"12", 10, 12, false},
		{"25", 10, 19, false},
		{"0", 10, 0, true},
		{"-5", 10, 0, true},
		{"off", 10, 0, true},
		{"NONE", 10, 0, true},
		{"disabled", 10, 0, true},
		{"false", 10, 0, true},
		{"not-a-number", 10, 10, false},
	}
	for _, tc := range cases {
		lvl, disabled := ParseNiceSetting(tc.raw, tc.defaultNice)
		if lvl != tc.wantLevel || disabled != tc.wantDisabled {
			t.Errorf("ParseNiceSetting(%q, %d) = (%d, %v), want (%d, %v)",
				tc.raw, tc.defaultNice, lvl, disabled, tc.wantLevel, tc.wantDisabled)
		}
	}
}

func TestParseIONiceSetting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw       string
		wantClass int
		wantLevel int
	}{
		{"", IONiceClassBestEffort, 7},
		{"off", IONiceClassOff, 0},
		{"none", IONiceClassOff, 0},
		{"0", IONiceClassOff, 0},
		{"idle", IONiceClassIdle, 0},
		{"3", IONiceClassIdle, 0},
		{"best-effort", IONiceClassBestEffort, 7},
		{"be:4", IONiceClassBestEffort, 4},
		{"best-effort:9", IONiceClassBestEffort, 7},
		{"2:-1", IONiceClassBestEffort, 0},
		{"bogus", IONiceClassBestEffort, 7},
	}
	for _, tc := range cases {
		class, lvl := ParseIONiceSetting(tc.raw)
		if class != tc.wantClass || lvl != tc.wantLevel {
			t.Errorf("ParseIONiceSetting(%q) = (%d, %d), want (%d, %d)",
				tc.raw, class, lvl, tc.wantClass, tc.wantLevel)
		}
	}
}

func TestResolvePriorityPolicyEnvPrecedence(t *testing.T) {
	t.Setenv("TILLR_TEST_NICE", "14")
	t.Setenv(SubprocessNiceEnv, "8")
	t.Setenv("TILLR_TEST_IONICE", "")
	t.Setenv(SubprocessIONiceEnv, "idle")

	pol := ResolvePriorityPolicy(DefaultSubprocessNice, []string{"TILLR_TEST_NICE"}, []string{"TILLR_TEST_IONICE"})
	if pol.NiceDisabled || pol.NiceLevel != 14 {
		t.Fatalf("Nice = (%d, disabled=%v), want (14, false)", pol.NiceLevel, pol.NiceDisabled)
	}
	if pol.IONiceClass != IONiceClassIdle || pol.IONiceLevel != 0 {
		t.Fatalf("IONice = (%d, %d), want (%d, 0)", pol.IONiceClass, pol.IONiceLevel, IONiceClassIdle)
	}
}

func TestWrapCmdPriorityWithDeps(t *testing.T) {
	t.Parallel()

	bothPresent := func(name string) (string, error) {
		switch name {
		case "ionice":
			return "/usr/bin/ionice", nil
		case "nice":
			return "/usr/bin/nice", nil
		default:
			return "", exec.ErrNotFound
		}
	}

	t.Run("wraps ionice and nice when both available and permitted", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("/bin/echo", "hello", "world")
		cmd.Dir = "/tmp"
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		pol := PriorityPolicy{
			NiceLevel:   10,
			IONiceClass: IONiceClassBestEffort,
			IONiceLevel: 7,
		}
		res := WrapCmdPriorityWithDeps(cmd, pol, bothPresent, func(string, int, int) bool { return true })
		if !res.IONiceApplied || !res.NiceApplied {
			t.Fatalf("WrapResult = %+v, want both true", res)
		}
		wantArgs := []string{"/usr/bin/ionice", "-c", "2", "-n", "7", "/usr/bin/nice", "-n", "10", "/bin/echo", "hello", "world"}
		if cmd.Path != "/usr/bin/ionice" || !reflect.DeepEqual(cmd.Args, wantArgs) {
			t.Fatalf("cmd = (%q, %v), want (%q, %v)", cmd.Path, cmd.Args, "/usr/bin/ionice", wantArgs)
		}
		if cmd.Dir != "/tmp" || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
			t.Fatalf("cmd attributes not preserved: dir=%q sys=%+v", cmd.Dir, cmd.SysProcAttr)
		}
	})

	t.Run("graceful fallback when ionice is absent from PATH", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("/bin/echo", "hi")
		pol := PriorityPolicy{
			NiceLevel:   10,
			IONiceClass: IONiceClassBestEffort,
			IONiceLevel: 7,
		}
		onlyNice := func(name string) (string, error) {
			if name == "nice" {
				return "/usr/bin/nice", nil
			}
			return "", exec.ErrNotFound
		}
		res := WrapCmdPriorityWithDeps(cmd, pol, onlyNice, func(string, int, int) bool { return true })
		if res.IONiceApplied || !res.NiceApplied {
			t.Fatalf("WrapResult = %+v, want IONice=false Nice=true", res)
		}
		wantArgs := []string{"/usr/bin/nice", "-n", "10", "/bin/echo", "hi"}
		if cmd.Path != "/usr/bin/nice" || !reflect.DeepEqual(cmd.Args, wantArgs) {
			t.Fatalf("cmd = (%q, %v), want (%q, %v)", cmd.Path, cmd.Args, "/usr/bin/nice", wantArgs)
		}
	})

	t.Run("graceful fallback when ionice is refused inside container or jail", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("/bin/echo", "hi")
		pol := PriorityPolicy{
			NiceLevel:   15,
			IONiceClass: IONiceClassBestEffort,
			IONiceLevel: 7,
		}
		res := WrapCmdPriorityWithDeps(cmd, pol, bothPresent, func(string, int, int) bool { return false })
		if res.IONiceApplied || !res.NiceApplied {
			t.Fatalf("WrapResult = %+v, want IONice=false Nice=true", res)
		}
		wantArgs := []string{"/usr/bin/nice", "-n", "15", "/bin/echo", "hi"}
		if cmd.Path != "/usr/bin/nice" || !reflect.DeepEqual(cmd.Args, wantArgs) {
			t.Fatalf("cmd = (%q, %v), want (%q, %v)", cmd.Path, cmd.Args, "/usr/bin/nice", wantArgs)
		}
	})

	t.Run("idle class omits -n flag", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("/bin/echo", "idle")
		pol := PriorityPolicy{
			NiceDisabled: true,
			IONiceClass:  IONiceClassIdle,
		}
		res := WrapCmdPriorityWithDeps(cmd, pol, bothPresent, func(string, int, int) bool { return true })
		if !res.IONiceApplied || res.NiceApplied {
			t.Fatalf("WrapResult = %+v, want IONice=true Nice=false", res)
		}
		wantArgs := []string{"/usr/bin/ionice", "-c", "3", "/bin/echo", "idle"}
		if !reflect.DeepEqual(cmd.Args, wantArgs) {
			t.Fatalf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
		}
	})

	t.Run("leaves cmd untouched when both tools missing or cmd.Err set", func(t *testing.T) {
		t.Parallel()
		cmd := exec.Command("/bin/echo", "plain")
		pol := PriorityPolicy{NiceLevel: 10, IONiceClass: IONiceClassBestEffort, IONiceLevel: 7}
		noTools := func(string) (string, error) { return "", exec.ErrNotFound }
		res := WrapCmdPriorityWithDeps(cmd, pol, noTools, nil)
		if res.IONiceApplied || res.NiceApplied {
			t.Fatalf("WrapResult = %+v, want both false", res)
		}
		if !reflect.DeepEqual(cmd.Args, []string{"/bin/echo", "plain"}) {
			t.Fatalf("cmd.Args modified: %v", cmd.Args)
		}

		errCmd := exec.Command("nonexistent-binary-xyz")
		errCmd.Err = errors.New("not found")
		res2 := WrapCmdPriorityWithDeps(errCmd, pol, bothPresent, func(string, int, int) bool { return true })
		if res2.IONiceApplied || res2.NiceApplied {
			t.Fatalf("errCmd WrapResult = %+v, want both false", res2)
		}
	})
}

func TestApplyPriorityGracefulFallbackOnPermissionDenied(t *testing.T) {
	origGet, origSet, origBatch, origIO := getProcessNiceFn, setProcessNiceFn, setBatchScheduleFn, setIOPriorityFn
	t.Cleanup(func() {
		getProcessNiceFn, setProcessNiceFn, setBatchScheduleFn, setIOPriorityFn = origGet, origSet, origBatch, origIO
	})

	getProcessNiceFn = func(int) (int, error) { return 0, nil }
	setCalled := false
	setProcessNiceFn = func(int, int) error {
		setCalled = true
		return syscall.EPERM
	}
	batchCalled := false
	setBatchScheduleFn = func(int) error {
		batchCalled = true
		return syscall.EPERM
	}
	ioCalled := false
	setIOPriorityFn = func(int, int, int) error {
		ioCalled = true
		return syscall.ENOSYS
	}

	if err := ApplyNiceBestEffort(0, 10); err != nil {
		t.Fatalf("ApplyNiceBestEffort EPERM = %v, want nil", err)
	}
	if !setCalled {
		t.Fatal("expected setProcessNiceFn to be called")
	}
	if err := ApplyBatchScheduleBestEffort(0); err != nil {
		t.Fatalf("ApplyBatchScheduleBestEffort EPERM = %v, want nil", err)
	}
	if !batchCalled {
		t.Fatal("expected setBatchScheduleFn to be called")
	}
	if err := ApplyIONiceBestEffort(0, IONiceClassBestEffort, 7); err != nil {
		t.Fatalf("ApplyIONiceBestEffort ENOSYS = %v, want nil", err)
	}
	if !ioCalled {
		t.Fatal("expected setIOPriorityFn to be called")
	}

	batchCalled = false
	ApplyPriorityToPID(0, PriorityPolicy{NiceLevel: 15, IONiceClass: IONiceClassBestEffort, IONiceLevel: 7})
	if !batchCalled {
		t.Fatal("expected ApplyPriorityToPID to invoke setBatchScheduleFn")
	}

	// Never attempts to lower nice (raise priority) when already at a higher nice.
	setCalled = false
	getProcessNiceFn = func(int) (int, error) { return 15, nil }
	if err := ApplyNiceBestEffort(0, 10); err != nil {
		t.Fatalf("ApplyNiceBestEffort already-higher = %v, want nil", err)
	}
	if setCalled {
		t.Fatal("setProcessNiceFn should not be called when current nice >= target")
	}
}

func TestApplyPriorityToChildPID(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live child ioprio/nice check is Linux-specific")
	}
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	baseNice := CurrentProcessNice()
	wantNice := ClampNice(max(baseNice, 10))
	pol := PriorityPolicy{
		NiceLevel:   wantNice,
		IONiceClass: IONiceClassBestEffort,
		IONiceLevel: 7,
	}
	ApplyPriorityToPID(cmd.Process.Pid, pol)

	gotNice, err := processNice(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("processNice(child): %v", err)
	}
	if gotNice != wantNice {
		t.Fatalf("child nice = %d, want %d", gotNice, wantNice)
	}
	if class, lvl, ok := ProcessIOPriority(cmd.Process.Pid); ok {
		if class != IONiceClassBestEffort || lvl != 7 {
			t.Fatalf("child ioprio = (class=%d, level=%d), want (2, 7)", class, lvl)
		}
	}
}

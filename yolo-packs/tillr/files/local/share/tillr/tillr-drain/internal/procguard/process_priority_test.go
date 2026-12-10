package procguard

import (
	"os/exec"
	"testing"

	"github.com/mschulkind-oss/tillr/procgroup"
)

func TestNewNicePriorityEnvOverrideAndOptOut(t *testing.T) {
	t.Run("default uses current process nice as base", func(t *testing.T) {
		t.Setenv(DrainNiceEnv, "")
		t.Setenv(procgroup.SubprocessNiceEnv, "")
		base := currentProcessNice()
		prio := NewNicePriority("test")
		defer prio.Close()

		for class, offset := range ProcessClassNiceOffsets {
			got, ok := prio.NiceTarget(class)
			want := min(19, base+offset)
			if !ok || got != want {
				t.Fatalf("NiceTarget(%s) = (%d, %v), want (%d, true)", class, got, ok, want)
			}
		}
	})

	t.Run("TILLR_DRAIN_NICE sets base nice floor", func(t *testing.T) {
		t.Setenv(DrainNiceEnv, "10")
		prio := NewNicePriority("test")
		defer prio.Close()

		base := max(currentProcessNice(), 10)
		for class, offset := range ProcessClassNiceOffsets {
			got, ok := prio.NiceTarget(class)
			want := min(19, base+offset)
			if !ok || got != want {
				t.Fatalf("NiceTarget(%s) = (%d, %v), want (%d, true)", class, got, ok, want)
			}
		}
	})

	t.Run("TILLR_DRAIN_NICE=off disables nice wrapping and degrades ionice gracefully", func(t *testing.T) {
		t.Setenv(DrainNiceEnv, "off")
		t.Setenv(DrainIONiceEnv, "off")
		prio := NewNicePriority("test")
		defer prio.Close()

		if _, ok := prio.NiceTarget(ProcessClassWorker); ok {
			t.Fatal("expected NiceTarget to be disabled when TILLR_DRAIN_NICE=off")
		}
		cmd := exec.Command("/bin/echo", "hello")
		if err := prio.ApplyToCmd(cmd, ProcessClassWorker, "/fake/self"); err != nil {
			t.Fatalf("ApplyToCmd with nice disabled: %v", err)
		}
		if cmd.Path != "/bin/echo" {
			t.Fatalf("cmd.Path = %q, want /bin/echo (unwrapped)", cmd.Path)
		}
	})
}

func TestApplyDrainIONiceToPIDGracefulFallback(t *testing.T) {
	t.Setenv(DrainIONiceEnv, "off")
	ApplyDrainIONiceToPID(0)

	// Invalid/nonexistent PID should never panic or error.
	t.Setenv(DrainIONiceEnv, "best-effort:7")
	ApplyDrainIONiceToPID(1 << 22)
}

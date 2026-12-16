package keep

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWaitForExitBacksOffPollInterval(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	var sleeps []time.Duration
	calls := 0
	var out bytes.Buffer
	ok := waitForExit(4242, "loop", WaitOpts{
		DisableReport: true,
		PollInterval:  20 * time.Millisecond,
		Clock:         func() time.Time { return now },
		Sleep: func(d time.Duration) {
			sleeps = append(sleeps, d)
			now = now.Add(d)
		},
		ProcessFn: func(pid int) (ProcInfo, bool) {
			calls++
			if calls <= 7 {
				return ProcInfo{State: "S", Comm: "tillr-drain", Start: "100"}, true
			}
			return ProcInfo{}, false
		},
	}, &out)
	if !ok {
		t.Fatal("waitForExit = false, want true")
	}
	want := []time.Duration{
		20 * time.Millisecond,
		40 * time.Millisecond,
		80 * time.Millisecond,
		160 * time.Millisecond,
		320 * time.Millisecond,
		500 * time.Millisecond,
	}
	if len(sleeps) != len(want) {
		t.Fatalf("sleeps = %v, want %v", sleeps, want)
	}
	for i := range want {
		if sleeps[i] != want[i] {
			t.Fatalf("sleeps[%d] = %v, want %v (all=%v)", i, sleeps[i], want[i], sleeps)
		}
	}
}

func TestWaitForKeeperExitBacksOffAndObeysRelease(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "keeper.lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		t.Fatal(err)
	}

	if err := WaitForKeeperExit(lockPath, 60*time.Millisecond); err == nil {
		f.Close()
		t.Fatal("WaitForKeeperExit = nil while lock held, want error")
	}

	go func() {
		timer := time.NewTimer(30 * time.Millisecond)
		defer timer.Stop()
		<-timer.C
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
	}()

	if err := WaitForKeeperExit(lockPath, time.Second); err != nil {
		t.Fatalf("WaitForKeeperExit after release = %v, want nil", err)
	}
}

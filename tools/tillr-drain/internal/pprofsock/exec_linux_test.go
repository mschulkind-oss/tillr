package pprofsock

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestExecStopsCPUProfileBeforeReplacingProcess(t *testing.T) {
	root := shortTempRoot(t)
	s, err := Start(root)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	client := Client(s.Path())
	missing := filepath.Join(root, "missing-executable")

	// A refused exec leaves the profile endpoint usable. Exercise it twice using
	// real requests, waiting for the timer rather than guessing when profiling starts.
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/debug/pprof/profile?seconds=30", nil)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if resp, err := client.Do(req); err == nil {
				resp.Body.Close()
			}
		}()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for cpuProfileTimer(t).Interval == (unix.Timeval{}) {
			select {
			case <-tick.C:
			case <-done:
				t.Fatal("profile request ended before arming ITIMER_PROF")
			case <-ctx.Done():
				t.Fatal("profile request did not arm ITIMER_PROF")
			}
		}
		if err := s.Exec(missing, []string{missing}, nil); !errors.Is(err, unix.ENOENT) {
			t.Fatalf("exec error = %v, want ENOENT", err)
		}
		if ctx.Err() != nil {
			t.Fatalf("exec did not cancel the profile before its request deadline: %v", ctx.Err())
		}
		if timer := cpuProfileTimer(t); timer != (unix.Itimerval{}) {
			t.Fatalf("ITIMER_PROF still armed after exec attempt: %+v", timer)
		}
		<-done
		tick.Stop()
		cancel()
	}
}

func cpuProfileTimer(t *testing.T) unix.Itimerval {
	t.Helper()
	timer, err := unix.Getitimer(unix.ItimerProf)
	if err != nil {
		t.Fatal(err)
	}
	return timer
}

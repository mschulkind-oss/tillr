package goaffected

import (
	"runtime"
	"testing"
	"testing/synctest"
)

func TestAffectedJobsLimit(t *testing.T) {
	prev := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(prev)
	synctest.Test(t, func(t *testing.T) {
		started := make(chan int, 7)
		release := make(chan struct{})
		done := make(chan struct{})
		go func() {
			runAffectedJobs(7, func(i int) {
				started <- i
				<-release
			})
			close(done)
		}()
		synctest.Wait()
		if n := len(started); n != 2 {
			t.Errorf("admitted %d jobs, want 2", n)
		}
		close(release)
		<-done
		close(started)
		seen := make([]int, 7)
		for i := range started {
			seen[i]++
		}
		for i, count := range seen {
			if count != 1 {
				t.Errorf("job %d ran %d times", i, count)
			}
		}
	})
	runAffectedJobs(0, func(int) { t.Fatal("ran empty plan") })
}

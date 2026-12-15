package goaffected

import (
	"runtime"
	"sync"
)

// runAffectedJobs bounds each phase that starts Go subprocesses. The phases
// run in sequence, so discovery, compilation and tests reuse the same budget.
func runAffectedJobs(count int, job func(int)) {
	workers := min(count, runtime.GOMAXPROCS(0), 16)
	var wg sync.WaitGroup
	jobs := make(chan int)
	for range workers {
		wg.Go(func() {
			for i := range jobs {
				job(i)
			}
		})
	}
	for i := range count {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

package goaffected

import (
	"runtime"
	"sync"
	"sync/atomic"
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

// runAffectedJobsFailFast is runAffectedJobs for TILLR_GATE_FAIL_FAST=1. Once job reports a
// failure, jobs that have not started are skipped. started[i] is false for each skipped job.
func runAffectedJobsFailFast(count int, job func(int) bool) []bool {
	started := make([]bool, count)
	workers := min(count, runtime.GOMAXPROCS(0), 16)
	var stop atomic.Bool
	var wg sync.WaitGroup
	jobs := make(chan int)
	for range workers {
		wg.Go(func() {
			for i := range jobs {
				if stop.Load() {
					continue
				}
				started[i] = true
				if job(i) {
					stop.Store(true)
				}
			}
		})
	}
	for i := range count {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return started
}

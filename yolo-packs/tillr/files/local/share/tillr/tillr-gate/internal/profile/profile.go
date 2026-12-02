package profile

// CheckProfile holds per-check test, parallelism, and build counts emitted by
// shards and go-affected for gate.slowness-profile.json.
type CheckProfile struct {
	TopTests    []TestProfileEntry `json:"top_tests"`
	Parallelism ParallelismProfile `json:"parallelism"`
	Builds      BuildsProfile      `json:"builds"`
}

// TestProfileEntry records one completed test or subtest duration and parallelism state.
type TestProfileEntry struct {
	Package   string `json:"package"`
	Test      string `json:"test"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Parallel  bool   `json:"parallel"`
	Cached    bool   `json:"cached"`
	Shard     *int   `json:"shard,omitempty"`
}

// ParallelismProfile summarizes test-level parallelism observed in `go test -json`.
type ParallelismProfile struct {
	TotalTests          int `json:"total_tests"`
	ParallelTests       int `json:"parallel_tests"`
	SerialTests         int `json:"serial_tests"`
	PauseEventsSeen     int `json:"pause_events_seen"`
	RunnerParallelLimit int `json:"runner_parallel_limit"`
}

// BuildsProfile summarizes package build and cache counts.
type BuildsProfile struct {
	GoBuildInvocations   int                   `json:"go_build_invocations"`
	CachedPackages       int                   `json:"cached_packages"`
	UncachedPackages     int                   `json:"uncached_packages"`
	TestSubprocessBuilds []TestSubprocessBuild `json:"test_subprocess_builds"`
}

// TestSubprocessBuild records repeated `go build` subprocess invocations inside a test.
type TestSubprocessBuild struct {
	File  string `json:"file"`
	Test  string `json:"test"`
	Count int    `json:"count"`
}

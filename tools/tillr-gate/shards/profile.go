package shards

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"

	"github.com/mschulkind-oss/tillr-gate/internal/profile"
)

const (
	// ProfileOutEnv names the sidecar file shards writes its CheckProfile JSON to.
	ProfileOutEnv = "TILLR_GATE_CHECK_PROFILE_OUT"

	goTestActionPause = "pause"
	goTestActionCont  = "cont"
)

type CheckProfile = profile.CheckProfile
type TestProfileEntry = profile.TestProfileEntry
type ParallelismProfile = profile.ParallelismProfile
type BuildsProfile = profile.BuildsProfile
type TestSubprocessBuild = profile.TestSubprocessBuild

// ShardEventBatch pairs a shard's event stream with its shard index and cache state.
type ShardEventBatch struct {
	ShardIndex int
	Cached     bool
	Events     []TestEvent
}

// BuildCheckProfile aggregates `go test -json` events (including subtests and pause/cont
// actions) into a CheckProfile.
func BuildCheckProfile(batches []ShardEventBatch, builds BuildsProfile, runnerParallelLimit int) CheckProfile {
	if builds.TestSubprocessBuilds == nil {
		builds.TestSubprocessBuilds = []TestSubprocessBuild{}
	}
	type testKey struct {
		pkg  string
		test string
	}
	sawParallel := make(map[testKey]bool)
	completed := make(map[testKey]TestProfileEntry)
	pauseEventsSeen := 0

	for _, batch := range batches {
		for _, ev := range batch.Events {
			if ev.Test == "" {
				continue
			}
			key := testKey{pkg: ev.Package, test: ev.Test}
			switch ev.Action {
			case goTestActionPause:
				pauseEventsSeen++
				sawParallel[key] = true
			case goTestActionCont:
				sawParallel[key] = true
			case goTestActionPass, goTestActionFail, goTestActionSkip:
				var elapsedMS int64
				if ev.Elapsed != nil {
					elapsedMS = int64(math.Round(*ev.Elapsed * 1000.0))
				}
				shardIdx := batch.ShardIndex
				completed[key] = TestProfileEntry{
					Package:   ev.Package,
					Test:      ev.Test,
					ElapsedMS: elapsedMS,
					Parallel:  sawParallel[key],
					Cached:    batch.Cached,
					Shard:     &shardIdx,
				}
			}
		}
	}

	topTests := make([]TestProfileEntry, 0, len(completed))
	parallelTests := 0
	for key, entry := range completed {
		if sawParallel[key] {
			entry.Parallel = true
		}
		if entry.Parallel {
			parallelTests++
		}
		topTests = append(topTests, entry)
	}
	sort.Slice(topTests, func(i, j int) bool {
		if topTests[i].ElapsedMS != topTests[j].ElapsedMS {
			return topTests[i].ElapsedMS > topTests[j].ElapsedMS
		}
		if topTests[i].Package != topTests[j].Package {
			return topTests[i].Package < topTests[j].Package
		}
		return topTests[i].Test < topTests[j].Test
	})
	totalTests := len(completed)
	serialTests := totalTests - parallelTests
	if serialTests < 0 {
		serialTests = 0
	}
	return CheckProfile{
		TopTests: topTests,
		Parallelism: ParallelismProfile{
			TotalTests:          totalTests,
			ParallelTests:       parallelTests,
			SerialTests:         serialTests,
			PauseEventsSeen:     pauseEventsSeen,
			RunnerParallelLimit: runnerParallelLimit,
		},
		Builds: builds,
	}
}

func writeProfileSafe(path string, profile CheckProfile) {
	if path == "" {
		return
	}
	data, err := json.Marshal(profile)
	if err != nil {
		return
	}
	payload := append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".go-profile-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(payload)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
	}
}

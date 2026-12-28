package shards

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
	"github.com/mschulkind-oss/tillr-gate/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-gate/internal/testverdicts"
	"github.com/mschulkind-oss/tillr-gate/internal/userenv"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/testbin"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
)

// TargetShardDuration is the target runtime in seconds for duration-balanced shards.
const TargetShardDuration = 25.0

var cacheOutputLineRe = regexp.MustCompile(`(?m)^(?:ok|FAIL|\?)\s`)

// ClassifyGroupCache classifies a cached go test -json event stream as "hit", "miss", or "unknown".
func ClassifyGroupCache(events []TestEvent) string {
	var pkgOutputs []string
	hasTerminal := false
	for _, ev := range events {
		if ev.Test != "" {
			continue
		}
		if ev.Action == "output" && ev.Output != "" {
			pkgOutputs = append(pkgOutputs, ev.Output)
		}
		if ev.Action == goTestActionPass || ev.Action == goTestActionFail || ev.Action == goTestActionSkip {
			hasTerminal = true
		}
	}
	for _, chunk := range pkgOutputs {
		if strings.Contains(chunk, "(cached)") {
			return "hit"
		}
	}
	for _, chunk := range pkgOutputs {
		if cacheOutputLineRe.MatchString(chunk) || strings.Contains(chunk, "[no tests to run]") {
			return "miss"
		}
	}
	if hasTerminal {
		return "miss"
	}
	return "unknown"
}

// RunCachedGroup runs one cached `go test -json` group under an invocation scratch slot.
func RunCachedGroup(
	pkg, cwd string,
	names []string,
	index int,
	scratchKey, durable, timeout string,
	baseEnv map[string]string,
	gitValues [][2]string,
	explicitScratch bool,
	edgeDigest, runPattern string,
	opts RunOptions,
	progress *ProgressTracker,
) ([]TestEvent, string, error) {
	return runCachedGroupWithLandlock(
		pkg, cwd, names, index, scratchKey, durable, timeout,
		baseEnv, gitValues, explicitScratch, edgeDigest, runPattern, opts, progress, nil, "",
	)
}

func compileCachedTestBinary(module, pkg, outPath string, baseEnv map[string]string) (string, error) {
	env := make(map[string]string, len(baseEnv)+2)
	for k, v := range baseEnv {
		env[k] = v
	}
	env["CGO_ENABLED"] = "0"
	goflags.EnsureTrimpathMap(env)
	args := []string{"test", "-c"}
	if goflags.TrimpathEnabled(env) {
		args = append(args, "-trimpath")
	}
	args = append(args, "-buildvcs=false", "-ldflags=-s -w", "-o", outPath, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = module
	cmd.Env = EnvMapToSlice(env)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go test -c %s: %w: %s", pkg, err, strings.TrimSpace(string(out)))
	}
	f, err := os.Open(outPath)
	if err != nil {
		return "", fmt.Errorf("open compiled binary %s: %w", outPath, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash compiled binary %s: %w", outPath, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runCachedGroupWithLandlock(
	pkg, cwd string,
	names []string,
	index int,
	scratchKey, durable, timeout string,
	baseEnv map[string]string,
	gitValues [][2]string,
	explicitScratch bool,
	edgeDigest, runPattern string,
	opts RunOptions,
	progress *ProgressTracker,
	llOpts *landlock.PolicyOptions,
	compiledBinary string,
) ([]TestEvent, string, error) {
	var status string
	events, err := isolateShardTimeout(pkg, index, names, opts, func(pending []string, recovering bool) ([]TestEvent, error) {
		pattern := runPattern
		if recovering {
			pattern = namesPattern(pending)
		}
		evs, cache, err := runCachedGroupAttempt(pkg, cwd, pending, index, scratchKey, durable, timeout,
			baseEnv, gitValues, explicitScratch, edgeDigest, pattern, opts, progress, llOpts, compiledBinary, recovering)
		status = cache
		return evs, err
	})
	if err != nil {
		return events, "", err
	}
	return events, status, nil
}

func runCachedGroupAttempt(
	pkg, cwd string,
	names []string,
	index int,
	scratchKey, durable, timeout string,
	baseEnv map[string]string,
	gitValues [][2]string,
	explicitScratch bool,
	edgeDigest, runPattern string,
	opts RunOptions,
	progress *ProgressTracker,
	llOpts *landlock.PolicyOptions,
	compiledBinary string,
	recovering bool,
) ([]TestEvent, string, error) {
	opts = opts.normalized()
	select {
	case <-opts.cancelCh:
		return nil, "", errShardCancelled
	default:
	}
	label := fmt.Sprintf("%s shard %d", pkg, index)
	var command []string
	if compiledBinary == "" {
		command = []string{"go", "test", "-json", "-ldflags=-s -w", "-timeout", timeout, "-p", "1"}
		if recovering {
			command = append(command, "-count=1")
		}
		if !opts.Parallel {
			command = append(command, "-parallel", "1")
		}
		if runPattern != "" {
			command = append(command, "-run", runPattern)
		}
		if skip := opts.Disabled.SkipFor(pkg); skip != "" {
			command = append(command, "-skip", skip)
		}
	}

	scratchDir, scratchCleanup, err := AcquireInvocationScratch(durable, scratchKey)
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
	}
	defer scratchCleanup()
	if llOpts != nil && opts.ExePath != "" {
		shortDir, cleanup, err := landlock.AcquireShortScratch(scratchDir)
		if err != nil {
			return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
		}
		defer cleanup()
		scratchDir = shortDir
	}

	env := BypassGitShimEnv(baseEnv, scratchDir)
	if !opts.Parallel {
		env["GOMAXPROCS"] = "1"
	}
	userenv.Apply(env, scratchDir)
	if env["HOME"] == "" {
		env["HOME"] = scratchDir
	}
	gitconfig, err := WritePrivateGitConfig(scratchDir, gitValues, env)
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot prepare private git config: %v", label, err)}
	}
	env["GIT_CONFIG_GLOBAL"] = gitconfig
	if edgeDigest != "" {
		env["TILLR_GATE_EDGE_INPUTS"] = edgeDigest
	} else {
		delete(env, "TILLR_GATE_EDGE_INPUTS")
	}
	if compiledBinary == "" && opts.linkCacheDir != "" && opts.ExePath != "" {
		env[LinkCacheDirEnv] = opts.linkCacheDir
		command = append(command, "-toolexec", quotedLinkCacheCommand(opts.ExePath))
	} else {
		delete(env, LinkCacheDirEnv)
	}
	if opts.binCacheDir != "" {
		env[testbin.CacheDirEnv] = opts.binCacheDir
	} else {
		delete(env, testbin.CacheDirEnv)
	}
	if llOpts != nil && opts.ExePath != "" {
		polOpts := *llOpts
		if compiledBinary != "" {
			rp := make([]string, len(polOpts.ReadPaths)+1)
			copy(rp, polOpts.ReadPaths)
			rp[len(polOpts.ReadPaths)] = compiledBinary
			polOpts.ReadPaths = rp
		}
		polOpts.ScratchDir = scratchDir
		if opts.binCacheDir != "" {
			polOpts.BinCacheDir = opts.binCacheDir
		}
		if gc := env["GOCACHE"]; gc != "" {
			polOpts.GoCacheDir = gc
		} else if polOpts.GoCacheDir != "" {
			// Pin GOCACHE before ApplySandboxEnv redirects XDG_CACHE_HOME into
			// the private scratch, otherwise `go test` resolves GOCACHE under
			// the empty scratch XDG_CACHE_HOME and cold-compiles stdlib.
			env["GOCACHE"] = polOpts.GoCacheDir
		}
		if polOpts.UVCacheDir == "" {
			polOpts.UVCacheDir = landlock.ResolveUVCacheDir(env)
		}
		polOpts.PathEnv = env["PATH"]
		polOpts.ExePath = opts.ExePath
		polOpts.NotifyDir = strings.TrimSpace(env["TILLR_NOTIFY_DIR"])
		polOpts.AllowLoopbackTCP = true
		pol := landlock.BuildPolicy(polOpts)
		if polOpts.NotifyDir != "" && slices.Contains(pol.ReadWrite, filepath.Clean(polOpts.NotifyDir)) {
			_ = os.MkdirAll(polOpts.NotifyDir, 0o700)
		}
		polPath := filepath.Join(scratchDir, landlock.PolicyFileName)
		if perr := landlock.WritePolicy(polPath, pol); perr != nil {
			return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot write landlock policy: %v", label, perr)}
		}
		env[landlock.PolicyEnv] = polPath
		landlock.ApplySandboxEnv(env, scratchDir)
		if !strings.Contains(env["GOFLAGS"], "-buildvcs=") {
			env["GOFLAGS"] = strings.TrimSpace(env["GOFLAGS"] + " -buildvcs=false")
		}
		if compiledBinary == "" {
			command = append(command, "-exec", landlock.QuotedExecCommand(opts.ExePath))
		}
	}
	if compiledBinary != "" {
		command = []string{"go", "tool", "test2json", "-t", "-p", pkg}
		if llOpts != nil && opts.ExePath != "" {
			command = append(command, opts.ExePath, landlock.ExecFace)
		}
		command = append(command, compiledBinary, "-test.v=test2json", "-test.count=1", "-test.timeout="+timeout)
		if !opts.Parallel {
			command = append(command, "-test.parallel=1")
		}
		if runPattern != "" {
			command = append(command, "-test.run="+runPattern)
		}
		if skip := opts.Disabled.SkipFor(pkg); skip != "" {
			command = append(command, "-test.skip="+skip)
		}
	} else {
		command = append(command, pkg)
	}

	outFile, err := os.CreateTemp(scratchDir, "cached-out-*")
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
	}
	outPath := outFile.Name()
	defer func() { _ = outFile.Close(); _ = os.Remove(outPath) }()

	errFile, err := os.CreateTemp(scratchDir, "cached-err-*")
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
	}
	errPath := errFile.Name()
	defer func() { _ = errFile.Close(); _ = os.Remove(errPath) }()

	reader, err := os.Open(outPath)
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
	}
	defer reader.Close()

	errReader, err := os.Open(errPath)
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
	}
	defer errReader.Close()

	pid, waitCh, cleanup, err := startGuardedWithWait(opts.ExePath, cwd, EnvMapToSlice(env), outFile, errFile, command)
	if err != nil {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, err)}
	}

	assigned := make(map[string]struct{}, len(names))
	for _, n := range names {
		assigned[n] = struct{}{}
	}

	stdoutStr, stderrStr, timedOut, procStatus, monErr := monitorGuardedProcess(
		label, pkg, assigned, len(assigned) == 0, pid, waitCh, opts.cancelCh,
		outFile, errFile, reader, errReader,
		opts.ShardTimeout, progress, opts.Now, opts.PollInterval,
	)
	cleanup()
	cancelled := errors.Is(monErr, errShardCancelled)
	if monErr != nil && !cancelled {
		return nil, "", &ShardError{Message: fmt.Sprintf("%s cannot start: %v", label, monErr)}
	}

	var events []TestEvent
	for _, line := range strings.Split(stdoutStr, "\n") {
		if line == "" {
			continue
		}
		var ev TestEvent
		if uerr := json.Unmarshal([]byte(line), &ev); uerr != nil {
			if !timedOut && !cancelled {
				return nil, "", &ShardError{Message: fmt.Sprintf("%s invalid test report: %v", label, uerr), Events: events}
			}
			break
		}
		events = append(events, ev)
	}

	if cancelled {
		return events, "", errShardCancelled
	}
	if timeoutErr := shardTimeoutError(label, names, opts.ShardTimeout, timedOut, procStatus, events, stderrStr); timeoutErr != nil {
		return nil, "", timeoutErr
	}

	hasFail := false
	for _, ev := range events {
		if ev.Action == goTestActionFail {
			hasFail = true
			break
		}
	}
	if procStatus != 0 || hasFail {
		return nil, "", &ShardError{
			Message: buildFailureMessage(label, procStatus, events, stderrStr),
			Events:  events,
			Pinned:  failurePinned(names, events, procStatus, stderrStr),
		}
	}

	pkgDone := false
	completed := make(map[string]struct{})
	for _, ev := range events {
		if ev.Test == "" && (ev.Action == goTestActionPass || ev.Action == goTestActionSkip) {
			pkgDone = true
		}
		if ev.Test != "" && (ev.Action == goTestActionPass || ev.Action == goTestActionSkip) {
			completed[ev.Test] = struct{}{}
		}
	}
	if !pkgDone {
		var missing []string
		for _, n := range names {
			if _, ok := completed[n]; !ok {
				missing = append(missing, n)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			return nil, "", &ShardError{
				Message: fmt.Sprintf("%s missing completion: %s", label, strings.Join(missing, ", ")),
				Events:  events,
			}
		}
	}
	return events, ClassifyGroupCache(events), nil
}

// RunCached runs tests with Go's result cache enabled and edge-digest tracking.
func RunCached(module string, count int, durations map[string]map[string]float64, scratch, timeout string, opts RunOptions) ([]TestEvent, error) {
	opts = opts.normalized()
	if err := CheckCachedWorkerRefusal(module); err != nil {
		return nil, err
	}
	var progress *ProgressTracker
	if opts.ProgressFile != "" {
		if math.IsNaN(opts.ProgressInterval) || math.IsInf(opts.ProgressInterval, 0) || opts.ProgressInterval <= 0 {
			return nil, fmt.Errorf("progress interval must be a positive finite number of seconds")
		}
		progress = NewProgressTracker(opts.ProgressFile, opts.ProgressInterval, opts.Now)
		progress.onMaybePublish = opts.onMaybePublish
	}

	rawEnvSnap := EnvSliceToMap(os.Environ())
	baseEnv := BuildEnv()

	slot := opts.slot
	if slot == nil {
		var serr error
		slot, serr = AcquireShardSlot(opts.DurableDir)
		if serr != nil {
			return nil, serr
		}
		defer slot.Release()
		opts.slot = slot
	}
	if !hasHostGoCache(baseEnv) {
		baseEnv["GOCACHE"] = slot.GoCacheDir
	}
	baseEnv["GOTMPDIR"] = slot.GoTmpDir
	if strings.TrimSpace(baseEnv["HOME"]) == "" {
		baseEnv["HOME"] = slot.HomeDir
	}

	cmd := exec.Command("go", "list", "-json", "./...")
	cmd.Dir = module
	cmd.Env = EnvMapToSlice(baseEnv)
	out, listErr := cmd.Output()
	if listErr != nil && opts.EvidenceOut == "" {
		return nil, listErr
	}

	packages, parseErr := parseGoListStream(out, listErr != nil)
	if listErr == nil && parseErr != nil {
		return nil, parseErr
	}
	packages = excludePackages(packages, opts.ExcludePackages)

	initialInventory := make([]evidencePackage, 0, len(packages))
	for _, p := range packages {
		if p.ImportPath == "" {
			continue
		}
		status := "not-applicable"
		if listErr != nil || len(p.TestGoFiles) > 0 || len(p.XTestGoFiles) > 0 {
			status = "not-started"
		}
		initialInventory = append(initialInventory, evidencePackage{
			ImportPath: p.ImportPath,
			TestCache:  status,
		})
	}
	if opts.EvidenceOut != "" {
		if listErr != nil {
			writeEvidenceSafe(opts.EvidenceOut, map[string]any{
				"discovery": "partial",
				"packages":  initialInventory,
			})
		} else {
			writeEvidenceSafe(opts.EvidenceOut, map[string]any{
				"mode":     "cached-shards",
				"packages": initialInventory,
			})
		}
	}
	if listErr != nil {
		return nil, listErr
	}

	gitValues, err := GlobalGitConfig(rawEnvSnap)
	if err != nil {
		return nil, err
	}
	durable := slot.Root

	repoRoot := LocateRepoRoot(module, false, true)
	var edges map[string]Edge
	if repoRoot != "" {
		edges, err = LoadEdges(repoRoot)
		if err != nil {
			return nil, err
		}
	} else {
		edges = map[string]Edge{}
	}

	llAvail := opts.LandlockAvailable
	if llAvail == nil {
		llAvail = landlock.Available
	}
	landlockActive := opts.Landlock && llAvail()
	modRel := moduleSelectorPath(module)
	needsGraph := landlockActive
	for _, p := range packages {
		if p.ImportPath == "" || (len(p.TestGoFiles) == 0 && len(p.XTestGoFiles) == 0) {
			continue
		}
		if edge, ok := edges[p.ImportPath]; ok && len(edge.Builds) > 0 {
			needsGraph = true
			break
		}
	}
	var mods []string
	if (needsGraph || (opts.SharedVerdicts && landlockActive)) && repoRoot != "" {
		mods = DiscoverTillrModules(repoRoot)
		if modRel != "" && modRel != "." {
			seen := false
			for _, m := range mods {
				if m == modRel {
					seen = true
					break
				}
			}
			if !seen {
				mods = append(mods, modRel)
			}
		}
	}
	var pkgInfo map[string]PkgInfo
	if needsGraph && repoRoot != "" {
		graph, gerr := LoadTillrGraph(repoRoot, mods)
		if gerr != nil {
			return nil, gerr
		}
		pkgInfo = graph.PkgInfo
	} else {
		pkgInfo = map[string]PkgInfo{}
	}

	resolvedBuildsCache := make(map[string][2][]string)
	digestFor := func(importPath string, activeTests []string) string {
		edge, ok := edges[importPath]
		if !ok || repoRoot == "" {
			return ""
		}
		resolved, cached := resolvedBuildsCache[importPath]
		if !cached {
			bf, mb := ResolveEdgeBuilds(repoRoot, edge, pkgInfo)
			resolved = [2][]string{bf, mb}
			resolvedBuildsCache[importPath] = resolved
		}
		return ComputeEdgeDigest(repoRoot, edge, pkgInfo, activeTests, &resolved)
	}

	sharedVerdictsActive := opts.SharedVerdicts && landlockActive && repoRoot != ""
	canWriteShared := sharedVerdictsActive && goaffected.ShouldWriteSharedVerdicts(landlockActive)
	var tvStore *testverdicts.Store
	var gaGraph *goaffected.Graph
	var gaEdges map[string]goaffected.EdgeSpec
	var digestCache *goaffected.VerdictDigestCache
	if sharedVerdictsActive {
		if opts.TestVerdictsDir != "" {
			tvStore = testverdicts.OpenDir(opts.TestVerdictsDir)
		} else if st, serr := testverdicts.Open(repoRoot); serr == nil {
			tvStore = st
		}
		if tvStore != nil {
			if g, gerr := goaffected.LoadTillrGraph(repoRoot, mods); gerr == nil {
				gaGraph = g
			}
			if e, eerr := goaffected.LoadEdges(repoRoot); eerr == nil {
				gaEdges = e
			}
			digestCache = goaffected.NewVerdictDigestCache()
			digestCache.Disabled = goaffected.NewDisabledTestsForModule(modRel, opts.Disabled.ByPackage())
		}
	}
	unitKeyFor := func(importPath string, activeTests []string, binaryDigest string) string {
		if tvStore == nil || gaGraph == nil || gaEdges == nil {
			return ""
		}
		dig := goaffected.ComputePackageVerdictDigest(repoRoot, importPath, gaGraph, gaEdges, activeTests, digestCache)
		return testverdicts.UnitKeyWithBinary(dig, binaryDigest, "")
	}

	var goCacheDir, goRootDir, goModCacheDir string
	if landlockActive {
		goCacheDir, goRootDir, goModCacheDir = resolveShardsGoToolchainEnv(baseEnv, module)
	}
	landlockOptsFor := func(pkgDir, importPath string, activeTests []string) *landlock.PolicyOptions {
		if !landlockActive {
			return nil
		}
		var readPaths, buildDirs, modRoots []string
		modRoots = append(modRoots, module)
		bd, mr := SelfBuildPaths(importPath, pkgInfo)
		buildDirs = append(buildDirs, bd...)
		modRoots = append(modRoots, mr...)
		if edge, ok := edges[importPath]; ok {
			rp, bd, mr := ResolveLandlockEdgePaths(edge, pkgInfo, activeTests)
			readPaths = append(readPaths, rp...)
			buildDirs = append(buildDirs, bd...)
			modRoots = append(modRoots, mr...)
		}
		return &landlock.PolicyOptions{
			RepoRoot:         repoRoot,
			PackageDirs:      []string{pkgDir},
			ModuleRoots:      modRoots,
			ReadPaths:        readPaths,
			BuildDirs:        buildDirs,
			GoCacheDir:       goCacheDir,
			GoRoot:           goRootDir,
			GoModCache:       goModCacheDir,
			AllowLoopbackTCP: true,
		}
	}

	type cachedJob struct {
		ip             string
		dir            string
		names          []string
		unitTests      []string
		shardIdx       int
		scratchKey     string
		edgeDigest     string
		runPattern     string
		unitKey        string
		compiledBinary string
		binaryDigest   string
		llOpts         *landlock.PolicyOptions
		parallel       bool
		hasPriority    bool
	}
	priorityUnits := opts.PriorityUnits
	if len(priorityUnits) == 0 {
		priorityUnits = LoadPriorityUnits(os.Getenv(PriorityUnitsEnv))
	}
	failFast := opts.failFastEnabled()
	var jobs []cachedJob
	plannedGroups := make(map[string]int)

	for _, pkg := range packages {
		if len(pkg.TestGoFiles) == 0 && len(pkg.XTestGoFiles) == 0 {
			continue
		}
		ip := pkg.ImportPath
		tfSet := make(map[string]struct{}, len(pkg.TestGoFiles)+len(pkg.XTestGoFiles))
		for _, f := range pkg.TestGoFiles {
			tfSet[f] = struct{}{}
		}
		for _, f := range pkg.XTestGoFiles {
			tfSet[f] = struct{}{}
		}
		testFiles := make([]string, 0, len(tfSet))
		for f := range tfSet {
			testFiles = append(testFiles, f)
		}
		sort.Strings(testFiles)

		pkgParallel := PackageUsesParallel(pkg.Dir, pkg.TestGoFiles, pkg.XTestGoFiles)
		names := ScanPackageTests(pkg.Dir, ".", ip, "", testFiles)
		allNames := len(names)
		names = opts.Disabled.Plan(ip, names)
		dropped := len(names) != allNames
		if progress != nil {
			progress.RecordPackage("discovered " + ip)
		}

		hasEdgeTest := false
		var nonEdge []string
		for _, n := range names {
			if n == "TestEdgeInputs" {
				hasEdgeTest = true
			} else {
				nonEdge = append(nonEdge, n)
			}
		}

		pkgDurations := durations[ip]
		matchedPrio := matchPriorityTests(module, pkg.Dir, ip, nonEdge, priorityUnits)
		shardCount := 1
		if count > 1 {
			if len(pkgDurations) > 0 {
				estTotal := 0.0
				for _, n := range nonEdge {
					d := 0.1
					if v, ok := pkgDurations[n]; ok {
						d = v
					}
					estTotal += d
				}
				if len(nonEdge) >= 2 && estTotal >= TargetShardDuration {
					shardCount = int(math.Ceil(estTotal / TargetShardDuration))
					if shardCount < 2 {
						shardCount = 2
					}
					if shardCount > len(nonEdge) {
						shardCount = len(nonEdge)
					}
				}
			} else if len(names) >= ShardThreshold {
				shardCount = count
				if calc := len(nonEdge) / 125; calc > shardCount {
					shardCount = calc
				}
				if shardCount > MaxShards {
					shardCount = MaxShards
				}
			}
		}

		if shardCount <= 1 {
			plannedGroups[ip] = 1
			if len(matchedPrio) > 0 {
				names = AssignWithPriority(names, pkgDurations, 1, matchedPrio)[0]
			}
			runPattern := ""
			if len(names) == 0 {
				runPattern = "^$"
			} else if dropped {
				runPattern = namesPattern(names)
			}
			jobs = append(jobs, cachedJob{
				parallel:    pkgParallel,
				ip:          ip,
				dir:         pkg.Dir,
				names:       names,
				unitTests:   nil,
				shardIdx:    0,
				scratchKey:  ip,
				edgeDigest:  digestFor(ip, nil),
				runPattern:  runPattern,
				unitKey:     unitKeyFor(ip, nil, ""),
				llOpts:      landlockOptsFor(pkg.Dir, ip, nil),
				hasPriority: len(matchedPrio) > 0,
			})
			continue
		}

		buckets := AssignWithPriority(nonEdge, pkgDurations, shardCount, matchedPrio)
		pkgJobCount := 0
		for shardIdx, bucket := range buckets {
			if len(bucket) == 0 {
				continue
			}
			shardNames := append([]string(nil), bucket...)
			if hasEdgeTest {
				shardNames = append(shardNames, "TestEdgeInputs")
			}
			pattern := namesPattern(shardNames)
			jobs = append(jobs, cachedJob{
				parallel:    pkgParallel,
				ip:          ip,
				dir:         pkg.Dir,
				names:       shardNames,
				unitTests:   bucket,
				shardIdx:    shardIdx,
				scratchKey:  fmt.Sprintf("%s#shard-%d", ip, shardIdx),
				edgeDigest:  digestFor(ip, bucket),
				runPattern:  pattern,
				unitKey:     unitKeyFor(ip, bucket, ""),
				llOpts:      landlockOptsFor(pkg.Dir, ip, bucket),
				hasPriority: shardIdx == 0 && len(matchedPrio) > 0,
			})
			pkgJobCount++
		}
		plannedGroups[ip] = pkgJobCount
	}

	inventory := openInventory(opts.inventoryOut)
	defer endInventory(inventory)
	for _, job := range jobs {
		writeInventory(inventory, InventoryRecord{Kind: "assignment", Package: job.ip, Shard: job.shardIdx, Assigned: job.names})
	}

	// Keep the k-or-4 fan-out, but never exceed the process CPU budget.
	maxWorkers := shardWorkerLimit(count)

	type compiledPkg struct {
		binary string
		digest string
		err    error
	}
	compiledPkgs := make(map[string]compiledPkg)
	if tvStore != nil && opts.runCachedGroupFn == nil {
		var shardedIPs []string
		for ip, n := range plannedGroups {
			if n >= 2 {
				shardedIPs = append(shardedIPs, ip)
			}
		}
		sort.Strings(shardedIPs)
		if len(shardedIPs) > 0 {
			binCacheRoot := slot.BinDir
			bcErr := os.MkdirAll(binCacheRoot, 0o755)
			compileWorkers := maxWorkers
			if len(shardedIPs) < compileWorkers {
				compileWorkers = len(shardedIPs)
			}
			compileCh := make(chan int, len(shardedIPs))
			for idx := range shardedIPs {
				compileCh <- idx
			}
			close(compileCh)
			var compileMu sync.Mutex
			var compileWG sync.WaitGroup
			for w := 0; w < compileWorkers; w++ {
				compileWG.Add(1)
				go func() {
					defer compileWG.Done()
					for idx := range compileCh {
						ip := shardedIPs[idx]
						if bcErr != nil {
							compileMu.Lock()
							compiledPkgs[ip] = compiledPkg{err: fmt.Errorf("create binary cache dir: %w", bcErr)}
							compileMu.Unlock()
							continue
						}
						binPath := filepath.Join(binCacheRoot, fmt.Sprintf("pkg-%d.test", idx))
						dig, cerr := compileCachedTestBinary(module, ip, binPath, baseEnv)
						compileMu.Lock()
						compiledPkgs[ip] = compiledPkg{binary: binPath, digest: dig, err: cerr}
						compileMu.Unlock()
					}
				}()
			}
			compileWG.Wait()
			for i := range jobs {
				if cp, ok := compiledPkgs[jobs[i].ip]; ok && cp.err == nil {
					jobs[i].compiledBinary = cp.binary
					jobs[i].binaryDigest = cp.digest
					jobs[i].unitKey = unitKeyFor(jobs[i].ip, jobs[i].unitTests, cp.digest)
				}
			}
		}
	}

	type jobResult struct {
		jobIndex     int
		ip           string
		shardIdx     int
		events       []TestEvent
		groupCache   string
		contradicted bool
		err          error
	}
	var binCacheDir string
	if len(jobs) > 0 {
		if os.MkdirAll(slot.BinCacheDir, 0o755) == nil {
			binCacheDir = slot.BinCacheDir
		}
	}
	pkgLinkCacheDirs := make(map[string]string)
	for ip, n := range plannedGroups {
		if n > 1 {
			if _, precompiled := compiledPkgs[ip]; precompiled {
				continue
			}
			if dir, lerr := slot.PackageLinkCacheDir(ip); lerr == nil {
				pkgLinkCacheDirs[ip] = dir
			}
		}
	}
	remainingByPkg := make(map[string]int, len(plannedGroups))
	for _, job := range jobs {
		remainingByPkg[job.ip]++
	}

	if len(priorityUnits) > 0 {
		sort.SliceStable(jobs, func(i, j int) bool {
			return jobs[i].hasPriority && !jobs[j].hasPriority
		})
	}

	var cancelCh chan struct{}
	var cancelOnce sync.Once
	cancel := func() {}
	if failFast {
		cancelCh = make(chan struct{})
		cancel = func() { cancelOnce.Do(func() { close(cancelCh) }) }
		opts.cancelCh = cancelCh
	}

	sem := make(chan struct{}, maxWorkers)

	resCh := make(chan jobResult, len(jobs))
	var wg sync.WaitGroup
	runGroup := RunCachedGroup
	if opts.runCachedGroupFn != nil {
		runGroup = opts.runCachedGroupFn
	}
	for i, job := range jobs {
		wg.Add(1)
		jobOpts := opts
		jobOpts.linkCacheDir = pkgLinkCacheDirs[job.ip]
		jobOpts.binCacheDir = binCacheDir
		jobOpts.Parallel = job.parallel
		go func(idx int, j cachedJob, jo RunOptions) {
			defer wg.Done()
			select {
			case <-jo.cancelCh:
				resCh <- jobResult{jobIndex: idx, ip: j.ip, shardIdx: j.shardIdx, err: errShardCancelled}
				return
			default:
			}
			if cp, ok := compiledPkgs[j.ip]; ok && cp.err != nil {
				cancel()
				resCh <- jobResult{
					jobIndex: idx,
					ip:       j.ip,
					shardIdx: j.shardIdx,
					err:      &ShardError{Message: cp.err.Error()},
				}
				return
			}
			if tvStore != nil && j.unitKey != "" {
				if ok, _, _ := tvStore.HasReusablePass(j.unitKey); ok {
					resCh <- jobResult{
						jobIndex:   idx,
						ip:         j.ip,
						shardIdx:   j.shardIdx,
						events:     []TestEvent{{Action: goTestActionPass, Package: j.ip}},
						groupCache: "hit",
					}
					return
				}
			}
			select {
			case sem <- struct{}{}:
			case <-jo.cancelCh:
				resCh <- jobResult{jobIndex: idx, ip: j.ip, shardIdx: j.shardIdx, err: errShardCancelled}
				return
			}
			defer func() { <-sem }()
			var evs []TestEvent
			var gc string
			var rerr error
			if jo.runCachedGroupFn != nil {
				evs, gc, rerr = runGroup(
					j.ip, module, j.names, j.shardIdx, j.scratchKey,
					durable, timeout, baseEnv, gitValues,
					jo.ExplicitScratch, j.edgeDigest, j.runPattern, jo, progress,
				)
			} else {
				jobCwd := module
				if j.compiledBinary != "" && j.dir != "" {
					jobCwd = j.dir
				}
				evs, gc, rerr = runCachedGroupWithLandlock(
					j.ip, jobCwd, j.names, j.shardIdx, j.scratchKey,
					durable, timeout, baseEnv, gitValues,
					jo.ExplicitScratch, j.edgeDigest, j.runPattern, jo, progress, j.llOpts, j.compiledBinary,
				)
			}
			if rerr != nil && !errors.Is(rerr, errShardCancelled) {
				cancel()
			}
			contradicted := false
			if canWriteShared && tvStore != nil && j.unitKey != "" && !errors.Is(rerr, errShardCancelled) {
				if rerr == nil {
					_ = tvStore.RecordPass(j.unitKey, testverdicts.Verdict{
						Context:      "shards",
						Module:       modRel,
						Package:      j.ip,
						BinaryDigest: j.binaryDigest,
						Tests:        j.unitTests,
						Disabled:     opts.Disabled.ByPackage()[j.ip],
						Landlock:     true,
					})
				} else {
					var cErr error
					contradicted, cErr = tvStore.RecordFail(j.unitKey, testverdicts.Verdict{
						Context:      "shards",
						Module:       modRel,
						Package:      j.ip,
						BinaryDigest: j.binaryDigest,
						Tests:        j.unitTests,
						Disabled:     opts.Disabled.ByPackage()[j.ip],
						Landlock:     true,
					})
					if cErr == nil && contradicted {
						fmt.Fprintf(os.Stderr, "go-test-shards: contradiction on %s (pass+fail on unit key %s)\n", j.ip, j.unitKey)
					}
				}
			}
			resCh <- jobResult{
				jobIndex:     idx,
				ip:           j.ip,
				shardIdx:     j.shardIdx,
				events:       evs,
				groupCache:   gc,
				contradicted: contradicted,
				err:          rerr,
			}
		}(i, job, jobOpts)
	}
	go func() {
		wg.Wait()
		close(resCh)
	}()

	var events []TestEvent
	groupResults := make(map[string][]string)
	var batches []ShardEventBatch
	type indexedErr struct {
		index int
		text  string
	}
	var shardErrors []indexedErr
	var fold failureFold
	allContradicted := true
	sawShardErr := false

	for res := range resCh {
		job := jobs[res.jobIndex]
		writeShardInventory(inventory, job.ip, job.shardIdx, job.names, res.events, res.err, res.err == nil && res.groupCache == "hit")
		remainingByPkg[res.ip]--
		if remainingByPkg[res.ip] == 0 {
			if dir := pkgLinkCacheDirs[res.ip]; dir != "" {
				_ = scratchclean.RemoveAllForce(dir)
			}
			delete(remainingByPkg, res.ip)
		}
		if errors.Is(res.err, errShardCancelled) {
			continue
		}
		fold.add(res.ip, res.err)
		if res.err != nil {
			sawShardErr = true
			if !res.contradicted {
				allContradicted = false
			}
			var se *ShardError
			if errors.As(res.err, &se) {
				events = append(events, se.Events...)
				status := ClassifyGroupCache(se.Events)
				batches = append(batches, ShardEventBatch{ShardIndex: res.shardIdx, Cached: status == "hit", Events: se.Events})
				groupResults[res.ip] = append(groupResults[res.ip], status)
				shardErrors = append(shardErrors, indexedErr{index: res.jobIndex, text: se.Message})
				if progress != nil && !se.TimedOut {
					progress.RecordShard(fmt.Sprintf("%s shard %d", res.ip, res.shardIdx))
				}
			} else {
				shardErrors = append(shardErrors, indexedErr{index: res.jobIndex, text: res.err.Error()})
			}
		} else {
			events = append(events, res.events...)
			batches = append(batches, ShardEventBatch{ShardIndex: res.shardIdx, Cached: res.groupCache == "hit", Events: res.events})
			if opts.UncachedEvents != nil && res.groupCache != "hit" {
				*opts.UncachedEvents = append(*opts.UncachedEvents, res.events...)
			}
			groupResults[res.ip] = append(groupResults[res.ip], res.groupCache)
			if progress != nil {
				progress.RecordShard(fmt.Sprintf("%s shard %d", res.ip, res.shardIdx))
			}
		}
	}

	counts := CacheCounts{}
	finalPackages := make([]evidencePackage, 0, len(initialInventory))
	for _, entry := range initialInventory {
		if entry.TestCache == "not-applicable" {
			finalPackages = append(finalPackages, entry)
			continue
		}
		statuses := groupResults[entry.ImportPath]
		expected := plannedGroups[entry.ImportPath]
		status, hits := packageCacheStatus(statuses, expected)
		counts.add(status, expected, hits)
		finalPackages = append(finalPackages, evidencePackage{
			ImportPath:   entry.ImportPath,
			TestCache:    status,
			Shards:       expected,
			CachedShards: hits,
		})
	}
	if opts.CacheCounts != nil {
		*opts.CacheCounts = counts
	}
	if opts.EvidenceOut != "" {
		writeEvidenceSafe(opts.EvidenceOut, map[string]any{
			"mode":     "cached-shards",
			"packages": finalPackages,
		})
	}
	if opts.ProfileOut != "" {
		writeProfileSafe(opts.ProfileOut, BuildCheckProfile(batches, BuildsProfile{
			GoBuildInvocations: counts.Groups,
			CachedPackages:     counts.Hit,
			UncachedPackages:   counts.Partial + counts.Miss,
		}, 1))
	}

	if len(shardErrors) > 0 {
		sort.Slice(shardErrors, func(i, j int) bool { return shardErrors[i].index < shardErrors[j].index })
		msgs := make([]string, len(shardErrors))
		for i, se := range shardErrors {
			msgs[i] = se.text
		}
		resErr := fold.result(strings.Join(msgs, "\ngo-test-shards: "), events)
		var se *ShardError
		if sawShardErr && allContradicted && errors.As(resErr, &se) {
			se.Contradicted = true
		}
		return nil, resErr
	}
	return events, nil
}

// namesPattern builds the anchored -run pattern that selects exactly the named top-level tests.
func namesPattern(names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = regexp.QuoteMeta(n)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// CacheCounts tallies a cached run's packages by cache status and its shard groups by hit.
type CacheCounts struct {
	Hit, Partial, Miss, Unknown, NotStarted int
	Groups, CachedGroups                    int
}

func (c *CacheCounts) add(status string, groups, hits int) {
	switch status {
	case "hit":
		c.Hit++
	case "partial":
		c.Partial++
	case "unknown":
		c.Unknown++
	case "not-started":
		c.NotStarted++
	default:
		c.Miss++
	}
	c.Groups += groups
	c.CachedGroups += hits
}

// String renders the counts for the run summary line.
func (c CacheCounts) String() string {
	return fmt.Sprintf("cache: packages hit=%d partial=%d miss=%d unknown=%d not-started=%d; groups cached %d of %d",
		c.Hit, c.Partial, c.Miss, c.Unknown, c.NotStarted, c.CachedGroups, c.Groups)
}

// packageCacheStatus folds one package's group classifications into hit, partial, miss,
// unknown, or not-started, and returns how many groups were cache hits.
func packageCacheStatus(statuses []string, expected int) (string, int) {
	hits := 0
	hasUnknown := false
	for _, s := range statuses {
		switch s {
		case "hit":
			hits++
		case "unknown":
			hasUnknown = true
		}
	}
	switch {
	case expected == 0 || len(statuses) < expected:
		return "not-started", hits
	case hasUnknown:
		return "unknown", hits
	case hits == len(statuses):
		return "hit", hits
	case hits > 0:
		return "partial", hits
	}
	return "miss", hits
}

func resolveShardsGoToolchainEnv(baseEnv map[string]string, cwd string) (gocache, goroot, gomodcache string) {
	gocache = baseEnv["GOCACHE"]
	goroot = baseEnv["GOROOT"]
	gomodcache = baseEnv["GOMODCACHE"]
	if gocache != "" && goroot != "" && gomodcache != "" {
		return gocache, goroot, gomodcache
	}
	cmd := exec.Command("go", "env", "-json", "GOCACHE", "GOROOT", "GOMODCACHE")
	cmd.Dir = cwd
	cmd.Env = EnvMapToSlice(baseEnv)
	out, err := cmd.Output()
	if err == nil {
		var parsed struct {
			GOCACHE    string `json:"GOCACHE"`
			GOROOT     string `json:"GOROOT"`
			GOMODCACHE string `json:"GOMODCACHE"`
		}
		if jerr := json.Unmarshal(out, &parsed); jerr == nil {
			if gocache == "" {
				gocache = parsed.GOCACHE
			}
			if goroot == "" {
				goroot = parsed.GOROOT
			}
			if gomodcache == "" {
				gomodcache = parsed.GOMODCACHE
			}
		}
	}
	if goroot == "" {
		goroot = runtime.GOROOT()
	}
	return gocache, goroot, gomodcache
}
